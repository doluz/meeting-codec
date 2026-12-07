package ingest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/doluz/meeting-codec/format"
)

var errNoTranscript = errors.New("JSON has no recognizable transcript " +
	"(want a codec transcript with \"utterances\", MeetStream participant words or segments, " +
	"Fireflies \"sentences\", or an array of objects with a speaker and a text key)")

// Key names, in order of preference.
var (
	textKeys    = []string{"text", "transcript", "content", "words", "raw_text"}
	speakerKeys = []string{"speaker", "speaker_name", "speakerName", "name", "participant", "user"}
	startKeys   = []string{"start", "start_time", "startTime", "start_ms", "startMs", "offset", "timestamp"}
	endKeys     = []string{"end", "end_time", "endTime", "end_ms", "endMs"}
	arrayKeys   = []string{"utterances", "segments", "transcript", "entries", "results", "sentences"}
	nameKeys    = []string{"name", "displayName", "display_name", "full_name", "fullName", "speaker_name", "username"}
	emailKeys   = []string{"email", "mail", "email_address"}
)

// parseJSON detects the JSON shape in this order: the codec's own transcript,
// MeetStream participant words, segment lists, Fireflies, generic arrays.
func parseJSON(t *format.Transcript, raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	switch x := v.(type) {
	case []any:
		if parseArray(t, x) {
			return nil
		}
	case map[string]any:
		if isCodec(x) {
			var ct format.Transcript
			if err := json.Unmarshal(raw, &ct); err != nil {
				return fmt.Errorf("codec transcript: %w", err)
			}
			payload := t.Payload
			*t = ct
			t.Payload = payload
			return nil
		}
		if holder := findArray(t, x, 0); holder != nil {
			readMeta(t, holder)
			readMeta(t, x)
			return nil
		}
	}
	return errNoTranscript
}

// isCodec reports a format.Transcript object.
func isCodec(obj map[string]any) bool {
	us, ok := obj["utterances"].([]any)
	if !ok {
		return false
	}
	if _, ok := obj["source_id"]; ok || len(us) == 0 {
		return true
	}
	first, ok := us[0].(map[string]any)
	if !ok {
		return false
	}
	_, a := first["start_ms"]
	_, b := first["end_ms"]
	return a || b
}

// findArray searches obj (and nested objects such as {"data":{"transcript":
// {...}}}) for a transcript array, parses it into t, and returns the object
// that holds it. Preferred keys are searched first so the result does not
// depend on map order.
func findArray(t *format.Transcript, obj map[string]any, depth int) map[string]any {
	if depth > 4 {
		return nil
	}
	for _, k := range arrayKeys {
		if arr, ok := obj[k].([]any); ok && parseArray(t, arr) {
			return obj
		}
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	rank := func(k string) int {
		switch k {
		case "data":
			return 0
		case "transcript":
			return 1
		case "results":
			return 2
		}
		return 3
	}
	sort.Slice(keys, func(i, j int) bool {
		if ri, rj := rank(keys[i]), rank(keys[j]); ri != rj {
			return ri < rj
		}
		return keys[i] < keys[j]
	})
	for _, k := range keys {
		if child, ok := obj[k].(map[string]any); ok {
			if h := findArray(t, child, depth+1); h != nil {
				return h
			}
		}
	}
	return nil
}

// parseArray parses a transcript array: MeetStream participant words, or
// rows with a speaker and a text key. It reports false for other arrays.
func parseArray(t *format.Transcript, arr []any) bool {
	if isParticipantWords(arr) {
		parseParticipantWords(t, arr)
		return true
	}
	if rowsLike(arr) {
		parseRows(t, arr)
		return true
	}
	return false
}

// isParticipantWords reports the MeetStream participant-keyed shape:
// [{"participant":{...},"words":[{"text":...,"start_timestamp":{...}}]}].
func isParticipantWords(arr []any) bool {
	if len(arr) == 0 {
		return false
	}
	for _, el := range arr {
		m, ok := el.(map[string]any)
		if !ok {
			return false
		}
		if _, ok := m["words"].([]any); !ok {
			return false
		}
		if _, ok := m["participant"]; !ok {
			return false
		}
	}
	return true
}

func parseParticipantWords(t *format.Transcript, arr []any) {
	var us []format.Utterance
	var started time.Time
	for _, el := range arr {
		m := el.(map[string]any)
		name, email := person(m["participant"])
		if lang := str(m["language_code"]); lang != "" && t.Language == "" {
			t.Language = lang
		}
		for _, w := range m["words"].([]any) {
			wm, ok := w.(map[string]any)
			if !ok {
				continue
			}
			u := format.Utterance{Speaker: name, Email: email, Text: str(wm["text"]), EndMS: noEnd}
			start, abs, ok := stamp(wm["start_timestamp"])
			if ok {
				u.StartMS = start
				if !abs.IsZero() {
					if at := abs.Add(-time.Duration(start) * time.Millisecond); started.IsZero() || at.Before(started) {
						started = at
					}
				}
			}
			if end, _, ok := stamp(wm["end_timestamp"]); ok {
				u.EndMS = end
			}
			us = append(us, u)
		}
	}
	sort.SliceStable(us, func(i, j int) bool { return us[i].StartMS < us[j].StartMS })
	fillEnds(us)
	t.Utterances = us
	if t.StartedAt.IsZero() && !started.IsZero() {
		t.StartedAt = started.UTC()
	}
}

// stamp reads {"relative": seconds, "absolute": time} or a bare number of seconds.
func stamp(v any) (ms int64, abs time.Time, ok bool) {
	switch x := v.(type) {
	case map[string]any:
		if f, good := number(x["relative"]); good {
			ms, ok = int64(math.Round(f*1000)), true
		}
		switch a := x["absolute"].(type) {
		case string:
			if tm, err := time.Parse(time.RFC3339Nano, a); err == nil {
				abs = tm
			}
		case json.Number:
			if f, err := a.Float64(); err == nil {
				abs = epoch(f)
			}
		}
	default:
		if f, good := number(v); good {
			ms, ok = int64(math.Round(f*1000)), true
		}
	}
	return ms, abs, ok
}

// rowsLike reports an array of objects that mostly have a text key, with a
// speaker or a time key on at least one of them.
func rowsLike(arr []any) bool {
	texts, extra := 0, false
	for _, el := range arr {
		m, ok := el.(map[string]any)
		if !ok {
			continue
		}
		if _, ok := firstString(m, textKeys); ok {
			texts++
		}
		if _, ok := firstKey(m, speakerKeys); ok {
			extra = true
		} else if _, ok := firstKey(m, startKeys); ok {
			extra = true
		}
	}
	return texts > 0 && texts*2 >= len(arr) && extra
}

var clockStrRe = regexp.MustCompile(`^\d+(?::\d{2}){1,2}(?:[.,]\d+)?$`)

// parseRows reads generic, segment and Fireflies rows. Times: keys ending in
// _ms or Ms are milliseconds, "00:01:02" strings are clock times, other
// numbers are seconds, and epoch values count from the earliest one.
func parseRows(t *format.Transcript, arr []any) {
	type row struct {
		u                    format.Utterance
		hasStart, hasEnd     bool
		startEpoch, endEpoch bool
		absolute             time.Time
	}
	var rows []row
	minEpoch := int64(math.MaxInt64)
	anyStart := false
	for _, el := range arr {
		m, ok := el.(map[string]any)
		if !ok {
			continue
		}
		var r row
		r.u.Text, _ = firstString(m, textKeys)
		if k, ok := firstKey(m, speakerKeys); ok {
			r.u.Speaker, r.u.Email = person(m[k])
		}
		if e, ok := firstString(m, emailKeys); ok && r.u.Email == "" {
			r.u.Email = e
		}
		if k, ok := firstKey(m, startKeys); ok {
			r.u.StartMS, r.startEpoch, r.hasStart = toMS(k, m[k])
		}
		if k, ok := firstKey(m, endKeys); ok {
			r.u.EndMS, r.endEpoch, r.hasEnd = toMS(k, m[k])
		}
		if r.hasStart && r.startEpoch && r.u.StartMS < minEpoch {
			minEpoch = r.u.StartMS
		}
		if r.hasEnd && r.endEpoch && r.u.EndMS < minEpoch {
			minEpoch = r.u.EndMS
		}
		if s := str(m["absolute_start_time"]); s != "" {
			if tm, err := time.Parse(time.RFC3339Nano, s); err == nil {
				r.absolute = tm
			}
		}
		anyStart = anyStart || r.hasStart
		rows = append(rows, r)
	}
	us := make([]format.Utterance, len(rows))
	var started time.Time
	for i, r := range rows {
		u := r.u
		if r.startEpoch {
			u.StartMS -= minEpoch
		}
		if r.endEpoch {
			u.EndMS -= minEpoch
		}
		if !r.hasStart && i > 0 {
			u.StartMS = us[i-1].StartMS
		}
		if !r.hasEnd {
			u.EndMS = noEnd
		}
		if !r.absolute.IsZero() {
			if at := r.absolute.Add(-time.Duration(u.StartMS) * time.Millisecond); started.IsZero() || at.Before(started) {
				started = at
			}
		}
		us[i] = u
	}
	if !anyStart {
		synthTimes(us, 0)
	} else {
		sort.SliceStable(us, func(i, j int) bool { return us[i].StartMS < us[j].StartMS })
		fillEnds(us)
	}
	t.Utterances = us
	if t.StartedAt.IsZero() {
		switch {
		case minEpoch != math.MaxInt64:
			t.StartedAt = time.UnixMilli(minEpoch).UTC()
		case !started.IsZero():
			t.StartedAt = started.UTC()
		}
	}
}

// toMS converts a time value to milliseconds; epoch reports an absolute
// epoch time in milliseconds.
func toMS(key string, v any) (ms int64, isEpoch, ok bool) {
	var f float64
	switch x := v.(type) {
	case json.Number:
		var err error
		if f, err = x.Float64(); err != nil {
			return 0, false, false
		}
	case string:
		s := strings.TrimSpace(x)
		if clockStrRe.MatchString(s) {
			ms, good := parseClock(s)
			return ms, false, good
		}
		if tm, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return tm.UnixMilli(), true, true
		}
		var err error
		if f, err = strconv.ParseFloat(s, 64); err != nil {
			return 0, false, false
		}
	default:
		return 0, false, false
	}
	msKey := strings.HasSuffix(key, "_ms") || strings.HasSuffix(key, "Ms")
	switch {
	case f > 1e11:
		return int64(math.Round(f)), true, true
	case msKey:
		return int64(math.Round(f)), false, true
	case f > 1e8: // epoch seconds; no meeting lasts three years
		return int64(math.Round(f * 1000)), true, true
	}
	return int64(math.Round(f * 1000)), false, true
}

// epoch converts an epoch number in seconds or milliseconds to a time.
func epoch(f float64) time.Time {
	if f > 1e11 {
		return time.UnixMilli(int64(f)).UTC()
	}
	return time.Unix(int64(f), 0).UTC()
}

// readMeta copies title, language, URL, start time and listed participants
// from a transcript object; fields already set are kept.
func readMeta(t *format.Transcript, m map[string]any) {
	if t.Title == "" {
		t.Title, _ = firstString(m, []string{"title", "meeting_title", "topic"})
	}
	if t.Language == "" {
		t.Language, _ = firstString(m, []string{"language", "language_code", "lang"})
	}
	if t.URL == "" {
		t.URL, _ = firstString(m, []string{"url", "meeting_url", "meeting_link", "transcript_url"})
	}
	if t.StartedAt.IsZero() {
		for _, k := range []string{"started_at", "start_time", "date", "dateString", "created_at", "meeting_date"} {
			if at, ok := metaTime(m[k]); ok {
				t.StartedAt = at
				break
			}
		}
	}
	for _, k := range []string{"meeting_attendees", "attendees", "participants"} {
		list, ok := m[k].([]any)
		if !ok {
			continue
		}
		for _, p := range list {
			if s, ok := p.(string); ok {
				for _, part := range strings.Split(s, ",") {
					if part = strings.TrimSpace(part); part != "" {
						email := ""
						if emailRe.MatchString(part) {
							email = part
						}
						t.Participants = append(t.Participants, format.Participant{Name: part, Email: email})
					}
				}
				continue
			}
			if name, email := person(p); name != "" || email != "" {
				t.Participants = append(t.Participants, format.Participant{Name: name, Email: email})
			}
		}
	}
}

func metaTime(v any) (time.Time, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		if err != nil || f < 1e8 {
			return time.Time{}, false
		}
		return epoch(f), true
	case string:
		if tm, err := time.Parse(time.RFC3339Nano, x); err == nil {
			return tm.UTC(), true
		}
		return parseDateLine(x)
	}
	return time.Time{}, false
}

// person reads a speaker value: a name string, a number ("Speaker 2") or an
// object with a name and an email.
func person(v any) (name, email string) {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x), ""
	case json.Number:
		return "Speaker " + x.String(), ""
	case map[string]any:
		name, _ = firstString(x, nameKeys)
		if name == "" {
			if f, ok := firstString(x, []string{"first_name", "firstName"}); ok {
				l, _ := firstString(x, []string{"last_name", "lastName"})
				name = strings.TrimSpace(f + " " + l)
			}
		}
		email, _ = firstString(x, emailKeys)
		return strings.TrimSpace(name), strings.TrimSpace(email)
	}
	return "", ""
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func number(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	}
	return 0, false
}

// firstKey returns the first key of keys present in m with a non-null value.
func firstKey(m map[string]any, keys []string) (string, bool) {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			return k, true
		}
	}
	return "", false
}

// firstString returns the first string value of keys in m.
func firstString(m map[string]any, keys []string) (string, bool) {
	for _, k := range keys {
		if s, ok := m[k].(string); ok {
			return s, true
		}
	}
	return "", false
}
