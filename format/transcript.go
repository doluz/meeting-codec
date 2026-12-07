package format

import (
	"strconv"
	"strings"
)

// TranscriptLine is one spoken line of a transcript.md.
type TranscriptLine struct {
	MS    int64
	Short string
	Text  string
}

// LineClock reads the time of one transcript.md line. transcript.md has
// minute headers ("## 14:00") and spoken lines ("B :12 text"), whose seconds
// count from the last header. minute is the last header's time. It returns
// header=true for a header line and ok=false for any other line.
func LineClock(line string, minute int64) (ms int64, short, text string, header, ok bool) {
	line = strings.TrimRight(line, "\r\n")
	if strings.HasPrefix(line, "## ") {
		if m, err := ParseClock(strings.TrimSpace(line[3:])); err == nil {
			return m, "", "", true, true
		}
		return 0, "", "", false, false
	}
	short, rest, found := strings.Cut(line, " :")
	if !found || short == "" || len(short) > 3 || strings.ContainsAny(short, " #") || len(rest) < 2 {
		return 0, "", "", false, false
	}
	sec, err := strconv.Atoi(rest[:2])
	if err != nil || sec < 0 || sec > 59 {
		return 0, "", "", false, false
	}
	return minute + int64(sec)*1000, short, strings.TrimSpace(rest[2:]), false, true
}

// ParseTranscript reads the spoken lines of a transcript.md.
func ParseTranscript(data []byte) []TranscriptLine {
	var out []TranscriptLine
	var minute int64
	for _, l := range strings.Split(string(data), "\n") {
		ms, short, text, header, ok := LineClock(l, minute)
		switch {
		case !ok:
		case header:
			minute = ms
		default:
			out = append(out, TranscriptLine{MS: ms, Short: short, Text: text})
		}
	}
	return out
}
