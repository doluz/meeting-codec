package format

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
)

// Span is a stable citation: meeting@revision:start-end. Citations use spans,
// never line numbers, because spans survive a transcript revision.
type Span struct {
	Meeting string
	Rev     int
	StartMS int64
	EndMS   int64
}

// IsZero reports whether s is the empty span.
func (s Span) IsZero() bool { return s.Meeting == "" && s.Rev == 0 && s.StartMS == 0 && s.EndMS == 0 }

// String renders meeting@rev:start-end with clock times (m:ss or h:mm:ss,
// with .mmm only when the time is not a whole second).
func (s Span) String() string {
	if s.IsZero() {
		return ""
	}
	return fmt.Sprintf("%s@%d:%s-%s", s.Meeting, s.Rev, FormatClock(s.StartMS), FormatClock(s.EndMS))
}

// Range renders only start-end.
func (s Span) Range() string { return FormatClock(s.StartMS) + "-" + FormatClock(s.EndMS) }

// Contains reports whether ms falls inside the span (start inclusive, end inclusive).
func (s Span) Contains(ms int64) bool { return ms >= s.StartMS && ms <= s.EndMS }

// Overlaps reports whether two spans of the same meeting overlap.
func (s Span) Overlaps(o Span) bool {
	return s.Meeting == o.Meeting && s.StartMS <= o.EndMS && o.StartMS <= s.EndMS
}

// ParseSpan parses meeting@rev:start-end. The meeting id may not contain '@'.
func ParseSpan(v string) (Span, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return Span{}, nil
	}
	at := strings.LastIndexByte(v, '@')
	if at <= 0 {
		return Span{}, fmt.Errorf("span %q: want meeting@rev:start-end", v)
	}
	meeting, rest := v[:at], v[at+1:]
	colon := strings.IndexByte(rest, ':')
	if colon <= 0 {
		return Span{}, fmt.Errorf("span %q: want meeting@rev:start-end", v)
	}
	rev, err := strconv.Atoi(strings.TrimPrefix(rest[:colon], "r"))
	if err != nil || rev < 0 {
		return Span{}, fmt.Errorf("span %q: bad revision", v)
	}
	start, end, err := ParseRange(rest[colon+1:])
	if err != nil {
		return Span{}, fmt.Errorf("span %q: %w", v, err)
	}
	return Span{Meeting: meeting, Rev: rev, StartMS: start, EndMS: end}, nil
}

// ParseRange parses "start-end" clock times. A single time t means t-t.
func ParseRange(v string) (int64, int64, error) {
	v = strings.TrimSpace(v)
	parts := strings.SplitN(v, "-", 2)
	start, err := ParseClock(parts[0])
	if err != nil {
		return 0, 0, err
	}
	end := start
	if len(parts) == 2 {
		if end, err = ParseClock(parts[1]); err != nil {
			return 0, 0, err
		}
	}
	if end < start {
		return 0, 0, fmt.Errorf("range %q ends before it starts", v)
	}
	return start, end, nil
}

// FormatClock renders milliseconds as m:ss, or h:mm:ss from one hour, with a
// .mmm suffix only when there is a sub-second part.
func FormatClock(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	sec := ms / 1000
	frac := ms % 1000
	h, m, s := sec/3600, (sec/60)%60, sec%60
	var out string
	if h > 0 {
		out = fmt.Sprintf("%d:%02d:%02d", h, m, s)
	} else {
		out = fmt.Sprintf("%d:%02d", m, s)
	}
	if frac != 0 {
		out += fmt.Sprintf(".%03d", frac)
	}
	return out
}

// ParseClock parses s, m:ss, h:mm:ss, each with an optional .fraction, into ms.
func ParseClock(v string) (int64, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, fmt.Errorf("empty time")
	}
	var frac int64
	if dot := strings.IndexByte(v, '.'); dot >= 0 {
		f := v[dot+1:]
		v = v[:dot]
		if len(f) > 3 {
			f = f[:3]
		}
		for len(f) < 3 {
			f += "0"
		}
		n, err := strconv.ParseInt(f, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("time %q: bad fraction", v)
		}
		frac = n
	}
	parts := strings.Split(v, ":")
	if len(parts) > 3 {
		return 0, fmt.Errorf("time %q: too many fields", v)
	}
	var total int64
	for _, p := range parts {
		n, err := strconv.ParseInt(p, 10, 64)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("time %q: not a clock time", v)
		}
		total = total*60 + n
	}
	return total*1000 + frac, nil
}

// HashText returns the short hash used for spans: the first 16 hex digits of
// SHA-256 over the verbatim text.
func HashText(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

// HashUtterances hashes the verbatim text of utterances in order. Each
// utterance contributes "speaker\ttext\n" so a change of speaker changes the hash.
func HashUtterances(us []Utterance) string {
	var b strings.Builder
	for _, u := range us {
		b.WriteString(u.Speaker)
		b.WriteByte('\t')
		b.WriteString(u.Text)
		b.WriteByte('\n')
	}
	return HashText(b.String())
}
