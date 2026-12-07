// Package redact removes secrets that people say or paste in a call (API keys,
// tokens, passwords, private keys) before anything is written to disk. Each
// secret is replaced with [REDACTED:<kind>].
package redact

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
)

// rule is one secret pattern. When group > 0 only that submatch is replaced,
// so the words around a secret ("the password is ...") stay readable.
type rule struct {
	kind  string
	re    *regexp.Regexp
	group int
	valid func(string) bool
}

// rules run in order. Specific shapes run before the spoken and generic rules
// so that a key gets its precise kind.
var rules = []rule{
	{kind: "private_key", re: regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`)},
	{kind: "url_password", re: regexp.MustCompile(`\b[A-Za-z][A-Za-z0-9+.\-]*://[^\s:/@]+:([^\s@/]+)@`), group: 1},
	{kind: "jwt", re: regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{5,}\.eyJ[A-Za-z0-9_\-]{5,}(?:\.[A-Za-z0-9_\-]+)?`)},
	{kind: "anthropic_key", re: regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_\-]{20,}`)},
	{kind: "openai_key", re: regexp.MustCompile(`\bsk-(?:proj-|svcacct-|admin-)?[A-Za-z0-9_\-]{20,}`), valid: hasDigit},
	{kind: "stripe_key", re: regexp.MustCompile(`\b(?:sk|rk)_(?:live|test)_[0-9A-Za-z]{10,}`)},
	{kind: "aws_access_key", re: regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{kind: "aws_secret_key", re: regexp.MustCompile(`(?i)\b(?:aws|secret)[\w\s:="'\-]{0,30}?[\s:="']([A-Za-z0-9/+]{40})(?:[^A-Za-z0-9/+=]|$)`), group: 1, valid: awsSecretShape},
	{kind: "github_token", re: regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})`)},
	{kind: "slack_token", re: regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9\-]{10,}`)},
	{kind: "google_api_key", re: regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{35}`)},
	{kind: "bearer_token", re: regexp.MustCompile(`(?i)\bbearer\s+([A-Za-z0-9\-._~+/]{8,}=*)`), group: 1, valid: tokenShape},
}

// spoken matches "the password is X", "api key: X", "token = X" and similar.
// Group 1 is the key word, group 2 the value.
var spoken = regexp.MustCompile(`(?i)\b(pass(?:word|code|phrase)|passwd|pwd|api[ _\-]?key|access[ _\-]?key|secret[ _\-]?key|client[ _\-]?secret|secret|(?:access[ _\-]?|auth[ _\-]?|api[ _\-]?)?token|pin(?:[ _\-]?code)?)(?:\s+(?:is|was)\s+|\s*[:=]\s*)["'“‘]?([^\s"'“”‘’,;]+)`)

// highEntropy matches long runs of key-like characters; a run is redacted only
// when it mixes upper case, lower case and digits.
var highEntropy = regexp.MustCompile(`[A-Za-z0-9_\-+/=]{32,}`)

// urlRe finds URLs, which the high-entropy rule leaves alone: meeting links
// carry long ids that are not secrets.
var urlRe = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.\-]*://\S+`)

// Text replaces secrets with [REDACTED:<kind>] and returns the count.
func Text(s string) (string, int) {
	total := 0
	for _, r := range rules {
		var n int
		s, n = applyRule(s, r)
		total += n
	}
	var n int
	s, n = redactSpoken(s)
	total += n
	s, n = redactHighEntropy(s)
	total += n
	return s, total
}

// JSON redacts every string value (and object key) inside a JSON document,
// keeping its structure, key order and formatting; only changed strings are
// re-encoded. If raw is not valid JSON it is treated as text. Returns the new
// bytes and the count.
func JSON(raw []byte) ([]byte, int) {
	if !json.Valid(raw) {
		out, n := Text(string(raw))
		return []byte(out), n
	}
	var b bytes.Buffer
	total := 0
	last := 0
	for i := 0; i < len(raw); i++ {
		if raw[i] != '"' {
			continue
		}
		end := stringEnd(raw, i)
		lit := raw[i:end]
		var s string
		if err := json.Unmarshal(lit, &s); err == nil {
			if red, n := Text(s); n > 0 {
				b.Write(raw[last:i])
				b.Write(encodeString(red))
				last = end
				total += n
			}
		}
		i = end - 1
	}
	if total == 0 {
		return raw, 0
	}
	b.Write(raw[last:])
	return b.Bytes(), total
}

// stringEnd returns the index just past the JSON string literal that starts
// at raw[start] (a quote). raw is known to be valid JSON.
func stringEnd(raw []byte, start int) int {
	for j := start + 1; j < len(raw); j++ {
		switch raw[j] {
		case '\\':
			j++
		case '"':
			return j + 1
		}
	}
	return len(raw)
}

func encodeString(s string) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // encoding a string cannot fail
	return bytes.TrimRight(b.Bytes(), "\n")
}

func placeholder(kind string) string { return "[REDACTED:" + kind + "]" }

func applyRule(s string, r rule) (string, int) {
	idx := r.re.FindAllStringSubmatchIndex(s, -1)
	if len(idx) == 0 {
		return s, 0
	}
	var b strings.Builder
	last, n := 0, 0
	for _, m := range idx {
		start, end := m[0], m[1]
		if r.group > 0 {
			start, end = m[2*r.group], m[2*r.group+1]
		}
		if start < 0 || start < last {
			continue
		}
		val := s[start:end]
		if r.valid != nil && !r.valid(val) {
			continue
		}
		b.WriteString(s[last:start])
		b.WriteString(placeholder(r.kind))
		last = end
		n++
	}
	if n == 0 {
		return s, 0
	}
	b.WriteString(s[last:])
	return b.String(), n
}

func redactSpoken(s string) (string, int) {
	idx := spoken.FindAllStringSubmatchIndex(s, -1)
	if len(idx) == 0 {
		return s, 0
	}
	var b strings.Builder
	last, n := 0, 0
	for _, m := range idx {
		key := strings.ToLower(s[m[2]:m[3]])
		vs, ve := m[4], m[5]
		val := strings.TrimRight(s[vs:ve], ".!?:)]}")
		ve = vs + len(val)
		if val == "" || vs < last || !spokenSecret(key, val) {
			continue
		}
		b.WriteString(s[last:vs])
		b.WriteString(placeholder(spokenKind(key)))
		last = ve
		n++
	}
	if n == 0 {
		return s, 0
	}
	b.WriteString(s[last:])
	return b.String(), n
}

func spokenKind(key string) string {
	switch {
	case strings.HasPrefix(key, "pass"), key == "pwd", strings.HasPrefix(key, "pin"):
		return "password"
	case strings.Contains(key, "token"):
		return "token"
	case strings.HasPrefix(key, "api"), strings.HasPrefix(key, "access"):
		return "api_key"
	default:
		return "secret"
	}
}

// spokenSecret decides whether the word after "password is" is the secret
// itself or ordinary English ("the password is required").
func spokenSecret(key, val string) bool {
	if strings.HasPrefix(val, "[REDACTED") {
		return false
	}
	if strings.HasPrefix(key, "pin") {
		return hasDigit(val) // "the pin is on the map" is not a PIN
	}
	if hasDigit(val) {
		return true
	}
	letters := true
	for _, r := range val {
		if !unicode.IsLetter(r) && r != '\'' && r != '’' {
			letters = false
			break
		}
	}
	if !letters {
		return true // symbols: "p@ss", "a-b_c"
	}
	lower := strings.ToLower(val)
	if lower != val && strings.ToLower(val[1:]) != val[1:] {
		return true // inner capitals: "HunterTwo"
	}
	if commonWords[lower] {
		return false
	}
	for _, suf := range []string{"ed", "ing", "ly", "able", "ible", "ive", "ous", "ful", "less", "n't"} {
		if strings.HasSuffix(lower, suf) && len(lower) > len(suf)+2 {
			return false
		}
	}
	return true
}

// commonWords are words that follow "the password is" in ordinary talk.
var commonWords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`a an the this that these those it its is was be been are
		in on at of for to from with by into onto under over about as like than then there here
		not no never none nothing null nil empty blank still also just now already again too very so
		my your our their his her its someone something somewhere anywhere everywhere
		what which who whom whose where when why how
		same different correct incorrect wrong right valid invalid weak strong long short new old
		secure insecure safe unsafe fine ok okay good bad great simple easy hard random unique
		set unset stored saved shared rotated changed reset needed required missing expired
		in-place there's it's that's what's where's here's we you they he she i me us them
		somewhere else elsewhere written printed taped posted
		and or but if because since until unless while
		one two three four five six seven eight nine ten
		case sensitive gone due part key word phrase only
		out up down off known public private next last first`) {
		commonWords[w] = true
	}
}

func redactHighEntropy(s string) (string, int) {
	urls := urlRe.FindAllStringIndex(s, -1)
	idx := highEntropy.FindAllStringIndex(s, -1)
	if len(idx) == 0 {
		return s, 0
	}
	var b strings.Builder
	last, n := 0, 0
	for _, m := range idx {
		if inside(m, urls) || !mixedClasses(s[m[0]:m[1]]) {
			continue
		}
		b.WriteString(s[last:m[0]])
		b.WriteString(placeholder("high_entropy"))
		last = m[1]
		n++
	}
	if n == 0 {
		return s, 0
	}
	b.WriteString(s[last:])
	return b.String(), n
}

func inside(m []int, spans [][]int) bool {
	for _, sp := range spans {
		if m[0] >= sp[0] && m[1] <= sp[1] {
			return true
		}
	}
	return false
}

func classes(s string) (upper, lower, digit bool) {
	for _, r := range s {
		switch {
		case r >= 'A' && r <= 'Z':
			upper = true
		case r >= 'a' && r <= 'z':
			lower = true
		case r >= '0' && r <= '9':
			digit = true
		}
	}
	return
}

func hasDigit(s string) bool {
	_, _, d := classes(s)
	return d
}

func mixedClasses(s string) bool {
	u, l, d := classes(s)
	return u && l && d
}

// awsSecretShape accepts 40-character values that look generated: both
// letter cases plus a digit or a / or +.
func awsSecretShape(s string) bool {
	u, l, d := classes(s)
	return u && l && (d || strings.ContainsAny(s, "/+"))
}

// tokenShape accepts bearer values that look generated, not English words
// ("bearer authentication").
func tokenShape(s string) bool {
	u, l, d := classes(s)
	return d || (u && l && len(s) >= 20)
}
