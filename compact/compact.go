// Package compact holds the transcript compaction rules: it removes speech
// disfluencies (fillers, repeated words, false starts) from one utterance and
// keeps every word that carries meaning. The rules are deterministic and
// versioned; a change to the output for any input needs a new Version.
package compact

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Version is the rule set version recorded in meta.json (compact_rules).
const Version = 1

// token is one space-separated word split into leading punctuation, the word
// itself and trailing punctuation.
type token struct {
	lead, core, trail string
	cap               bool // capitalize: something was removed before it at a sentence start
}

func (t token) String() string { return t.lead + t.core + t.trail }

// Text returns the compacted form of one utterance's verbatim text.
func Text(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if s == "" || onlyPunct(s) {
		return ""
	}
	if !hasLatin(s) {
		return s
	}
	toks := tokenize(s)
	orig := len(toks)
	toks = dropLeadChains(toks)
	toks = dropFillers(toks)
	toks = dropPhrases(toks)
	toks = collapse(toks)
	out := render(toks)
	if len(toks) < orig && strings.HasSuffix(out, ",") && !strings.HasSuffix(s, ",") {
		out = strings.TrimSuffix(out, ",")
	}
	if onlyPunct(out) {
		return ""
	}
	return out
}

const trailSet = ",.;:!?…)]}\"'”’»-—–"
const leadSet = "([{\"'“‘«¿¡"

func tokenize(s string) []token {
	var toks []token
	for _, f := range strings.Fields(s) {
		toks = append(toks, splitDash(f)...)
	}
	return toks
}

// splitDash splits "we—we" into "we—" and "we" so the false-start rule can
// see it; other dashed words stay whole.
func splitDash(f string) []token {
	for _, d := range []string{"—", "–"} {
		i := strings.Index(f, d)
		if i <= 0 || i+len(d) >= len(f) {
			continue
		}
		left, right := f[:i], f[i+len(d):]
		l, r := split(left), split(right)
		if r.lead == "" && isFalseStart(l.core, r.core) {
			l.trail += d
			return []token{l, r}
		}
	}
	return []token{split(f)}
}

func split(f string) token {
	var t token
	i := 0
	for i < len(f) {
		r, n := utf8.DecodeRuneInString(f[i:])
		if !strings.ContainsRune(leadSet, r) {
			break
		}
		i += n
	}
	j := len(f)
	for j > i {
		r, n := utf8.DecodeLastRuneInString(f[i:j])
		if !strings.ContainsRune(trailSet, r) {
			break
		}
		j -= n
	}
	t.lead, t.core, t.trail = f[:i], f[i:j], f[j:]
	if t.core == "" { // pure punctuation: keep it as trail
		t.lead, t.trail = "", f
	}
	return t
}

// endsSentence reports whether t closes a sentence (. ! ?), not an ellipsis.
func endsSentence(t token) bool {
	tr := strings.TrimRight(t.trail, ")]}\"'”’»")
	if tr == "" || strings.HasSuffix(tr, "...") || strings.HasSuffix(tr, "…") {
		return false
	}
	r, _ := utf8.DecodeLastRuneInString(tr)
	return r == '.' || r == '!' || r == '?'
}

func atStart(out []token) bool { return len(out) == 0 || endsSentence(out[len(out)-1]) }

var fillerRe = regexp.MustCompile(`^(?:u+m+|u+h+|er|e+r+m+|a+h+|h+m+|m{2,})$`)

// isFiller reports whether t is a standalone filler. All-caps words like
// "ER" or "UM" are abbreviations, not fillers.
func isFiller(t token) bool {
	c := t.core
	if c == "" || t.lead != "" {
		return false
	}
	lower := strings.ToLower(c)
	if !fillerRe.MatchString(lower) {
		return false // fillers are ASCII, so byte slicing below is safe
	}
	if len(c) > 1 && strings.ToUpper(c) == c {
		return false
	}
	if c != lower && c != strings.ToUpper(c[:1])+lower[1:] {
		return false // "uM" is not a word anyone writes
	}
	// Only commas, ellipses, dashes and sentence ends may be attached.
	return strings.Trim(t.trail, ",.…!?-—–") == ""
}

// markers are discourse words that start a filler chain: "So, um, ...".
var markers = map[string]bool{"so": true, "well": true, "anyway": true}

// dropLeadChains removes a chain of comma-set markers and fillers at the start
// of a sentence when the chain holds at least one filler or filler phrase:
// "So, um, I mean, we ship" -> "We ship". "So, we ship" is kept.
func dropLeadChains(toks []token) []token {
	var out []token
	for i := 0; i < len(toks); {
		if !atStart(out) {
			out = append(out, toks[i])
			i++
			continue
		}
		j, filler := i, false
		for j < len(toks) {
			t := toks[j]
			switch {
			case isFiller(t) && (t.trail == "" || strings.Trim(t.trail, ",…") == ""):
				filler = true
				j++
				continue
			case markers[strings.ToLower(t.core)] && t.lead == "" && t.trail == ",":
				j++
				continue
			case j+1 < len(toks) && phrase(toks[j], toks[j+1]) && toks[j+1].trail == ",":
				filler = true
				j += 2
				continue
			}
			break
		}
		if filler && j > i && j < len(toks) && hasMarker(toks[i:j]) {
			toks[j].cap = true
			i = j
			continue
		}
		out = append(out, toks[i])
		i++
	}
	return out
}

func hasMarker(ts []token) bool {
	for _, t := range ts {
		if markers[strings.ToLower(t.core)] {
			return true
		}
	}
	return false
}

// phrase reports "I mean" or "you know" as two plain words.
func phrase(a, b token) bool {
	if a.lead != "" || a.trail != "" || b.lead != "" {
		return false
	}
	p := strings.ToLower(a.core + " " + b.core)
	return p == "i mean" || p == "you know"
}

// dropFillers removes standalone fillers. A filler set off by commas on both
// sides takes the comma before it too ("need to, um, ship" -> "need to ship");
// a sentence end attached to a filler moves to the word before it. "mm" after
// a number is a unit ("5 mm") and stays.
func dropFillers(toks []token) []token {
	var out []token
	for i, t := range toks {
		unit := i > 0 && isNumber(toks[i-1].core) && strings.HasPrefix(strings.ToLower(t.core), "m")
		if !isFiller(t) || unit {
			out = append(out, t)
			continue
		}
		next := i+1 < len(toks)
		if atStart(out) || t.cap {
			if next {
				toks[i+1].cap = true
			}
			if atStart(out) {
				continue
			}
		}
		prev := &out[len(out)-1]
		switch end := sentenceEnd(t.trail); {
		case end != "":
			prev.trail = strings.TrimRight(prev.trail, ",;:") + end
		case setOff(t.trail) && strings.HasSuffix(prev.trail, ",") && next && !restart(*prev, toks[i+1]):
			prev.trail = strings.TrimSuffix(prev.trail, ",")
		case !next:
			prev.trail = strings.TrimRight(prev.trail, ",;")
		}
	}
	return out
}

// restart reports whether the word after a comma-set filler opens a new
// clause, a restart or a list item, so the comma before the filler stays:
// "I don't, uh, I don't" keeps it, "need to, um, ship" does not.
func restart(prev, next token) bool {
	c := next.core
	lower := strings.ToLower(c)
	if i := strings.IndexAny(lower, "'’"); i > 0 {
		lower = lower[:i] // "we're" -> "we"
	}
	if functionWords[strings.ToLower(prev.core)] && !strings.EqualFold(c, prev.core) {
		return false // "in, uh... March": a preposition cannot close a clause
	}
	switch {
	case c == "" || next.lead != "" || startsUpper(c) || !latinWord(c):
		return true
	case strings.EqualFold(c, prev.core), isNegation(strings.ToLower(c)), clauseWords[lower]:
		return true
	case isNumber(prev.core) && isNumber(c):
		return true
	}
	return false
}

var functionWords = map[string]bool{
	"a": true, "an": true, "the": true, "to": true, "of": true, "in": true, "on": true,
	"at": true, "for": true, "with": true, "from": true, "by": true, "about": true,
	"into": true, "is": true, "are": true, "was": true, "were": true, "be": true,
	"my": true, "our": true, "your": true, "their": true, "his": true, "her": true,
}

var clauseWords = map[string]bool{
	"i": true, "we": true, "you": true, "they": true, "he": true, "she": true, "it": true,
	"this": true, "that": true, "there": true, "and": true, "but": true, "or": true,
	"so": true, "because": true, "then": true, "if": true,
	"yes": true, "yeah": true, "okay": true, "ok": true, "right": true, "sure": true,
}

// setOff reports a filler followed by a comma or an ellipsis, not a sentence end.
func setOff(trail string) bool {
	return trail != "" && sentenceEnd(trail) == "" && strings.Trim(trail, ",.…") == ""
}

// sentenceEnd returns the . ! or ? that closes trail, if any.
func sentenceEnd(trail string) string {
	t := strings.TrimRight(trail, ",")
	if t == "" || strings.HasSuffix(t, "...") || strings.HasSuffix(t, "…") {
		return ""
	}
	r, _ := utf8.DecodeLastRuneInString(t)
	if r == '.' || r == '!' || r == '?' {
		return string(r)
	}
	return ""
}

// dropPhrases removes "you know" set off by commas (", you know," or a
// sentence-initial "You know,") and a sentence-initial "I mean,".
func dropPhrases(toks []token) []token {
	var out []token
	for i := 0; i < len(toks); i++ {
		if i+1 < len(toks) && phrase(toks[i], toks[i+1]) {
			a, b := toks[i], toks[i+1]
			start := atStart(out)
			isYouKnow := strings.EqualFold(a.core, "you")
			switch {
			case start && b.trail == ",":
				if i+2 < len(toks) {
					toks[i+2].cap = true
				}
				i++
				continue
			case isYouKnow && !start && strings.HasSuffix(out[len(out)-1].trail, ",") && !strings.EqualFold(out[len(out)-1].core, "know"):
				prev := &out[len(out)-1]
				if b.trail == "," {
					prev.trail = strings.TrimSuffix(prev.trail, ",")
					i++
					continue
				}
				if end := sentenceEnd(b.trail); end == "." || end == "!" {
					prev.trail = strings.TrimSuffix(prev.trail, ",") + end
					i++
					continue
				}
				if b.trail == "" && i+2 == len(toks) {
					prev.trail = strings.TrimSuffix(prev.trail, ",")
					i++
					continue
				}
			}
		}
		out = append(out, toks[i])
	}
	return out
}

// collapse removes immediate repetitions ("the the", "we, we") and false
// starts ("I- I", "abso- absolutely", "we— we"). Numbers, names, negations,
// "like" and words that may double in grammar are never collapsed.
func collapse(toks []token) []token {
	var out []token
	for _, t := range toks {
		for len(out) > 0 {
			p := out[len(out)-1]
			startP := len(out) == 1 || endsSentence(out[len(out)-2])
			switch {
			case dashTrail(p.trail) && isFalseStart(p.core, t.core) && t.lead == "":
				if startP && startsUpper(p.core) {
					t.cap = true
				}
				t.lead = p.lead + t.lead
				t.cap = t.cap || p.cap
				out = out[:len(out)-1]
				continue
			case repeatable(p, t, startP):
				t.core = p.core // keep the first word's case
				t.lead = p.lead + t.lead
				t.cap = t.cap || p.cap
				out = out[:len(out)-1]
				continue
			}
			break
		}
		out = append(out, t)
	}
	return out
}

func dashTrail(tr string) bool {
	return tr == "-" || tr == "—" || tr == "–"
}

// isFalseStart reports whether frag is a cut-off start of word ("abso" of
// "absolutely", "I" of "I").
func isFalseStart(frag, word string) bool {
	if frag == "" || word == "" || hasDigit(frag) || !latinWord(frag) || !latinWord(word) {
		return false
	}
	return strings.HasPrefix(strings.ToLower(word), strings.ToLower(frag))
}

func repeatable(p, t token, startP bool) bool {
	if p.core == "" || !strings.EqualFold(p.core, t.core) || t.lead != "" {
		return false
	}
	if p.trail != "" && p.trail != "," {
		return false
	}
	c := p.core
	lower := strings.ToLower(c)
	if hasDigit(c) || !latinWord(c) || isNegation(lower) || numberWords[lower] || keepDouble[lower] {
		return false
	}
	// A capitalized word is a name unless it only opens the sentence and the
	// repeat is lower case ("The the plan"). "I" is not a name.
	if c != "I" && startsUpper(c) && (!startP || startsUpper(t.core)) {
		return false
	}
	if c != "I" && startsUpper(t.core) && !startsUpper(c) {
		return false
	}
	return true
}

var keepDouble = map[string]bool{
	"like": true, "that": true, "had": true, "is": true, "do": true, "does": true,
	"did": true, "so": true,
	// Repeated answers and greetings are emphasis, not disfluency.
	"yes": true, "yeah": true, "yep": true, "ok": true, "okay": true, "right": true,
	"sure": true, "bye": true, "hi": true, "hello": true, "thanks": true,
	"sí": true, "si": true, "oui": true, "ja": true,
}

var numberWords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`zero oh one two three four five six seven eight nine ten
		eleven twelve thirteen fourteen fifteen sixteen seventeen eighteen nineteen twenty
		thirty forty fifty sixty seventy eighty ninety hundred thousand million billion
		trillion half quarter double triple percent`) {
		numberWords[w] = true
	}
}

func isNegation(w string) bool {
	switch w {
	case "no", "not", "never", "nothing", "nobody", "none", "nor", "neither", "nope", "nah", "cannot":
		return true
	}
	return strings.HasSuffix(w, "n't") || strings.HasSuffix(w, "n’t")
}

func isNumber(s string) bool { return hasDigit(s) || numberWords[strings.ToLower(s)] }

func hasDigit(s string) bool {
	for _, r := range s {
		if unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

func startsUpper(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return unicode.IsUpper(r)
}

// latinWord reports whether every letter of s is Latin script.
func latinWord(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) && !unicode.Is(unicode.Latin, r) {
			return false
		}
	}
	return true
}

func hasLatin(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Latin, r) {
			return true
		}
	}
	return false
}

func onlyPunct(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return false
		}
	}
	return true
}

var spaceBeforePunct = regexp.MustCompile(` +([,.!?;:])`)

func render(toks []token) string {
	parts := make([]string, 0, len(toks))
	for i, t := range toks {
		start := i == 0 || endsSentence(toks[i-1])
		if t.cap && start {
			t.core = capitalize(t.core)
		}
		parts = append(parts, t.String())
	}
	s := strings.Join(parts, " ")
	s = spaceBeforePunct.ReplaceAllString(s, "$1")
	s = strings.TrimLeft(s, ",;: ")
	return strings.TrimSpace(s)
}

// capitalize upper-cases the first letter of a plain lower-case word; words
// with inner capitals ("iPhone") stay as they are.
func capitalize(w string) string {
	r, n := utf8.DecodeRuneInString(w)
	if !unicode.IsLower(r) || strings.ToLower(w[n:]) != w[n:] {
		return w
	}
	return string(unicode.ToUpper(r)) + w[n:]
}
