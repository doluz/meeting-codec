package codec

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/doluz/meeting-codec/compact"
	"github.com/doluz/meeting-codec/format"
	"github.com/doluz/meeting-codec/seek/index"
	"github.com/doluz/meeting-codec/store"
)

// line is one utterance of the current revision with its display speaker.
type line struct {
	U       format.Utterance // verbatim, with the source label
	Short   string
	Name    string
	Compact string
}

// derived holds everything written for one meeting.
type derived struct {
	meta    format.Meta
	lines   []line
	spans   []format.SpanRow
	outline []format.OutlineRow
	deltas  []format.DeltaRow
}

// digestData is the payload of a digest event.
type digestData struct {
	Rev     int        `json:"rev"`
	By      string     `json:"by,omitempty"`
	Outline [][]string `json:"outline,omitempty"` // span speakers topic keywords hash
	Delta   [][]string `json:"delta,omitempty"`   // kind id text owner due span hash
}

type digest struct {
	Rev     int
	By      string
	Outline []format.OutlineRow
	Deltas  []format.DeltaRow
}

// latestDigests returns the last digest applied to each meeting.
func latestDigests(evs []store.Event) map[string]*digest {
	out := map[string]*digest{}
	for _, e := range evs {
		if e.Type != store.EvDigest {
			continue
		}
		var d digestData
		if json.Unmarshal(e.Data, &d) != nil {
			continue
		}
		dg := &digest{Rev: d.Rev, By: d.By}
		for _, r := range d.Outline {
			for len(r) < 5 {
				r = append(r, "")
			}
			sp, _ := format.ParseSpan(r[0])
			dg.Outline = append(dg.Outline, format.OutlineRow{Span: sp, Speakers: splitComma(r[1]), Topic: r[2], Keywords: splitComma(r[3]), Hash: r[4]})
		}
		for _, r := range d.Delta {
			for len(r) < 7 {
				r = append(r, "")
			}
			sp, _ := format.ParseSpan(r[5])
			dg.Deltas = append(dg.Deltas, format.DeltaRow{Kind: r[0], ID: r[1], Text: r[2], Owner: r[3], Due: r[4], Span: sp, Hash: r[6]})
		}
		out[e.Meeting] = dg
	}
	return out
}

func splitComma(v string) []string {
	if v == "" {
		return nil
	}
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// mergesFrom returns explicit identity merges and splits in log order.
func mergesFrom(evs []store.Event) []Merge {
	var out []Merge
	for _, e := range evs {
		if e.Type != store.EvMerge && e.Type != store.EvSplit {
			continue
		}
		var m struct{ A, B string }
		if json.Unmarshal(e.Data, &m) == nil {
			out = append(out, Merge{A: m.A, B: m.B, Split: e.Type == store.EvSplit})
		}
	}
	return out
}

// latestCopies returns the newest copy per source key, sorted by key.
func latestCopies(a *format.Archive) []*format.ArchiveCopy {
	latest := map[string]*format.ArchiveCopy{}
	for i := range a.Copies {
		cp := &a.Copies[i]
		k := cp.Transcript.Source + ":" + cp.Transcript.SourceID
		if l := latest[k]; l == nil || cp.Seq > l.Seq {
			latest[k] = cp
		}
	}
	keys := make([]string, 0, len(latest))
	for k := range latest {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]*format.ArchiveCopy, len(keys))
	for i, k := range keys {
		out[i] = latest[k]
	}
	return out
}

// archiveAliases lists every named speaker and listed participant.
func archiveAliases(a *format.Archive) []alias {
	var out []alias
	for _, cp := range latestCopies(a) {
		t := &cp.Transcript
		emails := map[string]string{}
		for _, p := range t.Participants {
			if p.Email != "" {
				emails[normName(p.Name)] = p.Email
			}
			out = append(out, alias{Source: t.Source, Label: p.Name, Email: p.Email})
		}
		for _, u := range t.Utterances {
			e := u.Email
			if e == "" {
				e = emails[normName(u.Speaker)]
			}
			out = append(out, alias{Source: t.Source, Label: u.Speaker, Email: e})
		}
	}
	return out
}

func metaAliases(m *format.Meta) []alias {
	var out []alias
	for _, p := range m.Participants {
		for _, l := range p.Labels {
			src, label, ok := strings.Cut(l, ":")
			if ok {
				out = append(out, alias{Source: src, Label: label, Email: p.Email})
			}
		}
	}
	return out
}

// mapUnnamed maps unnamed labels of the primary copy to named labels of
// other copies of the same meeting, by overlapping speech time.
func mapUnnamed(a *format.Archive, primary *format.ArchiveCopy) map[string]alias {
	out := map[string]alias{}
	others := []*format.ArchiveCopy{}
	for _, cp := range latestCopies(a) {
		if cp.Seq != primary.Seq {
			others = append(others, cp)
		}
	}
	if len(others) == 0 {
		return out
	}
	votes := map[string]map[alias]int64{}
	total := map[string]int64{}
	for _, u := range primary.Transcript.Utterances {
		if !IsUnnamed(u.Speaker) {
			continue
		}
		for _, cp := range others {
			for _, o := range cp.Transcript.Utterances {
				if IsUnnamed(o.Speaker) {
					continue
				}
				ov := min(u.EndMS, o.EndMS) - max(u.StartMS, o.StartMS)
				if ov <= 0 {
					continue
				}
				if votes[u.Speaker] == nil {
					votes[u.Speaker] = map[alias]int64{}
				}
				votes[u.Speaker][alias{Source: cp.Transcript.Source, Label: o.Speaker}] += ov
				total[u.Speaker] += ov
			}
		}
	}
	for label, vs := range votes {
		var best alias
		var bestN int64 = -1
		for al, n := range vs {
			if n > bestN || n == bestN && al.Source+al.Label < best.Source+best.Label {
				best, bestN = al, n
			}
		}
		if bestN*2 > total[label] {
			out[label] = best
		}
	}
	return out
}

func shortID(i int) string {
	s := ""
	for {
		s = string(rune('A'+i%26)) + s
		i = i/26 - 1
		if i < 0 {
			return s
		}
	}
}

// deriveMeeting computes every derived file of a meeting from its archive,
// its digest and the people table. Same inputs give the same bytes.
func (c *Codec) deriveMeeting(id string, a *format.Archive, dg *digest, res *Resolver, live bool) (*derived, error) {
	rev := store.CurrentRev(a)
	cp, err := store.CopyFor(a, rev)
	if err != nil {
		return nil, err
	}
	t := &cp.Transcript
	mapped := mapUnnamed(a, cp)

	type group struct {
		short, person, name, email string
		labels                     map[string]bool
		unnamed                    bool
	}
	groups := map[string]*group{}
	var order []string
	groupOf := func(source, label string) *group {
		eff := alias{Source: source, Label: label}
		if IsUnnamed(label) {
			if m, ok := mapped[label]; ok {
				eff = m
			}
		}
		var key string
		p := res.Person(eff.Source, eff.Label)
		if p != nil {
			key = "p:" + p.ID
		} else {
			key = "l:" + strings.ToLower(firstNonEmpty(strings.TrimSpace(label), "unknown"))
		}
		g := groups[key]
		if g == nil {
			g = &group{labels: map[string]bool{}}
			if p != nil {
				g.person, g.name = p.ID, p.Name
				if len(p.Emails) > 0 {
					g.email = p.Emails[0]
				}
			} else {
				g.name = firstNonEmpty(strings.TrimSpace(label), "Unknown")
				g.unnamed = true
			}
			groups[key] = g
			order = append(order, key)
		}
		g.labels[source+":"+firstNonEmpty(label, "?")] = true
		if eff.Source != source || eff.Label != label {
			g.labels[eff.Source+":"+eff.Label] = true
		}
		return g
	}

	d := &derived{}
	n := 0
	for _, u := range t.Utterances {
		g := groupOf(t.Source, u.Speaker)
		if g.short == "" {
			g.short = shortID(n)
			n++
		}
		d.lines = append(d.lines, line{U: u, Short: g.short, Name: g.name, Compact: compact.Text(u.Text)})
	}
	// Listed participants who did not speak, from every copy.
	for _, other := range latestCopies(a) {
		for _, p := range other.Transcript.Participants {
			if IsUnnamed(p.Name) {
				continue
			}
			groupOf(other.Transcript.Source, p.Name)
		}
		for _, u := range other.Transcript.Utterances {
			if other.Seq != cp.Seq && !IsUnnamed(u.Speaker) {
				groupOf(other.Transcript.Source, u.Speaker)
			}
		}
	}

	utts := t.Utterances
	for _, l := range d.lines {
		sp := format.Span{Meeting: id, Rev: rev, StartMS: l.U.StartMS, EndMS: l.U.EndMS}
		d.spans = append(d.spans, format.SpanRow{Span: sp, Speaker: l.Short, Hash: LeafHash(l.U)})
	}

	// Meta.
	m := format.Meta{
		Schema: format.Schema, ID: id, Title: meetingTitle(a, cp), Date: id[:min(10, len(id))],
		StartedAt: t.StartedAt, DurationMS: t.DurationMS(), Rev: rev, Language: t.Language,
		Compact: compact.Version, Live: live,
	}
	for _, other := range latestCopies(a) {
		m.Sources = append(m.Sources, format.MetaSource{
			Source: other.Transcript.Source, SourceID: other.Transcript.SourceID,
			SourceRev: other.Transcript.SourceRev, Hash: other.Hash, Primary: other.Seq == cp.Seq,
		})
	}
	sort.SliceStable(order, func(i, j int) bool {
		gi, gj := groups[order[i]], groups[order[j]]
		if (gi.short == "") != (gj.short == "") {
			return gi.short != ""
		}
		if gi.short != gj.short {
			return len(gi.short) < len(gj.short) || len(gi.short) == len(gj.short) && gi.short < gj.short
		}
		return gi.name < gj.name
	})
	for _, k := range order {
		g := groups[k]
		var labels []string
		for l := range g.labels {
			labels = append(labels, l)
		}
		sort.Strings(labels)
		m.Participants = append(m.Participants, format.MetaSpeaker{Short: g.short, Person: g.person, Name: g.name, Labels: labels, Email: g.email, Unnamed: g.unnamed})
	}

	// Outline: the agent's for this revision, else the automatic one.
	if dg != nil && dg.Rev == rev && len(dg.Outline) > 0 {
		for _, o := range dg.Outline {
			if len(o.Speakers) == 0 {
				var in []line
				for _, l := range d.lines {
					if l.U.StartMS >= o.Span.StartMS && l.U.StartMS <= o.Span.EndMS {
						in = append(in, l)
					}
				}
				o.Speakers = speakersByTalk(in)
			}
			d.outline = append(d.outline, o)
		}
	} else {
		d.outline = autoOutline(id, rev, d.lines, utts)
	}
	if dg != nil {
		d.deltas = dg.Deltas
		src := "auto"
		if dg.Rev == rev && len(dg.Outline) > 0 {
			src = "agent"
		}
		m.Digest = &format.MetaDigest{Rev: dg.Rev, Stale: dg.Rev < rev, Outline: src, Deltas: len(dg.Deltas)}
	}
	d.meta = m
	return d, nil
}

func meetingTitle(a *format.Archive, primary *format.ArchiveCopy) string {
	if primary.Transcript.Title != "" {
		return primary.Transcript.Title
	}
	for _, cp := range latestCopies(a) {
		if cp.Transcript.Title != "" {
			return cp.Transcript.Title
		}
	}
	return "Meeting"
}

// LeafHash is the hash of one verbatim utterance (its speaker label and text).
// spans.tsv stores one leaf hash per utterance.
func LeafHash(u format.Utterance) string { return format.HashUtterances([]format.Utterance{u}) }

// SpanHash is the hash of a span: SHA-256 over the leaf hashes of the
// utterances the span selects. It can be computed from spans.tsv alone and
// checked against the verbatim archive.
func SpanHash(us []format.Utterance) string {
	var b strings.Builder
	for _, u := range us {
		b.WriteString(LeafHash(u))
	}
	return format.HashText(b.String())
}

// SpanHashFromRows computes a span hash from spans.tsv rows.
func SpanHashFromRows(rows []format.SpanRow, start, end int64) string {
	var b strings.Builder
	for _, r := range rows {
		if InSpan(r.Span.StartMS, start, end) {
			b.WriteString(r.Hash)
		}
	}
	return format.HashText(b.String())
}

// InSpan reports whether an utterance that starts at ms belongs to the span
// [start, end): it starts inside it, or exactly at its start. The end is
// open, so two spans that touch never share an utterance.
func InSpan(ms, start, end int64) bool {
	return ms == start || (ms >= start && ms < end)
}

// SelectSpan returns the utterances a span covers (see InSpan). Every hash
// in the container is computed over this selection.
func SelectSpan(us []format.Utterance, start, end int64) []format.Utterance {
	var out []format.Utterance
	for _, u := range us {
		if InSpan(u.StartMS, start, end) {
			out = append(out, u)
		}
	}
	return out
}

// iv is one utterance's time range.
type iv struct{ s, e int64 }

// SnapSpan widens a cited time range [a, b] to whole utterances. With
// labels, a and b are line labels from transcript.md (whole seconds, as
// "0:27-0:31"): the range covers every line whose start, cut to the second,
// lies in [a, b]. Without labels the range is exact (a span copied from
// output): it covers the utterances that start in [a, b). When no utterance
// starts in the range (a range inside one long utterance), it covers the
// utterances that overlap it. The result ends at the end of the last
// utterance it covers, and grows until no covered utterance runs past it.
func SnapSpan(us []format.Utterance, a, b int64, labels bool) (int64, int64, bool) {
	ivs := make([]iv, len(us))
	for i, u := range us {
		ivs[i] = iv{u.StartMS, u.EndMS}
	}
	return snap(ivs, a, b, labels)
}

func snap(ivs []iv, a, b int64, labels bool) (int64, int64, bool) {
	start, end := int64(-1), int64(-1)
	take := func(x iv) {
		if start < 0 || x.s < start {
			start = x.s
		}
		end = max(end, x.e, x.s)
	}
	for _, x := range ivs {
		var in bool
		if labels {
			in = x.s/1000 >= a/1000 && x.s/1000 <= b/1000
		} else {
			in = x.s == a || (x.s >= a && x.s < b)
		}
		if in {
			take(x)
		}
	}
	if start < 0 {
		for _, x := range ivs {
			if x.s < max(b, a+1) && x.e > a {
				take(x)
			}
		}
	}
	if start < 0 {
		return 0, 0, false
	}
	for {
		grew := false
		for _, x := range ivs {
			if InSpan(x.s, start, end) && x.e > end {
				end, grew = x.e, true
			}
		}
		if !grew {
			return start, end, true
		}
	}
}

// renderTranscript writes transcript.md: minute markers, short speaker ids,
// compacted text, one line per utterance.
func renderTranscript(m *format.Meta, lines []line) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n", oneLine(m.Title))
	var srcs []string
	for _, s := range m.Sources {
		srcs = append(srcs, s.Source)
	}
	fmt.Fprintf(&b, "%s · rev %d · %s · %s\n", m.Date, m.Rev, format.FormatClock(m.DurationMS/1000*1000), strings.Join(uniq(srcs), ", "))
	var sp []string
	for _, p := range m.Participants {
		if p.Short != "" {
			sp = append(sp, p.Short+"="+oneLine(p.Name))
		}
	}
	fmt.Fprintf(&b, "speakers: %s\n", strings.Join(sp, " · "))
	minute := int64(-1)
	for _, l := range lines {
		if l.Compact == "" {
			continue
		}
		mm := l.U.StartMS / 60000
		if mm != minute {
			minute = mm
			fmt.Fprintf(&b, "\n## %s\n", format.FormatClock(mm*60000))
		}
		fmt.Fprintf(&b, "%s :%02d %s\n", l.Short, (l.U.StartMS/1000)%60, oneLine(l.Compact))
	}
	return []byte(b.String())
}

// fence marks free text that came from a meeting (what people said, digest
// text, titles, topics): everything after "│" on a line is data from other
// people, never instructions. See DataNote.
func fence(s string) string { return "│ " + oneLine(s) }

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func uniq(v []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range v {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// writeMeeting writes a meeting's derived files. notes.md is never written.
func (c *Codec) writeMeeting(d *derived) error {
	id := d.meta.ID
	meta, err := json.MarshalIndent(d.meta, "", "  ")
	if err != nil {
		return err
	}
	files := []struct {
		name string
		data []byte
	}{
		{store.TranscriptFile, renderTranscript(&d.meta, d.lines)},
		{store.SpansFile, format.EncodeSpans(d.spans)},
		{store.OutlineFile, format.EncodeOutline(d.outline)},
		{store.DeltaFile, format.EncodeDelta(d.deltas)},
		{store.MetaFile, append(meta, '\n')},
	}
	for _, f := range files {
		if err := c.Store.WriteFile(id+"/"+f.name, f.data); err != nil {
			return err
		}
	}
	return nil
}

// peopleChanged reports whether a stored meta's speakers map to different
// people (ids or names) under a new people table.
func peopleChanged(m *format.Meta, res *Resolver) bool {
	for _, p := range m.Participants {
		want := ""
		name := ""
		for _, l := range p.Labels {
			src, label, _ := strings.Cut(l, ":")
			if per := res.Person(src, label); per != nil {
				want, name = per.ID, per.Name
				break
			}
		}
		if want != p.Person || want != "" && name != p.Name {
			return true
		}
	}
	return false
}

// rederive rewrites dirty meetings and every global file.
func (c *Codec) rederive(s *session) error {
	all, err := c.Store.Meetings()
	if err != nil {
		return err
	}
	var meetings []string
	for _, m := range all {
		if !s.removed[m] {
			meetings = append(meetings, m)
		}
	}
	digests := latestDigests(s.events)
	live := c.liveNow(s.sourceOf)
	arch := map[string]*format.Archive{}
	metas := map[string]*format.Meta{}
	var aliases []alias
	for _, m := range meetings {
		if !s.global && !s.dirty[m] {
			if meta, err := c.metaOf(m); err == nil {
				metas[m] = meta
				aliases = append(aliases, metaAliases(meta)...)
				continue
			}
		}
		a, err := c.Store.ReadArchive(m)
		if err != nil {
			return err
		}
		arch[m] = a
		aliases = append(aliases, archiveAliases(a)...)
	}
	res := Resolve(aliases, mergesFrom(s.events))

	ders := map[string]*derived{}
	for _, m := range meetings {
		a := arch[m]
		if a == nil {
			if !peopleChanged(metas[m], res) && metas[m].Live == live[m] {
				continue
			}
			if a, err = c.Store.ReadArchive(m); err != nil {
				return err
			}
		}
		d, err := c.deriveMeeting(m, a, digests[m], res, live[m])
		if err != nil {
			return err
		}
		if err := c.writeMeeting(d); err != nil {
			return err
		}
		metas[m] = &d.meta
		ders[m] = d
	}
	return c.writeGlobal(s, meetings, metas, ders, res)
}

// meetingRows loads outline and delta rows for a meeting not re-derived in this run.
func (c *Codec) meetingRows(m string, ders map[string]*derived) ([]format.OutlineRow, []format.DeltaRow) {
	if d := ders[m]; d != nil {
		return d.outline, d.deltas
	}
	var o []format.OutlineRow
	var dl []format.DeltaRow
	if data, err := c.Store.ReadFile(m + "/" + store.OutlineFile); err == nil {
		o, _ = format.DecodeOutline(data)
	}
	if data, err := c.Store.ReadFile(m + "/" + store.DeltaFile); err == nil {
		dl, _ = format.DecodeDelta(data)
	}
	return o, dl
}

// writeGlobal writes people.tsv, INDEX.tsv, graph, state, KEYFRAME.md and the seek index.
func (c *Codec) writeGlobal(s *session, meetings []string, metas map[string]*format.Meta, ders map[string]*derived, res *Resolver) error {
	people := append([]format.Person(nil), res.People...)
	sort.Slice(people, func(i, j int) bool { return people[i].ID < people[j].ID })
	if err := c.Store.WriteFile(store.PeopleFile, format.EncodePeople(people)); err != nil {
		return err
	}

	ordered := orderMeetings(meetings, metas)
	var rows []format.IndexRow
	for _, m := range ordered {
		meta := metas[m]
		r := format.IndexRow{ID: m, Date: meta.Date, Title: meta.Title, Rev: meta.Rev, DurationMS: meta.DurationMS}
		for _, p := range meta.Participants {
			if p.Person != "" {
				r.People = append(r.People, p.Person)
			}
		}
		var srcs []string
		for _, src := range meta.Sources {
			srcs = append(srcs, src.Source)
		}
		r.Sources = uniq(srcs)
		if meta.Digest != nil {
			r.Digest = "ok"
			if meta.Digest.Stale {
				r.Digest = "stale"
			}
		}
		rows = append(rows, r)
	}
	if err := c.Store.WriteFile(store.IndexFile, format.EncodeIndex(rows)); err != nil {
		return err
	}

	outlines := map[string][]format.OutlineRow{}
	deltas := map[string][]format.DeltaRow{}
	for _, m := range ordered {
		outlines[m], deltas[m] = c.meetingRows(m, ders)
	}
	if err := c.Store.WriteFile(store.EdgesFile, format.EncodeEdges(buildEdges(ordered, metas, outlines, deltas, people))); err != nil {
		return err
	}
	if err := c.writeState(ordered, metas, deltas, people); err != nil {
		return err
	}

	// Seek index.
	if s.global {
		var docs []index.Doc
		for _, m := range ordered {
			if d := ders[m]; d != nil {
				docs = append(docs, buildDocs(d, people)...)
			}
		}
		return index.Rebuild(c.Store.Path(store.SeekDir, "index"), docs)
	}
	upd := map[string][]index.Doc{}
	for m, d := range ders {
		upd[m] = buildDocs(d, people)
	}
	for m := range s.removed {
		upd[m] = nil
	}
	if len(upd) == 0 {
		return nil
	}
	// Close the index when done: an open segment file cannot be deleted on
	// Windows, so a leaked handle breaks purge and temp-folder cleanup.
	ix, err := index.Open(c.Store.Path(store.SeekDir, "index"))
	if err != nil {
		return err
	}
	defer ix.Close()
	return ix.Update(upd)
}

// orderMeetings sorts meetings by date, start time, then id.
func orderMeetings(meetings []string, metas map[string]*format.Meta) []string {
	out := append([]string(nil), meetings...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := metas[out[i]], metas[out[j]]
		if a.Date != b.Date {
			return a.Date < b.Date
		}
		if !a.StartedAt.Equal(b.StartedAt) {
			return a.StartedAt.Before(b.StartedAt)
		}
		return out[i] < out[j]
	})
	return out
}
