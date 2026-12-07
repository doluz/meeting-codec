package index

import (
	"container/heap"
	"fmt"
	"math"
	"strings"
)

// Ranking constants.
const (
	bm25K1 = 1.2
	bm25B  = 0.75
	// proximityWeight scales the bonus for two query terms that appear next
	// to each other, in query order: weight * mean idf of the pair, once per
	// pair and doc. Positions count tokens after stopword removal.
	proximityWeight = 0.5
	// boostBonus is added once to a doc whose People include a Boost label.
	boostBonus   = 2.0
	defaultLimit = 20
	// maxQueryTerms caps the distinct terms of one query.
	maxQueryTerms = 64
)

// kindWeight multiplies the text score of a doc by its kind.
var kindWeight = [...]float64{KindWindow: 1.0, KindOutline: 1.5, KindDelta: 2.0}

// Search ranks docs for q. Text is analyzed with Tokenize; each doc that
// contains at least one query term and passes the filters gets
//
//	kindWeight * (BM25 + proximity bonus) + boost
//
// BM25 uses k1=1.2, b=0.75 and the statistics (N, avgdl, df) of all live
// docs, whatever the filters. Ties are broken by Date desc, Meeting asc,
// StartMS asc, Kind asc, Ref asc (then EndMS and the doc's order in its
// meeting), so the same index and query always give the same hits. A query
// without terms (empty or only stopwords) lists the docs that pass the
// filters by recency: Date desc, then StartMS.
func (ix *Index) Search(q Query) ([]Hit, error) {
	f, err := compileFilter(&q)
	if err != nil {
		return nil, err
	}
	st, err := ix.acquire()
	if err != nil {
		return nil, err
	}
	defer st.release()
	return st.search(q, f)
}

type filter struct {
	people   map[string]bool // lower-case labels; nil = no filter
	boost    map[string]bool
	meetings map[string]bool // nil = all
	from, to string
	kinds    [4]bool
	limit    int
}

func compileFilter(q *Query) (*filter, error) {
	f := &filter{from: q.From, to: q.To, limit: q.Limit}
	if f.limit <= 0 {
		f.limit = defaultLimit
	}
	if (q.From != "" && !isDate(q.From)) || (q.To != "" && !isDate(q.To)) {
		return nil, fmt.Errorf("seek/index: date range %q..%q is not YYYY-MM-DD", q.From, q.To)
	}
	lowerSet := func(list []string) map[string]bool {
		if len(list) == 0 {
			return nil
		}
		m := make(map[string]bool, len(list))
		for _, s := range list {
			m[strings.ToLower(s)] = true
		}
		return m
	}
	f.people = lowerSet(q.People)
	f.boost = lowerSet(q.Boost)
	if len(q.Meetings) > 0 {
		f.meetings = make(map[string]bool, len(q.Meetings))
		for _, m := range q.Meetings {
			f.meetings[m] = true
		}
	}
	if len(q.Kinds) == 0 {
		f.kinds = [4]bool{false, true, true, true}
	}
	for _, k := range q.Kinds {
		if k < KindWindow || k > KindDelta {
			return nil, fmt.Errorf("seek/index: unknown kind %d", k)
		}
		f.kinds[k] = true
	}
	return f, nil
}

// segView is the per-query view of one segment: which meetings are live,
// which pass the filters, and per-table filter results.
type segView struct {
	seg      *segment
	f        *filter
	live     []bool // meeting index -> live (not masked)
	allowed  []bool // live and passes the meeting filter
	dateOK   []bool // date index -> passes From/To
	peopleOK []bool // people index -> in the People filter (nil = no filter)
	boost    []bool // people index -> in Boost (nil = no boost)
	pcache   []uint8
}

func newSegView(seg *segment, man *manifest, f *filter) *segView {
	v := &segView{seg: seg, f: f, live: make([]bool, len(seg.meetNames)), allowed: make([]bool, len(seg.meetNames)), dateOK: make([]bool, len(seg.dates))}
	for i, name := range seg.meetNames {
		v.live[i] = man.meetings[name] == seg.id
		v.allowed[i] = v.live[i] && (f.meetings == nil || f.meetings[name])
	}
	for i, d := range seg.dates {
		v.dateOK[i] = (f.from == "" || (d != "" && d >= f.from)) && (f.to == "" || (d != "" && d <= f.to))
	}
	peopleSet := func(set map[string]bool) []bool {
		if set == nil {
			return nil
		}
		out := make([]bool, len(seg.people))
		for i, p := range seg.people {
			out[i] = set[strings.ToLower(p)]
		}
		return out
	}
	v.peopleOK = peopleSet(f.people)
	v.boost = peopleSet(f.boost)
	return v
}

// pass reports whether live doc d passes the filters.
func (v *segView) pass(d uint32) (bool, error) {
	s := v.seg
	if !v.allowed[s.docMeeting(d)] || !v.dateOK[s.docDate(d)] || !v.f.kinds[s.docKind(d)] {
		return false, nil
	}
	if v.peopleOK == nil {
		return true, nil
	}
	if v.pcache == nil {
		v.pcache = make([]uint8, s.nDocs)
	}
	switch v.pcache[d] {
	case 1:
		return true, nil
	case 2:
		return false, nil
	}
	ok, err := s.hasPerson(d, v.peopleOK)
	if err != nil {
		return false, err
	}
	v.pcache[d] = 2
	if ok {
		v.pcache[d] = 1
	}
	return ok, nil
}

// termPostings holds the filtered postings of one term in one segment.
type termPostings struct {
	raw  []byte
	docs []uint32
	tfs  []uint32
	pos  []uint32 // offset in raw of the doc's position deltas
}

func (st *state) search(q Query, f *filter) ([]Hit, error) {
	views := make([]*segView, len(st.segs))
	var n, totalLen uint64
	for i, seg := range st.segs {
		v := newSegView(seg, st.man, f)
		views[i] = v
		for mi := range seg.meetNames {
			if v.live[mi] {
				_, count, tokens := seg.meeting(mi)
				n += uint64(count)
				totalLen += tokens
			}
		}
	}
	top := &topK{limit: f.limit}
	if n == 0 {
		return nil, nil
	}

	// Distinct query terms in query order, and adjacent pairs for proximity.
	toks := Tokenize(q.Text)
	termIdx := map[string]int{}
	var terms []string
	for _, t := range toks {
		if _, ok := termIdx[t]; !ok && len(terms) < maxQueryTerms {
			termIdx[t] = len(terms)
			terms = append(terms, t)
		}
	}
	if len(terms) == 0 {
		return st.list(views, top)
	}
	type pair struct{ a, b int }
	var pairs []pair
	seenPair := map[pair]bool{}
	for i := 0; i+1 < len(toks); i++ {
		a, okA := termIdx[toks[i]]
		b, okB := termIdx[toks[i+1]]
		if p := (pair{a, b}); okA && okB && a != b && !seenPair[p] {
			seenPair[p] = true
			pairs = append(pairs, p)
		}
	}
	needPos := len(pairs) > 0

	// Read and decode the postings of each term in each segment. df counts
	// every live doc; only docs that pass the filters are kept for scoring.
	post := make([][]termPostings, len(terms))
	df := make([]uint64, len(terms))
	for ti, t := range terms {
		post[ti] = make([]termPostings, len(st.segs))
		for si, seg := range st.segs {
			e, ok := seg.lookup(t)
			if !ok {
				continue
			}
			raw, err := seg.readPostings(e)
			if err != nil {
				return nil, err
			}
			v := views[si]
			tp := &post[ti][si]
			tp.raw = raw
			it := postIter{raw: raw, nDocs: uint32(seg.nDocs)}
			for it.next() {
				if !v.live[seg.docMeeting(it.doc)] {
					continue
				}
				df[ti]++
				ok, err := v.pass(it.doc)
				if err != nil {
					return nil, err
				}
				if !ok {
					continue
				}
				tp.docs = append(tp.docs, it.doc)
				tp.tfs = append(tp.tfs, it.tf)
				if needPos {
					tp.pos = append(tp.pos, uint32(it.posStart))
				}
			}
			if it.err != nil {
				return nil, fmt.Errorf("%s: term %q: %w", seg.name(), t, it.err)
			}
		}
	}
	idf := make([]float64, len(terms))
	for ti := range terms {
		d := float64(df[ti])
		idf[ti] = math.Log(1 + (float64(n)-d+0.5)/(d+0.5))
	}
	avgdl := float64(totalLen) / float64(n)
	if avgdl == 0 {
		avgdl = 1
	}

	var posA, posB []uint32
	for si, seg := range st.segs {
		v := views[si]
		var score []float64
		var touched []uint32
		for ti := range terms {
			tp := &post[ti][si]
			if len(tp.docs) == 0 {
				continue
			}
			if score == nil {
				score = make([]float64, seg.nDocs)
			}
			w := idf[ti]
			for k, d := range tp.docs {
				tf := float64(tp.tfs[k])
				norm := bm25K1 * (1 - bm25B + bm25B*float64(seg.docLen(d))/avgdl)
				if score[d] == 0 {
					touched = append(touched, d)
				}
				score[d] += w * tf * (bm25K1 + 1) / (tf + norm)
			}
		}
		if len(touched) == 0 {
			continue
		}
		for _, p := range pairs {
			a, b := &post[p.a][si], &post[p.b][si]
			bonus := proximityWeight * (idf[p.a] + idf[p.b]) / 2
			for i, j := 0, 0; i < len(a.docs) && j < len(b.docs); {
				switch da, db := a.docs[i], b.docs[j]; {
				case da < db:
					i++
				case da > db:
					j++
				default:
					posA = decodePositions(posA[:0], a.raw[a.pos[i]:], a.tfs[i])
					posB = decodePositions(posB[:0], b.raw[b.pos[j]:], b.tfs[j])
					if adjacent(posA, posB) {
						score[da] += bonus
					}
					i++
					j++
				}
			}
		}
		for _, d := range touched {
			s := kindWeight[seg.docKind(d)] * score[d]
			if v.boost != nil {
				ok, err := seg.hasPerson(d, v.boost)
				if err != nil {
					return nil, err
				}
				if ok {
					s += boostBonus
				}
			}
			if err := top.offer(s, v, d); err != nil {
				return nil, err
			}
		}
	}
	return top.hits()
}

// list returns the docs that pass the filters by recency (no query terms).
func (st *state) list(views []*segView, top *topK) ([]Hit, error) {
	for _, v := range views {
		seg := v.seg
		for mi := range seg.meetNames {
			if !v.allowed[mi] {
				continue
			}
			first, count, _ := seg.meeting(mi)
			for d := first; d < first+count; d++ {
				ok, err := v.pass(d)
				if err != nil {
					return nil, err
				}
				if ok {
					if err := top.offer(0, v, d); err != nil {
						return nil, err
					}
				}
			}
		}
	}
	return top.hits()
}

// adjacent reports whether some position in b directly follows one in a.
func adjacent(a, b []uint32) bool {
	for i, j := 0, 0; i < len(a) && j < len(b); {
		t := a[i] + 1
		switch {
		case b[j] == t:
			return true
		case b[j] < t:
			j++
		default:
			i++
		}
	}
	return false
}

// cand is a scored doc with the fields used to break ties.
type cand struct {
	score   float64
	date    string
	meeting string
	start   int64
	end     int64
	kind    Kind
	ref     string
	ord     uint32
	v       *segView
	doc     uint32
	cold    coldDoc
}

// better is the total order of hits.
func better(a, b *cand) bool {
	if a.score != b.score {
		return a.score > b.score
	}
	if a.date != b.date {
		return a.date > b.date
	}
	if a.meeting != b.meeting {
		return a.meeting < b.meeting
	}
	if a.start != b.start {
		return a.start < b.start
	}
	if a.kind != b.kind {
		return a.kind < b.kind
	}
	if a.ref != b.ref {
		return a.ref < b.ref
	}
	if a.end != b.end {
		return a.end < b.end
	}
	return a.ord < b.ord
}

// topK keeps the best limit candidates; h[0] is the worst kept.
type topK struct {
	limit int
	h     []*cand
}

func (t *topK) Len() int           { return len(t.h) }
func (t *topK) Less(i, j int) bool { return better(t.h[j], t.h[i]) }
func (t *topK) Swap(i, j int)      { t.h[i], t.h[j] = t.h[j], t.h[i] }
func (t *topK) Push(x any)         { t.h = append(t.h, x.(*cand)) }
func (t *topK) Pop() any {
	x := t.h[len(t.h)-1]
	t.h = t.h[:len(t.h)-1]
	return x
}

func (t *topK) offer(score float64, v *segView, d uint32) error {
	seg := v.seg
	full := len(t.h) >= t.limit
	if full {
		w := t.h[0]
		if score < w.score {
			return nil
		}
		if score == w.score {
			// Cheap checks before decoding the doc.
			date := seg.dates[seg.docDate(d)]
			if date < w.date || (date == w.date && seg.meetNames[seg.docMeeting(d)] > w.meeting) {
				return nil
			}
		}
	}
	mi := seg.docMeeting(d)
	first, _, _ := seg.meeting(int(mi))
	c := &cand{score: score, date: seg.dates[seg.docDate(d)], meeting: seg.meetNames[mi], kind: seg.docKind(d), ord: d - first, v: v, doc: d}
	cd, err := seg.coldOf(d)
	if err != nil {
		return err
	}
	c.cold, c.start, c.end, c.ref = cd, cd.start, cd.end, string(cd.ref)
	if !full {
		heap.Push(t, c)
		return nil
	}
	if better(c, t.h[0]) {
		t.h[0] = c
		heap.Fix(t, 0)
	}
	return nil
}

// hits returns the kept candidates in rank order as full hits.
func (t *topK) hits() ([]Hit, error) {
	out := make([]*cand, len(t.h))
	for i := len(out) - 1; i >= 0; i-- {
		out[i] = heap.Pop(t).(*cand)
	}
	hits := make([]Hit, len(out))
	for i, c := range out {
		seg := c.v.seg
		d := Doc{Meeting: c.meeting, Date: c.date, Kind: c.kind, StartMS: c.start, EndMS: c.end, Ref: c.ref}
		if len(c.cold.people) > 0 {
			d.People = make([]string, len(c.cold.people))
			for k, p := range c.cold.people {
				d.People[k] = seg.people[p]
			}
		}
		text, err := seg.docText(&c.cold)
		if err != nil {
			return nil, err
		}
		d.Text = text
		hits[i] = Hit{Doc: d, Score: c.score}
	}
	return hits, nil
}
