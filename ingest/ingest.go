// Package ingest parses meeting transcript files (WebVTT, SRT, plain text,
// Markdown and JSON exports from meeting tools) into format.Transcript. It
// keeps the text verbatim; compaction and redaction happen elsewhere.
package ingest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/doluz/meeting-codec/format"
)

// Formats lists the supported extensions.
var Formats = []string{".vtt", ".srt", ".txt", ".json", ".md"}

// msPerWord synthesizes times for sources without them: 150 words per minute.
const msPerWord = 400

// noEnd marks an utterance whose end time the source did not give; fillEnds
// replaces it.
const noEnd = -1

// Parse detects the format from the file name's extension and the content, and parses it.
func Parse(name string, data []byte) (*format.Transcript, error) {
	raw := bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil, fmt.Errorf("ingest: %s: empty transcript", name)
	}
	ext := strings.ToLower(filepath.Ext(name))
	t := &format.Transcript{}
	looksJSON := trimmed[0] == '{' || trimmed[0] == '['
	switch {
	case looksJSON && json.Valid(raw), ext == ".json":
		if !json.Valid(raw) {
			var v any
			err := json.Unmarshal(raw, &v)
			return nil, fmt.Errorf("ingest: %s: invalid JSON: %v", name, err)
		}
		t.Payload = append(json.RawMessage(nil), raw...)
		if err := parseJSON(t, raw); err != nil {
			return nil, fmt.Errorf("ingest: %s: %w", name, err)
		}
	default:
		payload, err := json.Marshal(string(data))
		if err != nil {
			return nil, fmt.Errorf("ingest: %s: %w", name, err)
		}
		t.Payload = payload
		switch {
		case ext == ".vtt" || ext == ".srt" || isCueFile(text):
			parseCues(t, text)
		case ext == ".md" || ext == ".markdown":
			parseMarkdown(t, strings.Split(text, "\n"))
		default:
			parseText(t, strings.Split(text, "\n"))
		}
	}
	finalize(t)
	return t, nil
}

// ParseFile reads a file and parses it. Source = "file", SourceID = absolute
// path, SourceRev = format.HashText(string(data)). The title comes from the
// content when it has one, else from the file name. StartedAt comes from the
// content, else from a date in the file name, else the modification time.
func ParseFile(path string) (*format.Transcript, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("ingest: %w", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("ingest: %w", err)
	}
	base := filepath.Base(path)
	t, err := Parse(base, data)
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("ingest: %w", err)
	}
	t.Source = "file"
	t.SourceID = abs
	t.SourceRev = format.HashText(string(data))

	title, date, hasClock := nameMeta(strings.TrimSuffix(base, filepath.Ext(base)))
	if t.Title == "" {
		t.Title = title
	}
	switch {
	case t.StartedAt.IsZero() && !date.IsZero():
		t.StartedAt = date
	case t.StartedAt.IsZero():
		t.StartedAt = info.ModTime().UTC()
	case hasClock && isMidnight(t.StartedAt) && sameDay(t.StartedAt, date):
		t.StartedAt = date // the file name adds the time of day
	}
	return t, nil
}

var nameDateRe = regexp.MustCompile(`(\d{4})-(\d{2})-(\d{2})(?:[T_ ](\d{2})[:\-.h]?(\d{2}))?`)

// nameMeta reads a title and a start time from a file name without its
// extension: "2026-11-04_1030 pricing-review" -> "pricing review", 10:30.
func nameMeta(stem string) (title string, at time.Time, hasClock bool) {
	if loc := nameDateRe.FindStringSubmatchIndex(stem); loc != nil {
		m := nameDateRe.FindStringSubmatch(stem)
		layout, value := "2006-01-02", m[1]+"-"+m[2]+"-"+m[3]
		if m[4] != "" {
			layout, value = layout+" 15:04", value+" "+m[4]+":"+m[5]
		}
		// A time in a file name is the user's local time.
		if d, err := time.ParseInLocation(layout, value, time.Local); err == nil {
			at, hasClock = d, m[4] != ""
		} else if d, err := time.ParseInLocation("2006-01-02", m[1]+"-"+m[2]+"-"+m[3], time.Local); err == nil {
			at = d
		}
		if !at.IsZero() {
			sep := func(r rune) bool { return unicode.IsSpace(r) || r == '_' || r == '-' || r == '.' }
			switch {
			case strings.TrimLeftFunc(stem[:loc[0]], sep) == "":
				stem = stem[loc[1]:]
			case strings.TrimRightFunc(stem[loc[1]:], sep) == "":
				stem = stem[:loc[0]]
			}
		}
	}
	stem = strings.NewReplacer("-", " ", "_", " ").Replace(stem)
	title = strings.Join(strings.Fields(stem), " ")
	if title == strings.ToLower(title) {
		// "pricing-review" -> "Pricing review"
		r := []rune(title)
		if len(r) > 0 {
			r[0] = unicode.ToUpper(r[0])
		}
		title = string(r)
	}
	return title, at, hasClock
}

func isMidnight(t time.Time) bool {
	h, m, s := t.Clock()
	return h == 0 && m == 0 && s == 0 && t.Nanosecond() == 0
}

func sameDay(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}

// finalize trims and drops empty utterances, sorts them by start (stable, so
// overlapping cues keep source order) and builds the participant list:
// speakers in order of first appearance, then listed-but-silent people.
func finalize(t *format.Transcript) {
	us := make([]format.Utterance, 0, len(t.Utterances))
	for _, u := range t.Utterances {
		u.Text = strings.TrimSpace(u.Text)
		u.Speaker = strings.TrimSpace(u.Speaker)
		u.Email = strings.TrimSpace(u.Email)
		if u.Text == "" {
			continue
		}
		if u.StartMS < 0 {
			u.StartMS = 0
		}
		if u.EndMS < u.StartMS {
			u.EndMS = u.StartMS
		}
		us = append(us, u)
	}
	sort.SliceStable(us, func(i, j int) bool { return us[i].StartMS < us[j].StartMS })
	t.Utterances = us
	t.Participants = participants(us, t.Participants)
}

func participants(us []format.Utterance, listed []format.Participant) []format.Participant {
	var out []format.Participant
	byName := map[string]int{}
	byEmail := map[string]int{}
	add := func(name, email string) {
		name, email = strings.TrimSpace(name), strings.TrimSpace(email)
		if name == "" {
			name = email
		}
		if name == "" {
			return
		}
		key := strings.ToLower(name)
		i, ok := byName[key]
		if !ok && email != "" {
			i, ok = byEmail[strings.ToLower(email)]
		}
		if ok {
			if out[i].Email == "" && email != "" {
				out[i].Email = email
				byEmail[strings.ToLower(email)] = i
			}
			return
		}
		out = append(out, format.Participant{Name: name, Email: email})
		byName[key] = len(out) - 1
		if email != "" {
			byEmail[strings.ToLower(email)] = len(out) - 1
		}
	}
	for _, u := range us {
		if u.Speaker != "" {
			add(u.Speaker, u.Email)
		}
	}
	for _, p := range listed {
		add(p.Name, p.Email)
	}
	return out
}

// fillEnds gives each utterance without an end time the start of the next
// later utterance, or for the last one a duration from its word count.
func fillEnds(us []format.Utterance) {
	var later []int64 // starts after i, kept increasing from the top (next-greater stack)
	for i := len(us) - 1; i >= 0; i-- {
		start := us[i].StartMS
		for len(later) > 0 && later[len(later)-1] <= start {
			later = later[:len(later)-1]
		}
		if us[i].EndMS == noEnd {
			if len(later) > 0 {
				us[i].EndMS = later[len(later)-1]
			} else {
				us[i].EndMS = start + int64(wordCount(us[i].Text))*msPerWord
			}
		}
		later = append(later, start)
	}
}

// synthTimes sets times at 150 words per minute, cumulatively from base.
func synthTimes(us []format.Utterance, base int64) {
	words := int64(0)
	for i := range us {
		us[i].StartMS = base + words*msPerWord
		words += int64(wordCount(us[i].Text))
		us[i].EndMS = base + words*msPerWord
	}
}

// wordCount counts words for time synthesis. Scripts written without spaces
// (Chinese, Japanese, Thai) count one word per two characters.
func wordCount(s string) int {
	n := 0
	for _, f := range strings.Fields(s) {
		dense, other := 0, false
		for _, r := range f {
			switch {
			case unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai) || (r >= 0x3000 && r <= 0x30FF):
				dense++
			case unicode.IsLetter(r) || unicode.IsDigit(r):
				other = true
			}
		}
		switch {
		case dense > 0:
			n += (dense + 1) / 2
			if other {
				n++
			}
		default:
			n++
		}
	}
	if n == 0 {
		n = 1
	}
	return n
}

// joinText appends a continuation line to an utterance's text.
func joinText(a, b string) string {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + " " + b
}
