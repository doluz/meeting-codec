package ingest

import (
	"html"
	"regexp"
	"strings"

	"github.com/doluz/meeting-codec/format"
)

// cueTimeRe matches a WebVTT or SRT timing line; cue settings after the end
// time are ignored.
var cueTimeRe = regexp.MustCompile(`^\s*(\d+(?::\d{2}){1,2}(?:[.,]\d+)?)\s*-->\s*(\d+(?::\d{2}){1,2}(?:[.,]\d+)?)(?:\s|$)`)

type cue struct {
	start, end int64
	lines      []string
}

// isCueFile sniffs WebVTT or SRT content regardless of the extension.
func isCueFile(text string) bool {
	n := 0
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		if n == 0 && strings.HasPrefix(l, "WEBVTT") {
			return true
		}
		if cueTimeRe.MatchString(l) {
			return true
		}
		if n++; n >= 10 {
			return false
		}
	}
	return false
}

func isBlockKeyword(l string) bool {
	for _, k := range []string{"NOTE", "STYLE", "REGION"} {
		if l == k || strings.HasPrefix(l, k+" ") || strings.HasPrefix(l, k+"\t") {
			return true
		}
	}
	return false
}

// readCues splits WebVTT or SRT text into cues. It skips the WEBVTT header
// and NOTE/STYLE/REGION blocks, drops cue ids, and keeps text that a stray
// blank line cut off by adding it to the cue before.
func readCues(text string) (cues []cue, lang string) {
	lines := strings.Split(text, "\n")
	i := 0
	if len(lines) > 0 && strings.HasPrefix(strings.TrimSpace(lines[0]), "WEBVTT") {
		for i = 1; i < len(lines) && strings.TrimSpace(lines[i]) != "" && !cueTimeRe.MatchString(lines[i]); i++ {
			if k, v, ok := strings.Cut(lines[i], ":"); ok && strings.EqualFold(strings.TrimSpace(k), "language") {
				lang = strings.TrimSpace(v)
			}
		}
	}
	inCue, skipping, blockStart := false, false, true
	lastText := -1 // line index of the last text line added to a cue
	var pending []string
	flush := func() {
		if len(cues) > 0 {
			c := &cues[len(cues)-1]
			c.lines = append(c.lines, pending...)
		}
		pending = nil
	}
	for ; i < len(lines); i++ {
		l := strings.TrimSpace(lines[i])
		if l == "" {
			flush()
			inCue, skipping, blockStart = false, false, true
			continue
		}
		if skipping {
			continue
		}
		if blockStart && !inCue && isBlockKeyword(l) {
			skipping = true
			continue
		}
		blockStart = false
		if m := cueTimeRe.FindStringSubmatch(l); m != nil {
			start, ok1 := parseClock(m[1])
			end, ok2 := parseClock(m[2])
			if ok1 && ok2 {
				// The line just before a timing line is a cue id.
				if len(pending) > 0 {
					pending = pending[:len(pending)-1]
				} else if inCue && lastText == i-1 {
					// An SRT index with no blank line before it.
					if c := &cues[len(cues)-1]; isDigits(c.lines[len(c.lines)-1]) {
						c.lines = c.lines[:len(c.lines)-1]
					}
				}
				flush()
				cues = append(cues, cue{start: start, end: end})
				inCue = true
				continue
			}
		}
		if inCue {
			c := &cues[len(cues)-1]
			c.lines = append(c.lines, l)
			lastText = i
			continue
		}
		pending = append(pending, l)
	}
	flush()
	return cues, lang
}

var (
	voiceRe = regexp.MustCompile(`<v(?:\.[^\s>]*)*(?:\s+([^>]*))?>`)
	tagRe   = regexp.MustCompile(`</?[A-Za-z][^>]*>|<\d+(?::\d{2}){1,2}(?:\.\d+)?>|\{\\[^}]*\}`)
	// bracketRe matches "[Name] text" and "[Name]: text".
	bracketRe = regexp.MustCompile(`^\[([^\]]+)\]:?\s+(.*)$`)
)

// soundTags are bracketed caption annotations, not speakers.
var soundTags = map[string]bool{
	"music": true, "laughter": true, "laughs": true, "applause": true, "inaudible": true,
	"crosstalk": true, "silence": true, "noise": true, "background noise": true, "foreign": true,
	"unintelligible": true, "pause": true, "coughs": true, "sighs": true,
}

func cleanCueText(s string) string {
	s = tagRe.ReplaceAllString(s, "")
	return strings.TrimSpace(html.UnescapeString(s))
}

// cuePrefix finds a speaker written in the cue text: "Name: text",
// "[Name] text", "- Name: text" or ">> Name: text". dash reports a dialogue
// dash, which starts a new turn even without a name.
func cuePrefix(s string) (name, text string, named, dash bool) {
	for _, p := range []string{"- ", "– ", "— ", ">> "} {
		if strings.HasPrefix(s, p) {
			s, dash = strings.TrimSpace(s[len(p):]), true
			break
		}
	}
	if m := bracketRe.FindStringSubmatch(s); m != nil && !soundTags[strings.ToLower(m[1])] {
		if n, ok := speakerName(m[1]); ok && !startsLower(n) {
			return n, m[2], true, dash
		}
	}
	if n, rest, ok := splitSpeaker(s); ok {
		return n, rest, true, dash
	}
	return "", s, false, dash
}

func isDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

func startsLower(s string) bool {
	for _, r := range s {
		return r >= 'a' && r <= 'z'
	}
	return false
}

// parseCues parses WebVTT and SRT. Speakers come from <v Name> voice tags
// (Teams), from a "Name: text" prefix (Zoom), "[Name] text" or "- Name: text".
// Text prefixes are trusted only when most cues carry one, so a caption that
// starts with "Note: ..." does not invent a speaker.
func parseCues(t *format.Transcript, text string) {
	cues, lang := readCues(text)
	if lang != "" {
		t.Language = lang
	}
	eligible, prefixed := 0, 0
	for _, c := range cues {
		if len(c.lines) == 0 || voiceRe.MatchString(c.lines[0]) {
			continue
		}
		eligible++
		if _, _, named, _ := cuePrefix(cleanCueText(c.lines[0])); named {
			prefixed++
		}
	}
	usePrefix := prefixed > 0 && prefixed*2 >= eligible

	for _, c := range cues {
		var segs []format.Utterance
		voice, hasVoice := "", false
		for li, line := range c.lines {
			newTurn := li == 0
			speaker := ""
			if m := voiceRe.FindStringSubmatchIndex(line); m != nil {
				if m[2] >= 0 {
					voice = strings.TrimSpace(line[m[2]:m[3]])
				} else {
					voice = ""
				}
				hasVoice, newTurn = true, true
				line = line[:m[0]] + line[m[1]:]
			}
			body := cleanCueText(line)
			if hasVoice {
				speaker = voice
			} else if name, rest, named, dash := cuePrefix(body); dash || (named && li == 0) {
				newTurn = true
				if named && usePrefix {
					speaker, body = name, rest
				} else if dash {
					body = rest
					if named {
						body = name + ": " + rest
					}
				}
			}
			if newTurn || len(segs) == 0 {
				segs = append(segs, format.Utterance{Speaker: speaker, StartMS: c.start, EndMS: c.end, Text: body})
				continue
			}
			last := &segs[len(segs)-1]
			last.Text = joinText(last.Text, body)
		}
		t.Utterances = append(t.Utterances, segs...)
	}
}
