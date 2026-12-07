package codec

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/doluz/meeting-codec/format"
	"github.com/doluz/meeting-codec/store"
)

// DigestRow is one delta row as the agent writes it. Span may be a full span
// (meeting@rev:start-end) or a time range in this meeting ("14:12-14:40").
type DigestRow struct {
	Kind  string `json:"kind"`
	ID    string `json:"id,omitempty"`
	Text  string `json:"text"`
	Owner string `json:"owner,omitempty"`
	Due   string `json:"due,omitempty"`
	Span  string `json:"span"`
}

// OutlineInput is one outline row as the agent writes it.
type OutlineInput struct {
	Span     string `json:"span"`
	Topic    string `json:"topic"`
	Keywords string `json:"keywords,omitempty"` // comma-separated
}

// DigestInput is what the agent applies to one meeting.
type DigestInput struct {
	Meeting string         `json:"meeting"`
	Delta   []DigestRow    `json:"delta"`
	Outline []OutlineInput `json:"outline,omitempty"`
	By      string         `json:"by,omitempty"`
}

// ParseDigest reads a digest written as JSON ({"delta":[...],"outline":[...]})
// or as TSV. TSV delta columns: kind id text owner due span. TSV outline
// columns: span topic keywords. A header row is optional.
func ParseDigest(delta, outline []byte) (*DigestInput, error) {
	in := &DigestInput{}
	if t := bytes.TrimSpace(delta); len(t) > 0 && t[0] == '{' {
		if err := json.Unmarshal(t, in); err != nil {
			return nil, fmt.Errorf("digest JSON: %w", err)
		}
		return in, nil
	}
	for i, cells := range tsvRows(delta) {
		if i == 0 && strings.EqualFold(cells[0], "kind") {
			continue
		}
		for len(cells) < 6 {
			cells = append(cells, "")
		}
		in.Delta = append(in.Delta, DigestRow{Kind: strings.ToLower(cells[0]), ID: cells[1], Text: cells[2], Owner: cells[3], Due: cells[4], Span: cells[5]})
	}
	for i, cells := range tsvRows(outline) {
		if i == 0 && strings.EqualFold(cells[0], "span") {
			continue
		}
		for len(cells) < 3 {
			cells = append(cells, "")
		}
		in.Outline = append(in.Outline, OutlineInput{Span: cells[0], Topic: cells[1], Keywords: cells[2]})
	}
	return in, nil
}

func tsvRows(data []byte) [][]string {
	var out [][]string
	for _, l := range strings.Split(string(data), "\n") {
		l = strings.TrimRight(l, "\r")
		if strings.TrimSpace(l) == "" || strings.HasPrefix(l, "#") {
			continue
		}
		cells := strings.Split(l, "\t")
		for i := range cells {
			cells[i] = strings.TrimSpace(format.UnescapeField(cells[i]))
		}
		out = append(out, cells)
	}
	return out
}

// ApplyReport is the outcome of applying a digest.
type ApplyReport struct {
	Meeting  string              `json:"meeting"`
	Rev      int                 `json:"rev"`
	Delta    []format.DeltaRow   `json:"-"`
	Rows     []map[string]string `json:"delta"`
	Outline  int                 `json:"outline_rows"`
	Warnings []string            `json:"warnings,omitempty"`
}

var idRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._-]{0,40}$`)
var dateRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

var idPrefix = map[string]string{format.KindAction: "A", format.KindDecision: "D", format.KindQuestion: "Q", format.KindNote: "N"}

// closes maps a closing kind to the kind and status it closes.
var closes = map[string]struct{ kind, status string }{
	format.KindDone:    {format.KindAction, "open"},
	format.KindDrop:    {format.KindAction, "open"},
	format.KindReverse: {format.KindDecision, "standing"},
	format.KindAnswer:  {format.KindQuestion, "open"},
}

// Apply validates a digest against the meeting and the state, resolves every
// span to whole utterances with a hash, assigns missing ids, and records it in
// the log. A later digest for the same meeting replaces the earlier one.
func (c *Codec) Apply(ctx context.Context, in *DigestInput) (*ApplyReport, error) {
	if in.Meeting == "" {
		return nil, fmt.Errorf("digest: no meeting id")
	}
	s, err := c.begin(ctx, true)
	if err != nil {
		return nil, err
	}
	rep, data, err := c.validate(s, in)
	if err != nil {
		s.abort()
		return nil, err
	}
	raw, _ := json.Marshal(data)
	if err := s.touch(in.Meeting); err != nil {
		s.abort()
		return nil, err
	}
	if err := s.appendEvents(store.Event{
		EID:  "digest:" + in.Meeting + "@" + strconv.Itoa(data.Rev) + ":" + format.HashText(string(raw)),
		Type: store.EvDigest, Meeting: in.Meeting, Data: raw,
	}); err != nil {
		s.abort()
		return nil, err
	}
	if err := s.finish(); err != nil {
		return nil, err
	}
	return rep, nil
}

func (c *Codec) validate(s *session, in *DigestInput) (*ApplyReport, *digestData, error) {
	a, err := c.Store.ReadArchive(in.Meeting)
	if err != nil {
		return nil, nil, fmt.Errorf("meeting %q not found (see INDEX.tsv or `mcodec encode --pending`)", in.Meeting)
	}
	rev := store.CurrentRev(a)
	cur, err := store.CopyFor(a, rev)
	if err != nil {
		return nil, nil, err
	}
	utts := cur.Transcript.Utterances

	// State before this meeting: every other meeting's digest, in order.
	digests := latestDigests(s.events)
	people, rows, _ := c.tables()
	st := &State{}
	maxN := map[string]int{}
	thisDate := in.Meeting[:min(10, len(in.Meeting))]
	for _, r := range rows {
		if r.ID == in.Meeting {
			continue
		}
		dg := digests[r.ID]
		if dg == nil {
			continue
		}
		for _, d := range dg.Deltas {
			if p, n := splitID(d.ID); n > maxN[p] {
				maxN[p] = n
			}
		}
		if r.Date <= thisDate {
			meta, _ := c.metaOf(r.ID)
			st.apply(r.ID, r.Date, dg.Deltas, ownerFunc(meta, people))
		}
	}

	resolve := func(v string) (format.Span, error) {
		v = strings.TrimSpace(v)
		if v == "" {
			return format.Span{}, fmt.Errorf("no span: every row must cite where it was said (e.g. 14:12-14:40)")
		}
		useRev, us := rev, utts
		var start, end int64
		labels := false // a range of transcript.md line labels, as "14:12-14:40"
		if strings.Contains(v, "@") {
			sp, err := format.ParseSpan(v)
			if err != nil {
				return format.Span{}, err
			}
			if sp.Meeting != in.Meeting {
				return format.Span{}, fmt.Errorf("span %s is not in meeting %s", v, in.Meeting)
			}
			if sp.Rev != rev {
				cp, err := store.CopyFor(a, sp.Rev)
				if err != nil {
					return format.Span{}, err
				}
				useRev, us = sp.Rev, cp.Transcript.Utterances
			}
			start, end = sp.StartMS, sp.EndMS
		} else {
			start, end, err = format.ParseRange(v)
			if err != nil {
				return format.Span{}, err
			}
			labels = !strings.Contains(v, ".")
		}
		s0, e0, ok := SnapSpan(us, start, end, labels)
		if !ok {
			return format.Span{}, fmt.Errorf("span %s: no speech there (the meeting runs 0:00-%s)", v, format.FormatClock(cur.Transcript.DurationMS()))
		}
		return format.Span{Meeting: in.Meeting, Rev: useRev, StartMS: s0, EndMS: e0}, nil
	}
	hashOf := func(sp format.Span) string {
		us := utts
		if sp.Rev != rev {
			if cp, err := store.CopyFor(a, sp.Rev); err == nil {
				us = cp.Transcript.Utterances
			}
		}
		return SpanHash(SelectSpan(us, sp.StartMS, sp.EndMS))
	}

	data := &digestData{Rev: rev, By: firstNonEmpty(in.By, "agent")}
	rep := &ApplyReport{Meeting: in.Meeting, Rev: rev}
	var errs []string
	opened := map[string]string{} // ids opened in this digest -> kind
	for i, r := range in.Delta {
		n := i + 1
		r.Kind = strings.ToLower(strings.TrimSpace(r.Kind))
		if !format.ValidKind(r.Kind) {
			errs = append(errs, fmt.Sprintf("row %d: kind %q: use one of %s", n, r.Kind, strings.Join(format.DeltaKinds, ", ")))
			continue
		}
		r.Text, r.Owner, r.ID = oneLine(r.Text), oneLine(r.Owner), strings.TrimSpace(r.ID)
		if r.Due != "" && !dateRe.MatchString(r.Due) {
			errs = append(errs, fmt.Sprintf("row %d: due %q: use YYYY-MM-DD", n, r.Due))
			continue
		}
		if cl, ok := closes[r.Kind]; ok {
			if r.ID == "" {
				errs = append(errs, fmt.Sprintf("row %d: %s needs the id of the %s it closes", n, r.Kind, cl.kind))
				continue
			}
			j := st.find(r.ID)
			okOpen := j >= 0 && st.Items[j].Kind == cl.kind && st.Items[j].Status == cl.status
			if !okOpen && opened[r.ID] != cl.kind {
				errs = append(errs, fmt.Sprintf("row %d: %s %s: no open %s with that id; open ones: %s", n, r.Kind, r.ID, cl.kind, openIDs(st, cl.kind)))
				continue
			}
		} else {
			if r.Text == "" {
				errs = append(errs, fmt.Sprintf("row %d: %s needs text", n, r.Kind))
				continue
			}
			if r.ID == "" {
				p := idPrefix[r.Kind]
				maxN[p]++
				r.ID = p + strconv.Itoa(maxN[p])
			} else if p, num := splitID(r.ID); num > maxN[p] {
				maxN[p] = num
			}
			opened[r.ID] = r.Kind
		}
		if !idRe.MatchString(r.ID) {
			errs = append(errs, fmt.Sprintf("row %d: id %q: letters, digits, . _ - only", n, r.ID))
			continue
		}
		sp, err := resolve(r.Span)
		if err != nil {
			errs = append(errs, fmt.Sprintf("row %d: %v", n, err))
			continue
		}
		row := format.DeltaRow{Kind: r.Kind, ID: r.ID, Text: r.Text, Owner: r.Owner, Due: r.Due, Span: sp, Hash: hashOf(sp)}
		rep.Delta = append(rep.Delta, row)
		rep.Rows = append(rep.Rows, map[string]string{"kind": row.Kind, "id": row.ID, "span": row.Span.String(), "hash": row.Hash})
		if row.Kind == format.KindReverse && !hasKind(in.Delta, format.KindDecision) {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("row %d reverses %s but the digest adds no decision row: add one with the new rule, or it will not show as standing", n, row.ID))
		}
		data.Delta = append(data.Delta, []string{row.Kind, row.ID, row.Text, row.Owner, row.Due, row.Span.String(), row.Hash})
	}
	for i, o := range in.Outline {
		sp, err := resolve(o.Span)
		if err != nil {
			errs = append(errs, fmt.Sprintf("outline row %d: %v", i+1, err))
			continue
		}
		if strings.TrimSpace(o.Topic) == "" {
			errs = append(errs, fmt.Sprintf("outline row %d: needs a topic", i+1))
			continue
		}
		data.Outline = append(data.Outline, []string{sp.String(), "", oneLine(o.Topic), strings.Join(splitComma(o.Keywords), ","), hashOf(sp)})
		rep.Outline++
	}
	if len(errs) > 0 {
		return nil, nil, fmt.Errorf("digest for %s has %d problem(s); nothing was applied:\n  %s", in.Meeting, len(errs), strings.Join(errs, "\n  "))
	}
	sort.SliceStable(data.Outline, func(i, j int) bool {
		a, _ := format.ParseSpan(data.Outline[i][0])
		b, _ := format.ParseSpan(data.Outline[j][0])
		return a.StartMS < b.StartMS
	})
	return rep, data, nil
}

func openIDs(st *State, kind string) string {
	var ids []string
	for _, it := range st.Items {
		if it.Kind == kind && it.Open() {
			ids = append(ids, it.ID)
		}
	}
	if len(ids) == 0 {
		return "(none)"
	}
	if len(ids) > 30 {
		ids = append(ids[:30], "…")
	}
	return strings.Join(ids, " ")
}

// PendingItem is a meeting that needs an agent digest.
type PendingItem struct {
	Meeting string `json:"meeting"`
	Date    string `json:"date"`
	Title   string `json:"title"`
	Rev     int    `json:"rev"`
	Reason  string `json:"reason"` // new, stale, live
	Path    string `json:"transcript"`
}

// Pending lists meetings without a digest for their current revision, oldest
// first (digest in this order so closing rows find what they close).
func (c *Codec) Pending() ([]string, error) {
	items, err := c.PendingItems()
	if err != nil {
		return nil, err
	}
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.Meeting
	}
	return out, nil
}

// PendingItems is Pending with details.
func (c *Codec) PendingItems() ([]PendingItem, error) {
	_, rows, err := c.tables()
	if err != nil {
		return nil, err
	}
	var out []PendingItem
	for _, r := range rows {
		reason := ""
		switch r.Digest {
		case "":
			reason = "new"
		case "stale":
			reason = "stale"
		}
		if reason == "" {
			if m, err := c.metaOf(r.ID); err == nil && m.Live {
				reason = "live"
			}
		}
		if reason != "" {
			out = append(out, PendingItem{Meeting: r.ID, Date: r.Date, Title: r.Title, Rev: r.Rev, Reason: reason, Path: c.Store.MeetingPath(r.ID, store.TranscriptFile)})
		}
	}
	return out, nil
}

func hasKind(rows []DigestRow, kind string) bool {
	for _, r := range rows {
		if strings.EqualFold(strings.TrimSpace(r.Kind), kind) {
			return true
		}
	}
	return false
}
