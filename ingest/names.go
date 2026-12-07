package ingest

import (
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/doluz/meeting-codec/format"
)

var emailRe = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)

// notNames are words that open "Word: text" lines in ordinary notes and prose.
var notNames = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`the a an is are was were be to of and or in on at for with by from
		we i it this that these those my our your their its he she they you me us them
		note notes nb ps example examples summary agenda update updates action actions item items
		todo to-do re subject date time title transcript attendees participants topic topics
		decision decisions question questions next step steps warning tip important result results
		status owner due goal goals problem solution answer reason source link url http https
		meeting call recording duration location where when why how what who which here there`) {
		notNames[w] = true
	}
}

// speakerName reports whether s looks like a speaker label: 1 to 4 words, at
// most 40 characters, no sentence punctuation and no common prose words.
func speakerName(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" || utf8.RuneCountInString(s) > 40 {
		return "", false
	}
	if emailRe.MatchString(s) {
		return s, true
	}
	first, _ := utf8.DecodeRuneInString(s)
	if !unicode.IsLetter(first) {
		return "", false
	}
	words := strings.Fields(s)
	if len(words) > 4 {
		return "", false
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) || unicode.IsSpace(r) {
			continue
		}
		if !strings.ContainsRune("'’-.()&_@", r) {
			return "", false
		}
	}
	for _, w := range words {
		if notNames[strings.ToLower(w)] {
			return "", false
		}
		// A period only ends an initial or a short title: "J.", "Dr.", "Jr.".
		if i := strings.IndexByte(w, '.'); i >= 0 && (i != len(w)-1 || utf8.RuneCountInString(w) > 4) {
			return "", false
		}
	}
	return s, true
}

// splitSpeaker splits "Name: text" (or the full-width "名前：text") into name
// and text.
func splitSpeaker(line string) (name, text string, ok bool) {
	i := strings.Index(line, ":")
	rest := ""
	if j := strings.Index(line, "："); j > 0 && (i < 0 || j < i) {
		i, rest = j, line[j+len("："):]
	} else if i > 0 {
		rest = line[i+1:]
		if rest != "" && rest[0] != ' ' && rest[0] != '\t' {
			return "", "", false // "10:30", "https://"
		}
	}
	if i <= 0 {
		return "", "", false
	}
	name, ok = speakerName(line[:i])
	if !ok {
		return "", "", false
	}
	return name, strings.TrimSpace(rest), true
}

// clockRe matches m:ss, h:mm:ss and mm:ss with an optional fraction.
const clockPat = `\d{1,2}(?::\d{2}){1,2}(?:[.,]\d{1,3})?`

func parseClock(s string) (int64, bool) {
	ms, err := format.ParseClock(strings.ReplaceAll(strings.TrimSpace(s), ",", "."))
	return ms, err == nil
}

var dateLayouts = []string{
	time.RFC3339,
	"2006-01-02T15:04:05",
	"2006-01-02T15:04",
	"2006-01-02 15:04:05",
	"2006-01-02 15:04",
	"2006-01-02",
	"Jan 2, 2006",
	"January 2, 2006",
	"Jan 2, 2006, 3:04 PM",
	"Jan 2, 2006 3:04 PM",
	"January 2, 2006, 3:04 PM",
	"January 2, 2006 3:04 PM",
	"Mon, Jan 2, 2006",
	"Monday, January 2, 2006",
	"Monday, January 2, 2006, 3:04 PM",
	"Monday, January 2, 2006 3:04 PM",
	"2 January 2006",
	"2 Jan 2006",
}

// parseDateLine parses a line that holds only a date (and maybe a time),
// optionally after "Date:".
func parseDateLine(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if k, v, ok := strings.Cut(s, ":"); ok && strings.EqualFold(strings.TrimSpace(k), "date") {
		s = strings.TrimSpace(v)
	}
	s = strings.Join(strings.Fields(s), " ")
	// A date without a zone is the user's local date.
	for _, l := range dateLayouts {
		if t, err := time.ParseInLocation(l, s, time.Local); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

var isoDateRe = regexp.MustCompile(`\b(\d{4}-\d{2}-\d{2})(?:[T ](\d{2}:\d{2}))?\b`)

// findDate finds an ISO date anywhere in a header line.
func findDate(s string) (time.Time, bool) {
	if t, ok := parseDateLine(s); ok {
		return t, true
	}
	m := isoDateRe.FindStringSubmatch(s)
	if m == nil {
		return time.Time{}, false
	}
	if m[2] != "" {
		if t, err := time.ParseInLocation("2006-01-02 15:04", m[1]+" "+m[2], time.Local); err == nil {
			return t, true
		}
	}
	t, err := time.ParseInLocation("2006-01-02", m[1], time.Local)
	return t, err == nil
}

var transcriptSuffixRe = regexp.MustCompile(`(?i)\s*[-–—|:]?\s*transcript\s*$`)

// parseHeader reads title and date from the lines before a transcript body.
// It reports false when the lines do not look like a short header.
func parseHeader(t *format.Transcript, lines []string) bool {
	var kept []string
	for _, l := range lines {
		if l = strings.TrimSpace(l); l != "" {
			kept = append(kept, l)
		}
	}
	if len(kept) > 6 {
		return false
	}
	for _, l := range kept {
		if utf8.RuneCountInString(l) > 120 {
			return false
		}
	}
	skipNext := false
	for _, l := range kept {
		if skipNext {
			skipNext = false
			continue
		}
		l = strings.TrimSpace(strings.TrimLeft(l, "#"))
		lower := strings.ToLower(l)
		switch {
		case lower == "transcript" || lower == "meeting transcript":
			continue
		case lower == "attendees" || lower == "participants":
			skipNext = true
			continue
		}
		if d, ok := findDate(l); ok {
			if t.StartedAt.IsZero() {
				t.StartedAt = d
			}
			if _, whole := parseDateLine(l); whole {
				continue
			}
		}
		if t.Title == "" {
			t.Title = strings.TrimSpace(transcriptSuffixRe.ReplaceAllString(l, ""))
		}
	}
	return true
}
