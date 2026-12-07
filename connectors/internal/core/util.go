package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/doluz/meeting-codec/format"
)

// Number is a JSON number that may also arrive as a numeric string or null.
type Number struct {
	V     float64
	Valid bool
}

// UnmarshalJSON accepts 1.5, "1.5" and null.
func (n *Number) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		*n = Number{}
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			*n = Number{}
			return nil
		}
		v, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return fmt.Errorf("number %q: %w", s, err)
		}
		*n = Number{V: v, Valid: true}
		return nil
	}
	v, err := strconv.ParseFloat(string(b), 64)
	if err != nil {
		return fmt.Errorf("number %s: %w", b, err)
	}
	*n = Number{V: v, Valid: true}
	return nil
}

// SecondsToMS converts seconds to whole milliseconds.
func SecondsToMS(s float64) int64 { return int64(math.Round(s * 1000)) }

var timeLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999",
	time.RFC1123Z,
	time.RFC1123,
	"2006-01-02",
}

// ParseTime parses RFC 3339 and close variants (no zone means UTC), plus
// Unix epoch seconds or milliseconds given as digits. Zero on failure.
func ParseTime(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	if n, err := strconv.ParseFloat(s, 64); err == nil {
		return EpochTime(n)
	}
	for _, l := range timeLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

// EpochTime reads n as Unix seconds, or milliseconds when it is too large
// to be seconds. Zero for n <= 0.
func EpochTime(n float64) time.Time {
	if n <= 0 {
		return time.Time{}
	}
	if n > 1e11 { // after year 5138 in seconds, so this is milliseconds
		return time.UnixMilli(int64(n)).UTC()
	}
	sec, frac := math.Modf(n)
	return time.Unix(int64(sec), int64(frac*1e9)).UTC()
}

// HashRev returns a revision token for a source that has no revision field:
// a short hash of the JSON encoding of v (struct fields keep their order,
// map keys are sorted, so the token is stable).
func HashRev(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return "h" + format.HashText(string(b))
}

// After reports whether t passes the since filter (zero since keeps all).
func After(t, since time.Time) bool { return since.IsZero() || !t.Before(since) }

// SortNewestFirst orders refs by StartedAt, newest first, keeping the
// source order for ties.
func SortNewestFirst(refs []Ref) {
	sort.SliceStable(refs, func(i, j int) bool { return refs[i].StartedAt.After(refs[j].StartedAt) })
}

// SortUtterances orders utterances by start time, keeping source order for ties.
func SortUtterances(us []format.Utterance) {
	sort.SliceStable(us, func(i, j int) bool { return us[i].StartMS < us[j].StartMS })
}

// FirstNonEmpty returns the first argument that is not blank.
func FirstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// Participants deduplicates people by email (else by name), in order.
func Participants(ps []format.Participant) []format.Participant {
	seen := map[string]bool{}
	var out []format.Participant
	for _, p := range ps {
		p.Name, p.Email = strings.TrimSpace(p.Name), strings.TrimSpace(p.Email)
		if p.Name == "" && p.Email == "" {
			continue
		}
		key := "e:" + strings.ToLower(p.Email)
		if p.Email == "" {
			key = "n:" + p.Name
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, p)
	}
	return out
}
