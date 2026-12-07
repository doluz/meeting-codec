package export

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/doluz/meeting-codec/format"
)

// validateInput checks what every target relies on: meeting ids are set and
// unique.
func validateInput(target string, in *Input) error {
	if in == nil {
		return fmt.Errorf("export: %s: nil input", target)
	}
	seen := map[string]bool{}
	for i := range in.Meetings {
		id := in.Meetings[i].Meta.ID
		if strings.TrimSpace(id) == "" {
			return fmt.Errorf("export: %s: meeting %d has no id", target, i)
		}
		if seen[id] {
			return fmt.Errorf("export: %s: meeting %q appears twice", target, id)
		}
		seen[id] = true
	}
	return nil
}

// orderedMeetings returns the meetings sorted by date then id.
func orderedMeetings(in *Input) []*Meeting {
	out := make([]*Meeting, len(in.Meetings))
	for i := range in.Meetings {
		out[i] = &in.Meetings[i]
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].Meta, out[j].Meta
		if a.Date != b.Date {
			return a.Date < b.Date
		}
		return a.ID < b.ID
	})
	return out
}

// peopleIndex resolves a person reference (id, name, email or alias) to a
// display name.
type peopleIndex struct {
	byRef map[string]string
}

func newPeopleIndex(in *Input) *peopleIndex {
	p := &peopleIndex{byRef: map[string]string{}}
	for _, ps := range in.People {
		name := strings.TrimSpace(ps.Name)
		if name == "" {
			name = strings.TrimSpace(ps.ID)
		}
		if name == "" {
			continue
		}
		p.add(ps.ID, name)
		p.add(ps.Name, name)
		for _, e := range ps.Emails {
			p.add(e, name)
		}
		for _, a := range ps.Aliases {
			p.add(a, name)
			if i := strings.IndexByte(a, ':'); i >= 0 {
				p.add(a[i+1:], name)
			}
		}
	}
	for i := range in.Meetings {
		for _, sp := range in.Meetings[i].Meta.Participants {
			if n := strings.TrimSpace(sp.Name); n != "" && sp.Person != "" {
				p.add(sp.Person, n)
			}
		}
	}
	return p
}

func (p *peopleIndex) add(ref, name string) {
	k := strings.ToLower(strings.TrimSpace(ref))
	if k == "" {
		return
	}
	if _, ok := p.byRef[k]; !ok {
		p.byRef[k] = name
	}
}

// name returns the display name for ref, or ref itself when unknown.
func (p *peopleIndex) name(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	if n, ok := p.byRef[strings.ToLower(ref)]; ok {
		return n
	}
	return ref
}

// participantNames returns the display names of a meeting's participants in
// meta order, without repeats.
func participantNames(m *Meeting, ppl *peopleIndex) []string {
	var out []string
	seen := map[string]bool{}
	for _, sp := range m.Meta.Participants {
		n := ppl.name(sp.Person)
		if n == "" {
			n = strings.TrimSpace(sp.Name)
		}
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	return out
}

// speakerNames maps a meeting's short speaker ids (A, B, ...) to names.
func speakerNames(m *Meeting, ppl *peopleIndex) map[string]string {
	out := map[string]string{}
	for _, sp := range m.Meta.Participants {
		if sp.Short == "" {
			continue
		}
		n := ppl.name(sp.Person)
		if n == "" {
			n = strings.TrimSpace(sp.Name)
		}
		if n != "" {
			out[sp.Short] = n
		}
	}
	return out
}

// deltaItem is one digest row with its stable key.
type deltaItem struct {
	Key     string
	Meeting *Meeting
	Row     format.DeltaRow
	Span    string // meeting@rev:start-end
	Hash    string // codec hash of the cited text
}

// deltaItems lists every digest row of every meeting with a stable key:
// delta:<meeting>:<id>, made unique within a meeting when ids repeat.
func deltaItems(ms []*Meeting) []deltaItem {
	var out []deltaItem
	for _, m := range ms {
		used := map[string]bool{}
		for i, row := range m.Deltas {
			base := "delta:" + m.Meta.ID + ":" + row.ID
			if strings.TrimSpace(row.ID) == "" {
				base = fmt.Sprintf("delta:%s:#%d", m.Meta.ID, i+1)
			}
			key := base
			if used[key] {
				base += ":" + row.Kind
				key = base
			}
			for n := 2; used[key]; n++ {
				key = base + "#" + strconv.Itoa(n)
			}
			used[key] = true
			out = append(out, deltaItem{Key: key, Meeting: m, Row: row, Span: row.Span.String(), Hash: deltaHash(row)})
		}
	}
	return out
}

// deltaHash is the row's codec hash, or a hash of the row when it has none.
func deltaHash(r format.DeltaRow) string {
	if r.Hash != "" {
		return r.Hash
	}
	return format.HashText(strings.Join([]string{r.Kind, r.ID, r.Text, r.Owner, r.Due, r.Span.String()}, "\t"))
}

// outlineHash is the row's codec hash, or a hash of the row when it has none.
func outlineHash(r format.OutlineRow) string {
	if r.Hash != "" {
		return r.Hash
	}
	return format.HashText(strings.Join([]string{r.Span.String(), strings.Join(r.Speakers, ","), r.Topic, strings.Join(r.Keywords, ",")}, "\t"))
}

// edgeKey is the stable key of a graph edge.
func edgeKey(e format.Edge) string {
	return "edge:" + e.Src + "|" + e.Rel + "|" + e.Dst + "|" + e.Span.String()
}

// edgeHash hashes an edge row (edges.tsv carries no hash of its own).
func edgeHash(e format.Edge) string {
	return format.HashText(strings.Join([]string{e.Src, e.Rel, e.Dst, e.Meeting, e.Span.String()}, "\t"))
}

// deltaLine renders one digest row as a single line without its citation:
// "action A1: text (owner: Name; due: date)".
func deltaLine(d deltaItem, ppl *peopleIndex) string {
	var b strings.Builder
	b.WriteString(d.Row.Kind)
	if d.Row.ID != "" {
		b.WriteString(" " + d.Row.ID)
	}
	b.WriteString(": " + oneLine(d.Row.Text))
	var extra []string
	if o := ppl.name(d.Row.Owner); o != "" {
		extra = append(extra, "owner: "+o)
	}
	if d.Row.Due != "" {
		extra = append(extra, "due: "+d.Row.Due)
	}
	if len(extra) > 0 {
		b.WriteString(" (" + strings.Join(extra, "; ") + ")")
	}
	return b.String()
}

// cite renders "[span #hash]".
func cite(span, hash string) string {
	if span == "" {
		return "[#" + hash + "]"
	}
	return "[" + span + " #" + hash + "]"
}

// meetingSpan is the span of a whole meeting.
func meetingSpan(m *Meeting) format.Span {
	return format.Span{Meeting: m.Meta.ID, Rev: m.Meta.Rev, StartMS: 0, EndMS: m.Meta.DurationMS}
}

// meetingTime returns the meeting start as RFC 3339 (UTC): StartedAt when
// set, else Date at midnight UTC; "" when neither is usable.
func meetingTime(meta format.Meta) string {
	if !meta.StartedAt.IsZero() {
		return meta.StartedAt.UTC().Format(time.RFC3339)
	}
	if t, err := time.Parse("2006-01-02", strings.TrimSpace(meta.Date)); err == nil {
		return t.Format(time.RFC3339)
	}
	if t, err := time.Parse(time.RFC3339, strings.TrimSpace(meta.Date)); err == nil {
		return t.UTC().Format(time.RFC3339)
	}
	return ""
}

// window is one piece of a compact transcript with its span and hash.
type window struct {
	Key     string // transcript:<meeting>:<n>
	Meeting *Meeting
	N, Of   int
	Span    format.Span
	Text    string
	Hash    string
}

const defaultWindowChars = 2000

// clockRE finds a clock time at the start of a transcript line, such as
// "[1:05] A: ...", "1:05 Alice: ..." or "**[01:02:03]** ...".
var clockRE = regexp.MustCompile(`^[\s>*_\-]*[\[(]?(\d{1,3}(?::\d{2}){1,2}(?:\.\d{1,3})?)[\])]?(?:[\s*_:,]|$)`)

// transcriptWindows cuts a compact transcript into windows of about
// maxChars bytes at line boundaries. When lines start with clock times, a
// window starts at a timed line and its span runs from that time to the
// start of the next window (the last one to the meeting end). Without clock
// times every window cites the whole meeting.
func transcriptWindows(m *Meeting, maxChars int) []window {
	if maxChars <= 0 {
		maxChars = defaultWindowChars
	}
	text := strings.ReplaceAll(m.Transcript, "\r\n", "\n")
	if strings.TrimSpace(text) == "" {
		return nil
	}
	type line struct {
		text  string
		ms    int64
		timed bool
	}
	var lines []line
	anyTimed := false
	var minute int64
	for _, l := range strings.SplitAfter(text, "\n") {
		if l == "" {
			continue
		}
		ln := line{text: l}
		// The codec's own transcript.md: "## 14:00" headers, "B :12 text" lines.
		if ms, _, _, header, ok := format.LineClock(l, minute); ok {
			if header {
				minute = ms
			}
			ln.ms, ln.timed, anyTimed = ms, true, true
		} else if mm := clockRE.FindStringSubmatch(l); mm != nil {
			if ms, err := format.ParseClock(mm[1]); err == nil {
				ln.ms, ln.timed, anyTimed = ms, true, true
			}
		}
		lines = append(lines, ln)
	}
	type chunk struct {
		text  strings.Builder
		start int64
		timed bool
	}
	var chunks []*chunk
	cur := &chunk{}
	for _, l := range lines {
		cut := cur.text.Len() > 0 && cur.text.Len()+len(l.text) > maxChars && (l.timed || !anyTimed)
		if cut {
			chunks = append(chunks, cur)
			cur = &chunk{}
		}
		if l.timed && !cur.timed {
			cur.start, cur.timed = l.ms, true
		}
		cur.text.WriteString(l.text)
	}
	chunks = append(chunks, cur)

	whole := meetingSpan(m)
	var out []window
	for i, c := range chunks {
		body := strings.TrimSpace(c.text.String())
		if body == "" {
			continue
		}
		sp := whole
		if anyTimed {
			sp.StartMS = c.start
			sp.EndMS = m.Meta.DurationMS
			for _, next := range chunks[i+1:] {
				if next.timed {
					sp.EndMS = next.start
					break
				}
			}
			if sp.EndMS < sp.StartMS {
				sp.EndMS = sp.StartMS
			}
		}
		out = append(out, window{Meeting: m, Span: sp, Text: body, Hash: format.HashText(body)})
	}
	for i := range out {
		out[i].N, out[i].Of = i+1, len(out)
		out[i].Key = fmt.Sprintf("transcript:%s:%d", m.Meta.ID, i+1)
	}
	return out
}

// windowChars reads Options.Target["window_chars"].
func windowChars(opt Options) (int, error) {
	v := strings.TrimSpace(opt.Target["window_chars"])
	if v == "" {
		return defaultWindowChars, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 100 {
		return 0, fmt.Errorf("export: window_chars %q: want a number of at least 100", v)
	}
	return n, nil
}

// oneLine folds line breaks into spaces.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// cutBytes shortens s to at most n bytes without splitting a rune.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	if n <= 0 {
		return ""
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// fitWithSuffix returns body + suffix in at most max bytes, shortening body
// (marked with "...") so the suffix always survives.
func fitWithSuffix(body, suffix string, max int) string {
	if len(body)+len(suffix) <= max {
		return body + suffix
	}
	room := max - len(suffix) - len("...")
	return cutBytes(body, room) + "..." + suffix
}

// target reads one Options.Target value with a default.
func targetOpt(opt Options, key, def string) string {
	if v := strings.TrimSpace(opt.Target[key]); v != "" {
		return v
	}
	return def
}
