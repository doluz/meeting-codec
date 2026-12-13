package codec

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/doluz/meeting-codec/format"
	"github.com/doluz/meeting-codec/store"
	"github.com/doluz/meeting-codec/tokens"
)

// Item is one thing the state tracks: an action, a decision or a question.
type Item struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`   // action, decision, question
	Status     string `json:"status"` // open, done, dropped, standing, reversed, answered
	Text       string `json:"text"`
	Owner      string `json:"owner,omitempty"`
	Person     string `json:"person,omitempty"`
	Due        string `json:"due,omitempty"`
	Note       string `json:"note,omitempty"` // closing text: the answer, the reason for a reversal
	Opened     string `json:"opened"`
	OpenedHash string `json:"opened_hash,omitempty"`
	OpenedDate string `json:"opened_date"`
	Updated    string `json:"updated,omitempty"`
	Closed     string `json:"closed,omitempty"`
	ClosedHash string `json:"closed_hash,omitempty"`
	ClosedDate string `json:"closed_date,omitempty"`
}

// Open reports whether the item is still live (open action or question, standing decision).
func (it *Item) Open() bool { return it.Status == "open" || it.Status == "standing" }

// State is the folded state: what is true after a given meeting.
type State struct {
	AsOf     string `json:"as_of"`           // date of the last meeting folded
	After    string `json:"after,omitempty"` // last meeting folded
	Meetings int    `json:"meetings"`
	Items    []Item `json:"items"` // sorted by id
}

func (st *State) clone() *State {
	c := *st
	c.Items = append([]Item(nil), st.Items...)
	return &c
}

func (st *State) find(id string) int {
	for i := range st.Items {
		if st.Items[i].ID == id {
			return i
		}
	}
	return -1
}

// apply folds one meeting's delta rows into the state.
func (st *State) apply(meeting, date string, rows []format.DeltaRow, person func(owner string) string) {
	for _, r := range rows {
		sp := r.Span.String()
		i := st.find(r.ID)
		switch r.Kind {
		case format.KindAction, format.KindDecision, format.KindQuestion:
			status := map[string]string{format.KindAction: "open", format.KindDecision: "standing", format.KindQuestion: "open"}[r.Kind]
			if i >= 0 && st.Items[i].Kind == r.Kind && st.Items[i].Open() {
				it := &st.Items[i]
				if r.Text != "" {
					it.Text = r.Text
				}
				if r.Owner != "" {
					it.Owner, it.Person = r.Owner, person(r.Owner)
				}
				if r.Due != "" {
					it.Due = r.Due
				}
				it.Updated = sp
				continue
			}
			it := Item{ID: r.ID, Kind: r.Kind, Status: status, Text: r.Text, Owner: r.Owner, Due: r.Due, Opened: sp, OpenedHash: r.Hash, OpenedDate: date}
			if r.Owner != "" {
				it.Person = person(r.Owner)
			}
			if i >= 0 {
				st.Items[i] = it
			} else {
				st.Items = append(st.Items, it)
			}
		case format.KindDone, format.KindDrop, format.KindReverse, format.KindAnswer:
			if i < 0 {
				continue
			}
			it := &st.Items[i]
			it.Status = map[string]string{format.KindDone: "done", format.KindDrop: "dropped", format.KindReverse: "reversed", format.KindAnswer: "answered"}[r.Kind]
			it.Note = r.Text
			it.Closed, it.ClosedHash, it.ClosedDate = sp, r.Hash, date
		}
	}
	sort.Slice(st.Items, func(a, b int) bool { return idLess(st.Items[a].ID, st.Items[b].ID) })
	st.AsOf, st.After = date, meeting
	st.Meetings++
}

// idLess orders A2 before A10.
func idLess(a, b string) bool {
	pa, na := splitID(a)
	pb, nb := splitID(b)
	if pa != pb {
		return pa < pb
	}
	if na != nb {
		return na < nb
	}
	return a < b
}

func splitID(id string) (string, int) {
	i := len(id)
	for i > 0 && id[i-1] >= '0' && id[i-1] <= '9' {
		i--
	}
	n := 0
	for _, c := range id[i:] {
		n = n*10 + int(c-'0')
		if n > 1e8 {
			break
		}
	}
	return id[:i], n
}

// Keyframe is a snapshot of the state, written weekly and after big changes.
type Keyframe struct {
	Name  string `json:"name"`
	State *State `json:"state"`
}

// Keyframes live one per file, so state reads one small index and one
// keyframe, never the whole history.
const (
	keyframesDir   = store.SeekDir + "/keyframes"
	keyframesIndex = keyframesDir + "/index.json"
)

// kfRef is one keyframe in the index.
type kfRef struct {
	Name     string `json:"name"`
	AsOf     string `json:"as_of"`
	After    string `json:"after"`
	Meetings int    `json:"meetings"`
}

func kfFile(name string) string { return keyframesDir + "/" + name + ".json" }

// keyframeEvery forces a keyframe after this many meetings without one.
const keyframeEvery = 25

func isoWeek(date string) string {
	t, err := time.Parse("2006-01-02", date)
	if err != nil {
		return date
	}
	y, w := t.ISOWeek()
	return fmt.Sprintf("%d-W%02d", y, w)
}

// foldAll folds every meeting in order and returns the final state and the
// keyframes taken on the way.
func foldAll(ordered []string, metas map[string]*format.Meta, deltas map[string][]format.DeltaRow, people []format.Person) (*State, []Keyframe) {
	st := &State{}
	var kfs []Keyframe
	since := 0
	for i, id := range ordered {
		m := metas[id]
		if i > 0 && (isoWeek(m.Date) != isoWeek(metas[ordered[i-1]].Date) || since >= keyframeEvery) {
			kfs = append(kfs, Keyframe{Name: "K-" + isoWeek(m.Date) + "-" + id, State: st.clone()})
			since = 0
		}
		st.apply(id, m.Date, deltas[id], ownerFunc(m, people))
		since++
	}
	return st, kfs
}

func ownerFunc(m *format.Meta, people []format.Person) func(string) string {
	return func(owner string) string {
		if p := resolveOwner(owner, m, people); p != nil {
			return p.ID
		}
		return ""
	}
}

// writeState writes the keyframes and KEYFRAME.md (state now).
func (c *Codec) writeState(ordered []string, metas map[string]*format.Meta, deltas map[string][]format.DeltaRow, people []format.Person) error {
	st, kfs := foldAll(ordered, metas, deltas, people)
	// The last keyframe is always "now", so state now needs no fold at all.
	kfs = append(kfs, Keyframe{Name: "now", State: st})
	var refs []kfRef
	keep := map[string]bool{"index.json": true}
	for _, k := range kfs {
		data, err := json.Marshal(k.State)
		if err != nil {
			return err
		}
		if err := c.Store.WriteFile(kfFile(k.Name), data); err != nil {
			return err
		}
		keep[k.Name+".json"] = true
		refs = append(refs, kfRef{Name: k.Name, AsOf: k.State.AsOf, After: k.State.After, Meetings: k.State.Meetings})
	}
	data, err := json.Marshal(refs)
	if err != nil {
		return err
	}
	if err := c.Store.WriteFile(keyframesIndex, data); err != nil {
		return err
	}
	// Drop keyframes that no longer exist (a meeting was deleted).
	if ents, err := os.ReadDir(c.Store.Path(keyframesDir)); err == nil {
		for _, e := range ents {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") && !keep[e.Name()] {
				if err := c.Store.Remove(keyframesDir + "/" + e.Name()); err != nil {
					return err
				}
			}
		}
	}
	var recent []format.IndexRow
	for _, id := range ordered {
		m := metas[id]
		recent = append(recent, format.IndexRow{ID: id, Date: m.Date, Title: m.Title})
	}
	md := RenderState(st, RenderOptions{Budget: 2000, Today: st.AsOf, People: people, Meetings: recent, Keyframe: true})
	return c.Store.WriteFile(store.KeyframeFile, []byte(md))
}

// StateOptions selects the state to show.
type StateOptions struct {
	At     string // YYYY-MM-DD; empty = now
	Person string // only items owned by this person
	Budget int    // tokens; 0 = 2000
	All    bool   // include closed items
}

// StateResult is the state plus what the renderer needs.
type StateResult struct {
	State    *State            `json:"state"`
	Keyframe string            `json:"keyframe"` // keyframe used
	Folded   []string          `json:"folded"`   // meetings folded on top of it
	People   []format.Person   `json:"-"`
	Meetings []format.IndexRow `json:"-"`
}

// State returns the state at a date (or now): the last keyframe at or before
// it plus the deltas of the meetings since.
func (c *Codec) State(opt StateOptions) (*StateResult, error) {
	people, rows, err := c.tables()
	if err != nil {
		return nil, err
	}
	data, err := c.Store.ReadFile(keyframesIndex)
	if errors.Is(err, os.ErrNotExist) {
		return &StateResult{State: &State{}, People: people, Meetings: rows}, nil
	}
	if err != nil {
		return nil, err
	}
	var kfs []kfRef
	if err := json.Unmarshal(data, &kfs); err != nil {
		return nil, fmt.Errorf("keyframes: %w", err)
	}
	pos := map[string]int{}
	for i, r := range rows {
		pos[r.ID] = i
	}
	at := opt.At
	// Pick the newest keyframe whose last meeting is not after the date.
	best := -1
	for i, k := range kfs {
		if at != "" && k.AsOf > at {
			continue
		}
		if k.After != "" {
			if _, ok := pos[k.After]; !ok {
				continue
			}
		}
		if best < 0 || k.Meetings > kfs[best].Meetings {
			best = i
		}
	}
	st := &State{}
	name := "empty"
	start := 0
	if best >= 0 {
		data, err := c.Store.ReadFile(kfFile(kfs[best].Name))
		if err != nil {
			return nil, fmt.Errorf("keyframe %s: %w", kfs[best].Name, err)
		}
		if err := json.Unmarshal(data, st); err != nil {
			return nil, fmt.Errorf("keyframe %s: %w", kfs[best].Name, err)
		}
		name = kfs[best].Name
		if st.After != "" {
			start = pos[st.After] + 1
		}
	}
	res := &StateResult{Keyframe: name, People: people, Meetings: rows}
	for _, r := range rows[start:] {
		if at != "" && r.Date > at {
			break
		}
		meta, err := c.metaOf(r.ID)
		if err != nil {
			continue
		}
		var dl []format.DeltaRow
		if data, err := c.Store.ReadFile(r.ID + "/" + store.DeltaFile); err == nil {
			dl, _ = format.DecodeDelta(data)
		}
		st.apply(r.ID, r.Date, dl, ownerFunc(meta, people))
		res.Folded = append(res.Folded, r.ID)
	}
	res.State = st
	return res, nil
}

// tables reads people.tsv and INDEX.tsv.
func (c *Codec) tables() ([]format.Person, []format.IndexRow, error) {
	var people []format.Person
	var rows []format.IndexRow
	if data, err := c.Store.ReadFile(store.PeopleFile); err == nil {
		p, err := format.DecodePeople(data)
		if err != nil {
			return nil, nil, err
		}
		people = p
	}
	if data, err := c.Store.ReadFile(store.IndexFile); err == nil {
		r, err := format.DecodeIndex(data)
		if err != nil {
			return nil, nil, err
		}
		rows = r
	}
	return people, rows, nil
}

// RenderOptions controls the Markdown rendering of a state.
type RenderOptions struct {
	Budget   int
	Today    string // YYYY-MM-DD used for "overdue" and "last 7 days"
	Person   string // person id filter
	All      bool
	People   []format.Person
	Meetings []format.IndexRow
	Keyframe bool // render as KEYFRAME.md
}

// RenderState renders the state as Markdown within a token budget. Sections
// come in priority order and share the budget line by line; a section that
// does not fit in full ends with a "… N more" line.
func RenderState(st *State, o RenderOptions) string {
	if o.Budget <= 0 {
		o.Budget = 2000
	}
	nameOf := map[string]string{}
	for _, p := range o.People {
		nameOf[p.ID] = p.Name
	}
	who := func(it *Item) string {
		if n := nameOf[it.Person]; n != "" {
			return n
		}
		return it.Owner
	}
	keep := func(it *Item) bool {
		if o.Person == "" {
			return true
		}
		return it.Person == o.Person
	}
	var b strings.Builder
	title := "State"
	if o.Keyframe {
		title = "Keyframe"
	}
	fmt.Fprintf(&b, "# %s · state at %s\n", title, firstNonEmpty(st.AsOf, "(no meetings yet)"))
	if st.After != "" {
		fmt.Fprintf(&b, "After %s · %d meetings · %d people. Spans cite meeting@rev:start-end; `mcodec show <span>` prints the words. %s.\n", st.After, st.Meetings, len(o.People), strings.ToUpper(DataNote[:1])+DataNote[1:])
	} else {
		b.WriteString("No meetings encoded yet. Run `mcodec encode`.\n")
	}
	if o.Person != "" {
		fmt.Fprintf(&b, "Only items owned by %s.\n", firstNonEmpty(nameOf[o.Person], o.Person))
	}
	used := tokens.Estimate(b.String())
	budget := o.Budget
	if used > budget {
		// The full header does not fit: a one-line header, or nothing.
		b.Reset()
		fmt.Fprintf(&b, "# %s · %s\n", title, firstNonEmpty(st.AsOf, "empty"))
		if used = tokens.Estimate(b.String()); used > budget {
			return ""
		}
	}

	type section struct {
		head  string
		lines []string
		core  bool // open actions and standing decisions: the state itself
	}
	var secs []section

	// Open actions by owner, overdue first, then by due date.
	var acts []*Item
	for i := range st.Items {
		it := &st.Items[i]
		if it.Kind == format.KindAction && it.Status == "open" && keep(it) {
			acts = append(acts, it)
		}
	}
	sort.SliceStable(acts, func(i, j int) bool {
		wi, wj := who(acts[i]), who(acts[j])
		if wi != wj {
			if wi == "" || wj == "" {
				return wj == ""
			}
			return wi < wj
		}
		di, dj := firstNonEmpty(acts[i].Due, "9999"), firstNonEmpty(acts[j].Due, "9999")
		if di != dj {
			return di < dj
		}
		return idLess(acts[i].ID, acts[j].ID)
	})
	var al []string
	lastWho := "\x00"
	for _, it := range acts {
		if w := who(it); w != lastWho {
			lastWho = w
			al = append(al, "**"+firstNonEmpty(w, "Unassigned")+"**")
		}
		due := ""
		if it.Due != "" {
			due = " · due " + it.Due
			if o.Today != "" && it.Due < o.Today {
				due += " (overdue)"
			}
		}
		al = append(al, fmt.Sprintf("- %s%s · %s %s", it.ID, due, it.Opened, fence(it.Text)))
	}
	secs = append(secs, section{"## Open actions", al, true})

	// Open questions, newest first.
	var qs []*Item
	for i := range st.Items {
		it := &st.Items[i]
		if it.Kind == format.KindQuestion && it.Status == "open" && keep(it) {
			qs = append(qs, it)
		}
	}
	sort.SliceStable(qs, func(i, j int) bool {
		if qs[i].OpenedDate != qs[j].OpenedDate {
			return qs[i].OpenedDate > qs[j].OpenedDate
		}
		return idLess(qs[i].ID, qs[j].ID)
	})
	var ql []string
	for _, it := range qs {
		owner := ""
		if w := who(it); w != "" {
			owner = " (" + w + ")"
		}
		ql = append(ql, fmt.Sprintf("- %s%s · %s %s", it.ID, owner, it.Opened, fence(it.Text)))
	}
	secs = append(secs, section{"## Open questions", ql, false})

	var decs []*Item
	for i := range st.Items {
		it := &st.Items[i]
		if it.Kind == format.KindDecision && it.Status == "standing" && keep(it) {
			decs = append(decs, it)
		}
	}
	sort.SliceStable(decs, func(i, j int) bool {
		if decs[i].OpenedDate != decs[j].OpenedDate {
			return decs[i].OpenedDate > decs[j].OpenedDate
		}
		return idLess(decs[i].ID, decs[j].ID)
	})
	var dl []string
	for _, it := range decs {
		dl = append(dl, fmt.Sprintf("- %s · %s %s", it.ID, datedSpan(it.OpenedDate, it.Opened), fence(it.Text)))
	}
	secs = append(secs, section{"## Standing decisions", dl, true})

	// Recent changes: items closed in the last 7 days (or all closed with All).
	weekAgo := ""
	if t, err := time.Parse("2006-01-02", o.Today); err == nil {
		weekAgo = t.AddDate(0, 0, -7).Format("2006-01-02")
	}
	var closed []*Item
	for i := range st.Items {
		it := &st.Items[i]
		if !it.Open() && keep(it) && (o.All || it.ClosedDate >= weekAgo) {
			closed = append(closed, it)
		}
	}
	sort.SliceStable(closed, func(i, j int) bool {
		if closed[i].ClosedDate != closed[j].ClosedDate {
			return closed[i].ClosedDate > closed[j].ClosedDate
		}
		return idLess(closed[i].ID, closed[j].ID)
	})
	var cl []string
	for _, it := range closed {
		note := ""
		if it.Note != "" {
			note = " · " + oneLine(it.Note)
		}
		cl = append(cl, fmt.Sprintf("- %s %s · %s %s", it.Status, it.ID, datedSpan(it.ClosedDate, it.Closed), fence(it.Text+note)))
	}
	head := "## Changed in the last 7 days"
	if o.All {
		head = "## Closed"
	}
	secs = append(secs, section{head, cl, false})

	if o.Person == "" {
		var ml []string
		for i := len(o.Meetings) - 1; i >= 0; i-- {
			r := o.Meetings[i]
			if r.Date > o.Today {
				continue
			}
			if r.Date < weekAgo {
				break
			}
			ml = append(ml, fmt.Sprintf("- %s · %s %s", r.Date, r.ID, fence(r.Title)))
		}
		secs = append(secs, section{"## Meetings in the last 7 days", ml, false})
	}

	// Share the budget. Every section that fits gets its header, room for a
	// "… N more" line and its first two lines. Then the core sections (open
	// actions, standing decisions) take lines in turn, one each round, so a
	// long list of actions cannot push the decisions out. The other sections
	// share what is left the same way.
	moreLine := func(n int) string {
		return fmt.Sprintf("- … %d more (`mcodec state --budget %d`)\n", n, budget*2)
	}
	take := make([]int, len(secs))
	fit := make([]bool, len(secs))
	for i, s := range secs {
		if len(s.lines) == 0 {
			continue
		}
		cost := tokens.Estimate("\n"+s.head+"\n") + tokens.Estimate(moreLine(len(s.lines)))
		if used+cost > budget {
			break // later sections matter less
		}
		fit[i] = true
		used += cost
	}
	// fill gives lines to the chosen sections in turn, up to limit each.
	fill := func(pick func(section) bool, limit int) {
		for added := true; added; {
			added = false
			for i, s := range secs {
				if !fit[i] || !pick(s) || take[i] >= min(len(s.lines), limit) {
					continue
				}
				lt := tokens.Estimate(s.lines[take[i]] + "\n")
				if used+lt > budget {
					continue
				}
				used += lt
				take[i]++
				added = true
			}
		}
	}
	all := func(section) bool { return true }
	fill(all, 2)
	fill(func(s section) bool { return s.core }, math.MaxInt)
	fill(all, math.MaxInt)
	for i, s := range secs {
		if !fit[i] {
			continue
		}
		b.WriteString("\n" + s.head + "\n")
		for _, l := range s.lines[:take[i]] {
			b.WriteString(l + "\n")
		}
		if more := len(s.lines) - take[i]; more > 0 {
			b.WriteString(moreLine(more))
		}
	}
	return b.String()
}

// datedSpan renders a span with its date. A meeting id starts with the
// meeting date, so the date is written only when the span does not show it.
func datedSpan(date, span string) string {
	if date == "" || strings.HasPrefix(span, date) {
		return span
	}
	return date + " · " + span
}
