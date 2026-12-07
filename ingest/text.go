package ingest

import (
	"regexp"
	"strings"

	"github.com/doluz/meeting-codec/format"
)

// parseText tries the plain-text dialects in order: Otter, Google Meet, timed
// lines, "Name: text" lines, then plain paragraphs.
func parseText(t *format.Transcript, lines []string) {
	for _, p := range []func(*format.Transcript, []string) bool{parseOtter, parseMeet, parseTimed, parseSpeakerLines} {
		if p(t, lines) {
			return
		}
	}
	parseParagraphs(t, lines)
}

func nonEmpty(lines []string) int {
	n := 0
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			n++
		}
	}
	return n
}

// otterHeaderRe matches an Otter.ai turn header: "Ana Ruiz  0:03" (two or
// more spaces or a tab between the name and the time).
var otterHeaderRe = regexp.MustCompile(`^(\S.*?)(?: {2,}|\t+)(\d{1,2}:\d{2}(?::\d{2})?)\s*$`)

var otterFooterRe = regexp.MustCompile(`(?i)^transcribed by https?://otter\.ai`)

func otterHeader(l string) (string, int64, bool) {
	m := otterHeaderRe.FindStringSubmatch(strings.TrimRight(l, " \t"))
	if m == nil {
		return "", 0, false
	}
	name, ok := speakerName(m[1])
	if !ok {
		return "", 0, false
	}
	ms, ok := parseClock(m[2])
	return name, ms, ok
}

// parseOtter reads Otter.ai exports: a header line with the speaker and the
// time, then the text lines of the turn.
func parseOtter(t *format.Transcript, lines []string) bool {
	headers, blocks, inBlock := 0, 0, false
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			inBlock = false
			continue
		}
		if !inBlock {
			blocks++
			inBlock = true
		}
		if _, _, ok := otterHeader(l); ok {
			headers++
		}
	}
	if headers == 0 || headers*2 < blocks {
		return false
	}
	var us []format.Utterance
	var head []string
	for _, l := range lines {
		trimmed := strings.TrimSpace(l)
		if name, ms, ok := otterHeader(l); ok {
			us = append(us, format.Utterance{Speaker: name, StartMS: ms, EndMS: noEnd})
			continue
		}
		switch {
		case trimmed == "" || otterFooterRe.MatchString(trimmed):
		case len(us) == 0:
			head = append(head, l)
		default:
			us[len(us)-1].Text = joinText(us[len(us)-1].Text, trimmed)
		}
	}
	parseHeader(t, head)
	fillEnds(us)
	t.Utterances = us
	return true
}

var clockOnlyRe = regexp.MustCompile(`^[\[(]?(` + clockPat + `)[\])]?$`)

// parseMeet reads Google Meet transcript exports: header lines, then
// timestamp-only lines, each followed by "Name: text" lines. Several lines
// under one timestamp share the time until the next timestamp evenly.
func parseMeet(t *format.Transcript, lines []string) bool {
	first := -1
	clocks, named, other := 0, 0, 0
	for i, l := range lines {
		l = strings.TrimSpace(l)
		switch {
		case l == "":
		case clockOnlyRe.MatchString(l):
			if first < 0 {
				first = i
			}
			clocks++
		case first < 0:
		default:
			if _, _, ok := splitSpeaker(l); ok {
				named++
			} else {
				other++
			}
		}
	}
	if clocks == 0 || named == 0 || named <= other {
		return false
	}
	parseHeader(t, lines[:first])
	type group struct {
		at    int64
		first int // index of the group's first utterance
	}
	var groups []group
	var us []format.Utterance
	for _, l := range lines[first:] {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		if m := clockOnlyRe.FindStringSubmatch(l); m != nil {
			ms, _ := parseClock(m[1])
			groups = append(groups, group{at: ms, first: len(us)})
			continue
		}
		if name, text, ok := splitSpeaker(l); ok {
			us = append(us, format.Utterance{Speaker: name, Text: text})
			continue
		}
		if len(us) == 0 {
			us = append(us, format.Utterance{Text: l})
			continue
		}
		us[len(us)-1].Text = joinText(us[len(us)-1].Text, l)
	}
	for gi, g := range groups {
		end := len(us)
		if gi+1 < len(groups) {
			end = groups[gi+1].first
		}
		part := us[g.first:end]
		if len(part) == 0 {
			continue
		}
		if gi+1 < len(groups) && groups[gi+1].at > g.at {
			step := (groups[gi+1].at - g.at) / int64(len(part))
			for k := range part {
				part[k].StartMS = g.at + int64(k)*step
				part[k].EndMS = g.at + int64(k+1)*step
			}
			continue
		}
		synthTimes(part, g.at)
	}
	t.Utterances = us
	return true
}

// Timed-line patterns. Each gives the clock and the rest of the line; the
// rest may start with "Name: ".
var timedRes = []*regexp.Regexp{
	regexp.MustCompile(`^\[(` + clockPat + `)\]\s*(.*)$`),      // [00:01:02] Name: text
	regexp.MustCompile(`^\((` + clockPat + `)\)\s*(.*)$`),      // (01:02) Name: text
	regexp.MustCompile(`^(` + clockPat + `)\s*[-–—|]\s+(.*)$`), // 01:02 - Name: text
	regexp.MustCompile(`^(` + clockPat + `)\s+(\S.*)$`),        // 00:01:02 Name: text
	regexp.MustCompile(`^(` + clockPat + `)\s*$`),              // a bare time (rare here)
}

// nameTimedRe matches "Name (01:02): text" and "Name [01:02]: text".
var nameTimedRe = regexp.MustCompile(`^(.+?)\s*[\[(](` + clockPat + `)[\])]\s*:?\s+(.*)$`)

func timedLine(l string) (speaker, text string, ms int64, ok bool) {
	if m := nameTimedRe.FindStringSubmatch(l); m != nil {
		if name, good := speakerName(m[1]); good {
			if ms, good := parseClock(m[2]); good {
				return name, m[3], ms, true
			}
		}
	}
	for _, re := range timedRes {
		m := re.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		ms, good := parseClock(m[1])
		if !good {
			continue
		}
		rest := ""
		if len(m) > 2 {
			rest = m[2]
		}
		if name, text, named := splitSpeaker(rest); named {
			return name, text, ms, true
		}
		return "", rest, ms, true
	}
	return "", "", 0, false
}

// parseTimed reads lines that carry their own time: "[00:01:02] Name: text",
// "00:01:02 Name: text", "(01:02) Name: text", "Name (01:02): text",
// "01:02 - Name: text".
func parseTimed(t *format.Transcript, lines []string) bool {
	timed, first := 0, -1
	for i, l := range lines {
		if _, _, _, ok := timedLine(strings.TrimSpace(l)); ok {
			timed++
			if first < 0 {
				first = i
			}
		}
	}
	if timed == 0 || timed*2 < nonEmpty(lines) {
		return false
	}
	var us []format.Utterance
	if !parseHeader(t, lines[:first]) {
		us = append(us, paragraphs(lines[:first])...)
		for i := range us {
			us[i].EndMS = noEnd
		}
	}
	for _, l := range lines[first:] {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		if speaker, text, ms, ok := timedLine(l); ok {
			us = append(us, format.Utterance{Speaker: speaker, StartMS: ms, EndMS: noEnd, Text: text})
			continue
		}
		us[len(us)-1].Text = joinText(us[len(us)-1].Text, l)
	}
	fillEnds(us)
	t.Utterances = us
	return true
}

// parseSpeakerLines reads "Name: text" lines with no times and synthesizes
// times at 150 words per minute. Most non-empty lines must match, and a file
// of mostly different names ("Owner: Ana", "Due: Friday") is not a transcript.
func parseSpeakerLines(t *format.Transcript, lines []string) bool {
	named, first := 0, -1
	names := map[string]bool{}
	for i, l := range lines {
		if name, _, ok := splitSpeaker(strings.TrimSpace(l)); ok {
			named++
			names[name] = true
			if first < 0 {
				first = i
			}
		}
	}
	if named == 0 || named*2 <= nonEmpty(lines) {
		return false
	}
	if named >= 6 && len(names)*3 > named*2 {
		return false
	}
	var us []format.Utterance
	if !parseHeader(t, lines[:first]) {
		us = append(us, paragraphs(lines[:first])...)
	}
	for _, l := range lines[first:] {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		if name, text, ok := splitSpeaker(l); ok {
			us = append(us, format.Utterance{Speaker: name, Text: text})
			continue
		}
		us[len(us)-1].Text = joinText(us[len(us)-1].Text, l)
	}
	synthTimes(us, 0)
	t.Utterances = us
	return true
}

// paragraphs turns blank-line separated blocks into speaker-less utterances.
func paragraphs(lines []string) []format.Utterance {
	var us []format.Utterance
	open := false
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if l == "" {
			open = false
			continue
		}
		if !open {
			us = append(us, format.Utterance{})
			open = true
		}
		us[len(us)-1].Text = joinText(us[len(us)-1].Text, l)
	}
	return us
}

// parseParagraphs is the last resort: one utterance per paragraph, no
// speaker, synthesized times. A leading date-only line sets StartedAt.
func parseParagraphs(t *format.Transcript, lines []string) {
	for i, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		if d, ok := parseDateLine(l); ok {
			if t.StartedAt.IsZero() {
				t.StartedAt = d
			}
			lines = lines[i+1:]
		}
		break
	}
	us := paragraphs(lines)
	synthTimes(us, 0)
	t.Utterances = us
}
