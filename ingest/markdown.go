package ingest

import (
	"regexp"
	"strings"

	"github.com/doluz/meeting-codec/format"
)

var (
	headingRe  = regexp.MustCompile(`^#{1,6}\s+(.*?)\s*#*\s*$`)
	hrRe       = regexp.MustCompile(`^(?:-{3,}|\*{3,}|_{3,})$`)
	minuteRe   = regexp.MustCompile(`^##\s+(\d+:\d{2}(?::\d{2})?)\s*$`)
	codecRe    = regexp.MustCompile(`^(\S+) :(\d{1,2}(?:\.\d{1,3})?)(?: (.*))?$`)
	speakersRe = regexp.MustCompile(`(?i)^speakers:\s*(.*)$`)
)

// parseMarkdown reads the codec's own transcript.md, then Markdown speaker
// styles, then falls back to the plain-text dialects.
func parseMarkdown(t *format.Transcript, lines []string) {
	if parseCodecMD(t, lines) || parseMDSpeakers(t, lines) {
		return
	}
	var rest []string
	for _, l := range lines {
		trimmed := strings.TrimSpace(l)
		if m := headingRe.FindStringSubmatch(trimmed); m != nil {
			if t.Title == "" && strings.HasPrefix(trimmed, "# ") {
				t.Title = m[1]
			}
			continue
		}
		if hrRe.MatchString(trimmed) {
			continue
		}
		rest = append(rest, l)
	}
	parseText(t, rest)
}

// parseCodecMD reads the codec's transcript.md:
//
//	# Title
//	2026-11-04 · rev 2 · 52:10
//	speakers: A=Ana Ruiz · B=Ben Kim
//
//	## 0:00
//	A :05 text
//
// A line's time is its minute header plus its seconds.
func parseCodecMD(t *format.Transcript, lines []string) bool {
	minutes, coded, body := 0, 0, 0
	for _, l := range lines {
		l = strings.TrimSpace(l)
		switch {
		case l == "":
		case minuteRe.MatchString(l):
			minutes++
		case minutes == 0:
		case codecRe.MatchString(l):
			coded++
			body++
		default:
			body++
		}
	}
	if minutes == 0 || coded == 0 || coded*2 < body {
		return false
	}
	names := map[string]string{}
	var ids []string
	var us []format.Utterance
	var base int64
	duration := int64(-1)
	seenMinute := false
	for _, l := range lines {
		l = strings.TrimSpace(l)
		switch {
		case l == "":
			continue
		case !seenMinute && strings.HasPrefix(l, "# "):
			if t.Title == "" {
				t.Title = strings.TrimSpace(l[2:])
			}
			continue
		case speakersRe.MatchString(l):
			for _, part := range strings.Split(speakersRe.FindStringSubmatch(l)[1], "·") {
				if id, name, ok := strings.Cut(strings.TrimSpace(part), "="); ok {
					names[strings.TrimSpace(id)] = strings.TrimSpace(name)
				}
			}
			continue
		}
		if m := minuteRe.FindStringSubmatch(l); m != nil {
			base, _ = parseClock(m[1])
			seenMinute = true
			continue
		}
		if seenMinute && headingRe.MatchString(l) {
			continue
		}
		if !seenMinute {
			for _, part := range strings.Split(l, "·") {
				part = strings.TrimSpace(part)
				if d, ok := parseDateLine(part); ok && t.StartedAt.IsZero() {
					t.StartedAt = d
				} else if ms, ok := parseClock(part); ok && clockOnlyRe.MatchString(part) {
					duration = ms
				}
			}
			continue
		}
		if m := codecRe.FindStringSubmatch(l); m != nil {
			sec, _ := parseClock(m[2])
			us = append(us, format.Utterance{StartMS: base + sec, EndMS: noEnd, Text: m[3]})
			ids = append(ids, m[1])
			continue
		}
		if len(us) > 0 {
			us[len(us)-1].Text = joinText(us[len(us)-1].Text, l)
		}
	}
	for i, id := range ids {
		switch name, ok := names[id]; {
		case ok:
			us[i].Speaker = name
		case id == "?" || id == "-" || id == "_" || id == "—":
			us[i].Speaker = ""
		default:
			us[i].Speaker = id
		}
	}
	fillEnds(us)
	if n := len(us); n > 0 && duration > us[n-1].StartMS {
		us[n-1].EndMS = duration
	}
	t.Utterances = us
	return true
}

var (
	mdBoldTimeRe = regexp.MustCompile(`^\*\*(.+?)\*\*\s*[\[(](` + clockPat + `)[\])]\s*:?\s*(.*)$`)
	mdBoldInRe   = regexp.MustCompile(`^\*\*(.+?):\*\*\s*(.*)$`)
	mdBoldOutRe  = regexp.MustCompile(`^\*\*(.+?)\*\*\s*:\s*(.*)$`)
)

// mdSpeaker reads "**Name** (00:01:02): text", "**Name:** text",
// "**Name**: text", "- Name: text", "> Name: text" and "Name: text".
func mdSpeaker(l string) (name, text string, ms int64, timed, ok bool) {
	l = strings.TrimSpace(l)
	for _, p := range []string{"- ", "* ", "+ ", "> "} {
		if strings.HasPrefix(l, p) {
			l = strings.TrimSpace(l[len(p):])
			break
		}
	}
	if m := mdBoldTimeRe.FindStringSubmatch(l); m != nil {
		if n, good := speakerName(strings.TrimSuffix(m[1], ":")); good {
			if ms, good := parseClock(m[2]); good {
				return n, m[3], ms, true, true
			}
		}
	}
	for _, re := range []*regexp.Regexp{mdBoldInRe, mdBoldOutRe} {
		if m := re.FindStringSubmatch(l); m != nil {
			if n, good := speakerName(m[1]); good {
				return n, m[2], 0, false, true
			}
		}
	}
	if n, rest, good := splitSpeaker(l); good {
		return n, rest, 0, false, true
	}
	return "", "", 0, false, false
}

// parseMDSpeakers reads Markdown transcripts with one speaker turn per line.
func parseMDSpeakers(t *format.Transcript, lines []string) bool {
	matched, body, first := 0, 0, -1
	for i, l := range lines {
		l = strings.TrimSpace(l)
		if l == "" || headingRe.MatchString(l) || hrRe.MatchString(l) {
			continue
		}
		body++
		if _, _, _, _, ok := mdSpeaker(l); ok {
			matched++
			if first < 0 {
				first = i
			}
		}
	}
	if matched == 0 || matched*2 <= body {
		return false
	}
	var head []string
	for _, l := range lines[:first] {
		trimmed := strings.TrimSpace(l)
		if m := headingRe.FindStringSubmatch(trimmed); m != nil {
			if t.Title == "" && strings.HasPrefix(trimmed, "# ") {
				t.Title = m[1]
			}
			continue
		}
		head = append(head, l)
	}
	parseHeader(t, head)
	var us []format.Utterance
	anyTimed := false
	for _, l := range lines[first:] {
		l = strings.TrimSpace(l)
		if l == "" || headingRe.MatchString(l) || hrRe.MatchString(l) {
			continue
		}
		if name, text, ms, timed, ok := mdSpeaker(l); ok {
			u := format.Utterance{Speaker: name, Text: text, StartMS: ms, EndMS: noEnd}
			if !timed && len(us) > 0 {
				u.StartMS = us[len(us)-1].StartMS
			}
			anyTimed = anyTimed || timed
			us = append(us, u)
			continue
		}
		us[len(us)-1].Text = joinText(us[len(us)-1].Text, strings.TrimPrefix(l, "> "))
	}
	if anyTimed {
		fillEnds(us)
	} else {
		synthTimes(us, 0)
	}
	t.Utterances = us
	return true
}
