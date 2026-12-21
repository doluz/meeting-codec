package index

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func win(meeting, date string, min int, people []string, text string) Doc {
	return Doc{Meeting: meeting, Date: date, Kind: KindWindow, StartMS: int64(min) * 60000, EndMS: int64(min+1) * 60000, People: people, Text: text}
}

func mustOpen(t testing.TB, dir string) *Index {
	t.Helper()
	ix, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { ix.Close() })
	return ix
}

func mustSearch(t testing.TB, ix *Index, q Query) []Hit {
	t.Helper()
	hits, err := ix.Search(q)
	if err != nil {
		t.Fatalf("Search(%+v): %v", q, err)
	}
	return hits
}

// keys renders hits compactly for comparisons.
func keys(hits []Hit) []string {
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = fmt.Sprintf("%s@%d/k%d/%s", h.Doc.Meeting, h.Doc.StartMS/60000, h.Doc.Kind, h.Doc.Ref)
	}
	return out
}

func segFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if e.Name() != manifestName {
			out = append(out, e.Name())
		}
	}
	return out
}

func sampleDocs() []Doc {
	return []Doc{
		win("2026-11-04-pricing", "2026-11-04", 0, []string{"Alice", "Bob"}, "We reviewed the pricing plan for enterprise customers."),
		win("2026-11-04-pricing", "2026-11-04", 1, []string{"Bob"}, "Bob thinks the discount is too deep for Q1."),
		{Meeting: "2026-11-04-pricing", Date: "2026-11-04", Kind: KindOutline, StartMS: 0, EndMS: 120000, People: []string{"Alice"}, Text: "Pricing plan: enterprise discount", Ref: "|o1"},
		{Meeting: "2026-11-04-pricing", Date: "2026-11-04", Kind: KindDelta, StartMS: 60000, EndMS: 90000, People: []string{"bob"}, Text: "action Bob drafts the Q1 discount table", Ref: "A1|span"},
		win("2026-11-10-roadmap", "2026-11-10", 0, []string{"Carol"}, "The roadmap moves the migration to Q2."),
		win("2026-11-10-roadmap", "2026-11-10", 1, []string{"Carol", "Alice"}, "Alice asked whether pricing changes the roadmap."),
		{Meeting: "2026-11-10-roadmap", Date: "2026-11-10", Kind: KindDelta, StartMS: 60000, EndMS: 70000, People: []string{"Carol"}, Text: "decision migration moves to Q2", Ref: "D1|span"},
	}
}

func TestOpenEmpty(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "idx")
	ix := mustOpen(t, dir)
	if hits := mustSearch(t, ix, Query{Text: "pricing"}); len(hits) != 0 {
		t.Fatalf("empty index returned %d hits", len(hits))
	}
	if s := ix.Stats(); s != (Stats{}) {
		t.Fatalf("Stats of empty index = %+v", s)
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		t.Fatalf("Open did not create the directory: %v", err)
	}
	if files := segFiles(t, dir); len(files) != 0 {
		t.Fatalf("Open wrote files: %v", files)
	}
}

func TestSegmentRoundTrip(t *testing.T) {
	dir := t.TempDir()
	docs := sampleDocs()
	if err := Rebuild(dir, docs); err != nil {
		t.Fatal(err)
	}
	ix := mustOpen(t, dir)
	st := ix.Stats()
	if st.Docs != len(docs) || st.Segments != 1 || st.Bytes <= 0 {
		t.Fatalf("Stats = %+v", st)
	}
	for _, name := range append(segFiles(t, dir), manifestName) {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 { // Windows has no POSIX modes
			t.Errorf("%s mode %v, want 0600", name, fi.Mode().Perm())
		}
	}

	// Every doc comes back with its fields; text only for outline and delta.
	hits := mustSearch(t, ix, Query{Limit: 100})
	if len(hits) != len(docs) {
		t.Fatalf("listing returned %d docs, want %d", len(hits), len(docs))
	}
	byKey := map[string]Doc{}
	for _, d := range docs {
		byKey[fmt.Sprintf("%s/%d/%d", d.Meeting, d.StartMS, d.Kind)] = d
	}
	for _, h := range hits {
		want := byKey[fmt.Sprintf("%s/%d/%d", h.Doc.Meeting, h.Doc.StartMS, h.Doc.Kind)]
		if !storesText(want.Kind) {
			want.Text = ""
		}
		if !reflect.DeepEqual(h.Doc, want) {
			t.Errorf("round trip:\n got %+v\nwant %+v", h.Doc, want)
		}
	}

	// Postings: decode every term of the segment and compare with Tokenize.
	type key struct {
		meeting string
		ord     uint32
	}
	want := map[string]map[key][]uint32{}
	groups := map[string][]Doc{}
	for _, d := range docs {
		groups[d.Meeting] = append(groups[d.Meeting], d)
	}
	for m, g := range groups {
		sorted := canonicalOrder(g) // the order addMeeting stores
		for ord, d := range sorted {
			for pos, tok := range Tokenize(d.Text) {
				if want[tok] == nil {
					want[tok] = map[key][]uint32{}
				}
				k := key{m, uint32(ord)}
				want[tok][k] = append(want[tok][k], uint32(pos))
			}
		}
	}
	s, err := ix.acquire()
	if err != nil {
		t.Fatal(err)
	}
	defer s.release()
	seg := s.segs[0]
	post, err := seg.readSection(secPostings, seg.postCRC)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]map[key][]uint32{}
	for ti := 0; ti < seg.nTerms; ti++ {
		term := string(seg.termAt(ti))
		off, end := seg.postRange(ti)
		it := postIter{raw: post[off:end], nDocs: uint32(seg.nDocs)}
		got[term] = map[key][]uint32{}
		n := 0
		for it.next() {
			mi := seg.docMeeting(it.doc)
			first, _, _ := seg.meeting(int(mi))
			got[term][key{seg.meetNames[mi], it.doc - first}] = decodePositions(nil, it.raw[it.posStart:it.i], it.tf)
			n++
		}
		if it.err != nil {
			t.Fatalf("term %q: %v", term, it.err)
		}
		if e, _ := seg.lookup(term); e != ti {
			t.Errorf("lookup(%q) = %d, want %d", term, e, ti)
		}
		if df := int(binaryDF(seg, ti)); df != n {
			t.Errorf("term %q df %d, postings %d", term, df, n)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("postings differ from Tokenize\n got %v\nwant %v", got, want)
	}
	if _, ok := seg.lookup("zzz-not-there"); ok {
		t.Error("lookup found a missing term")
	}
}

func binaryDF(s *segment, i int) uint32 {
	e := s.dict[i*dictSize+4:]
	return uint32(e[0]) | uint32(e[1])<<8 | uint32(e[2])<<16 | uint32(e[3])<<24
}

func canonicalOrder(docs []Doc) []Doc {
	out := append([]Doc(nil), docs...)
	sort.SliceStable(out, func(i, j int) bool {
		x, y := out[i], out[j]
		if x.StartMS != y.StartMS {
			return x.StartMS < y.StartMS
		}
		if x.Kind != y.Kind {
			return x.Kind < y.Kind
		}
		if x.Ref != y.Ref {
			return x.Ref < y.Ref
		}
		return x.EndMS < y.EndMS
	})
	return out
}

func TestUpdateMasking(t *testing.T) {
	dir := t.TempDir()
	ix := mustOpen(t, dir)
	other := mustOpen(t, dir) // a second reader of the same directory
	err := ix.Update(map[string][]Doc{
		"m-a": {win("", "2026-01-01", 0, nil, "alpha kickoff"), win("", "2026-01-01", 1, nil, "alpha budget")},
		"m-b": {win("", "2026-01-02", 0, nil, "bravo kickoff")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := keys(mustSearch(t, other, Query{Text: "kickoff"})); len(got) != 2 {
		t.Fatalf("second reader did not see the update: %v", got)
	}
	// Re-encode m-a: old docs are masked, new ones are found.
	if err := ix.Update(map[string][]Doc{"m-a": {win("m-a", "2026-01-01", 5, nil, "charlie kickoff")}}); err != nil {
		t.Fatal(err)
	}
	for _, r := range []*Index{ix, other} {
		if hits := mustSearch(t, r, Query{Text: "alpha"}); len(hits) != 0 {
			t.Fatalf("masked docs still found: %v", keys(hits))
		}
		if got, want := keys(mustSearch(t, r, Query{Text: "charlie"})), []string{"m-a@5/k1/"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("charlie: %v, want %v", got, want)
		}
		if got := keys(mustSearch(t, r, Query{Text: "kickoff"})); len(got) != 2 {
			t.Fatalf("kickoff after re-encode: %v", got)
		}
	}
	if s := ix.Stats(); s.Docs != 2 || s.Segments != 2 {
		t.Fatalf("Stats after re-encode = %+v", s)
	}
	// Remove m-b: gone everywhere; its segment is no longer referenced.
	if err := ix.Update(map[string][]Doc{"m-b": nil}); err != nil {
		t.Fatal(err)
	}
	if hits := mustSearch(t, other, Query{Text: "bravo"}); len(hits) != 0 {
		t.Fatalf("removed meeting still found: %v", keys(hits))
	}
	if hits := mustSearch(t, ix, Query{Limit: 10}); len(hits) != 1 {
		t.Fatalf("listing after removal: %v", keys(hits))
	}
	s := ix.Stats()
	if s.Docs != 1 || s.Segments != 1 {
		t.Fatalf("Stats after removal = %+v", s)
	}
	if files := segFiles(t, dir); len(files) != 1 {
		t.Fatalf("unreferenced files not deleted: %v", files)
	}
	// Doc meeting must match the key.
	if err := ix.Update(map[string][]Doc{"m-c": {win("m-x", "2026-01-01", 0, nil, "x")}}); err == nil {
		t.Fatal("mismatched meeting accepted")
	}
	// An empty update writes nothing.
	if err := ix.Update(nil); err != nil {
		t.Fatal(err)
	}
}

func TestFilters(t *testing.T) {
	dir := t.TempDir()
	if err := Rebuild(dir, sampleDocs()); err != nil {
		t.Fatal(err)
	}
	ix := mustOpen(t, dir)
	cases := []struct {
		name string
		q    Query
		want []string
	}{
		{"people", Query{Text: "pricing", People: []string{"ALICE"}}, []string{"2026-11-04-pricing@0/k2/|o1", "2026-11-04-pricing@0/k1/", "2026-11-10-roadmap@1/k1/"}},
		{"people lower label", Query{Text: "discount", People: []string{"Bob"}}, []string{"2026-11-04-pricing@1/k3/A1|span", "2026-11-04-pricing@1/k1/"}},
		{"meetings", Query{Text: "pricing", Meetings: []string{"2026-11-10-roadmap"}}, []string{"2026-11-10-roadmap@1/k1/"}},
		{"from", Query{Text: "q1 q2", From: "2026-11-05"}, []string{"2026-11-10-roadmap@1/k3/D1|span", "2026-11-10-roadmap@0/k1/"}},
		{"to", Query{Text: "migration", To: "2026-11-09"}, nil},
		{"range inclusive", Query{Text: "migration", From: "2026-11-10", To: "2026-11-10"}, []string{"2026-11-10-roadmap@1/k3/D1|span", "2026-11-10-roadmap@0/k1/"}},
		{"kinds", Query{Text: "discount", Kinds: []Kind{KindDelta, KindOutline}}, []string{"2026-11-04-pricing@1/k3/A1|span", "2026-11-04-pricing@0/k2/|o1"}},
		{"combined", Query{Text: "pricing", People: []string{"alice"}, Kinds: []Kind{KindWindow}, From: "2026-11-05"}, []string{"2026-11-10-roadmap@1/k1/"}},
		{"limit", Query{Text: "pricing", Limit: 1}, []string{"2026-11-04-pricing@0/k2/|o1"}},
	}
	for _, c := range cases {
		got := keys(mustSearch(t, ix, c.q))
		if len(got) == 0 {
			got = nil
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	// A filter must not change scores: stats are over all live docs.
	all := mustSearch(t, ix, Query{Text: "migration"})
	filtered := mustSearch(t, ix, Query{Text: "migration", Kinds: []Kind{KindWindow}})
	for _, h := range all {
		if h.Doc.Kind == KindWindow && h.Score != filtered[0].Score {
			t.Errorf("filter changed score: %v vs %v", h.Score, filtered[0].Score)
		}
	}
	for _, bad := range []Query{{Text: "x", From: "2026-1-1"}, {Text: "x", To: "yesterday"}, {Text: "x", Kinds: []Kind{9}}} {
		if _, err := ix.Search(bad); err == nil {
			t.Errorf("Search(%+v) accepted bad input", bad)
		}
	}
}

func TestQueryWithoutTermsListsByRecency(t *testing.T) {
	dir := t.TempDir()
	if err := Rebuild(dir, sampleDocs()); err != nil {
		t.Fatal(err)
	}
	ix := mustOpen(t, dir)
	want := []string{"2026-11-10-roadmap@1/k1/", "2026-11-04-pricing@0/k1/", "2026-11-04-pricing@0/k2/|o1"}
	for _, text := range []string{"", "the and of it", "  ...  "} {
		got := keys(mustSearch(t, ix, Query{Text: text, People: []string{"alice"}}))
		if !reflect.DeepEqual(got, want) {
			t.Errorf("text %q: got %v, want %v", text, got, want)
		}
	}
}

func TestRankingSignals(t *testing.T) {
	dir := t.TempDir()
	docs := []Doc{
		win("m1", "2026-01-01", 0, []string{"Ann"}, "budget review for the launch"),
		{Meeting: "m1", Date: "2026-01-01", Kind: KindDelta, StartMS: 0, EndMS: 1, Text: "budget review for the launch", Ref: "d"},
		{Meeting: "m1", Date: "2026-01-01", Kind: KindOutline, StartMS: 0, EndMS: 1, Text: "budget review for the launch", Ref: "o"},
		win("m2", "2026-01-01", 0, []string{"Ben"}, "launch budget review for the team"),
		win("m3", "2026-01-01", 0, []string{"Cat"}, "launch review budget for the team"),
		win("m4", "2026-01-01", 0, nil, "filler words only here"),
	}
	if err := Rebuild(dir, docs); err != nil {
		t.Fatal(err)
	}
	ix := mustOpen(t, dir)
	score := func(q Query, meeting string, kind Kind) float64 {
		for _, h := range mustSearch(t, ix, q) {
			if h.Doc.Meeting == meeting && h.Doc.Kind == kind {
				return h.Score
			}
		}
		t.Fatalf("no hit %s/%d for %+v", meeting, kind, q)
		return 0
	}
	q := Query{Text: "budget"}
	w := score(q, "m1", KindWindow)
	if d, o := score(q, "m1", KindDelta), score(q, "m1", KindOutline); math.Abs(d-2*w) > 1e-9 || math.Abs(o-1.5*w) > 1e-9 {
		t.Errorf("kind weights: window %v outline %v delta %v", w, o, d)
	}
	// BM25 by hand: N=6, df=5, dl=3 ("budget review launch"), avgdl over all docs.
	n, df := 6.0, 5.0
	total := 0.0
	for _, d := range docs {
		total += float64(len(Tokenize(d.Text)))
	}
	avgdl := total / n
	dl := float64(len(Tokenize(docs[0].Text)))
	idf := math.Log(1 + (n-df+0.5)/(df+0.5))
	want := idf * 1 * (bm25K1 + 1) / (1 + bm25K1*(1-bm25B+bm25B*dl/avgdl))
	if math.Abs(w-want) > 1e-12 {
		t.Errorf("BM25 = %v, want %v", w, want)
	}
	// Proximity: "budget review" adjacent in m1 and m2, not in m3.
	pq := Query{Text: "budget review", Kinds: []Kind{KindWindow}}
	if s1, s3 := score(pq, "m1", KindWindow), score(pq, "m3", KindWindow); s1 <= s3 {
		t.Errorf("proximity: adjacent %v <= apart %v", s1, s3)
	}
	if s2, s3 := score(pq, "m2", KindWindow), score(pq, "m3", KindWindow); s2 <= s3 {
		t.Errorf("proximity: adjacent %v <= apart %v", s2, s3)
	}
	// Order matters: "review budget" is adjacent only in m3.
	rq := Query{Text: "review budget", Kinds: []Kind{KindWindow}}
	if s2, s3 := score(rq, "m2", KindWindow), score(rq, "m3", KindWindow); s3 <= s2 {
		t.Errorf("ordered proximity: m3 %v <= m2 %v", s3, s2)
	}
	// Boost: a fixed bonus for docs of the boosted person, case-insensitive.
	base := score(Query{Text: "team"}, "m2", KindWindow)
	if got := score(Query{Text: "team", Boost: []string{"ben"}}, "m2", KindWindow); math.Abs(got-base-boostBonus) > 1e-12 {
		t.Errorf("boost: %v, want %v", got, base+boostBonus)
	}
	hits := mustSearch(t, ix, Query{Text: "team", Boost: []string{"CAT"}})
	if hits[0].Doc.Meeting != "m3" {
		t.Errorf("boosted doc not first: %v", keys(hits))
	}
	// Boost alone does not add docs without query terms.
	if got := keys(mustSearch(t, ix, Query{Text: "team", Boost: []string{"Ann"}})); len(got) != 2 {
		t.Errorf("boost added docs: %v", got)
	}
}

func TestDeterministicTies(t *testing.T) {
	dir := t.TempDir()
	// Same text everywhere: equal scores, so the tie-break order decides.
	var docs []Doc
	add := func(m, date string, start int64, k Kind, ref string) {
		docs = append(docs, Doc{Meeting: m, Date: date, Kind: k, StartMS: start, EndMS: start + 1, Text: "tie", Ref: ref})
	}
	add("b", "2026-02-01", 5, KindWindow, "")
	add("a", "2026-02-01", 5, KindWindow, "")
	add("a", "2026-02-01", 1, KindWindow, "")
	add("c", "2026-03-01", 9, KindWindow, "")
	add("a", "2026-02-01", 1, KindWindow, "z")
	add("a", "2026-02-01", 1, KindWindow, "y")
	add("d", "2025-12-31", 0, KindWindow, "")
	if err := Rebuild(dir, docs); err != nil {
		t.Fatal(err)
	}
	render := func(hits []Hit) []string {
		out := make([]string, len(hits))
		for i, h := range hits {
			out[i] = fmt.Sprintf("%s@%d/%s", h.Doc.Meeting, h.Doc.StartMS, h.Doc.Ref)
		}
		return out
	}
	want := []string{"c@9/", "a@1/", "a@1/y", "a@1/z", "a@5/", "b@5/", "d@0/"}
	var first []Hit
	for i := 0; i < 5; i++ {
		ix := mustOpen(t, dir)
		hits := mustSearch(t, ix, Query{Text: "tie"})
		if !reflect.DeepEqual(render(hits), want) {
			t.Fatalf("tie order %v, want %v", render(hits), want)
		}
		if i == 0 {
			first = hits
		} else if !reflect.DeepEqual(hits, first) {
			t.Fatal("same query gave different hits")
		}
		// A small limit keeps the same prefix.
		if got := render(mustSearch(t, ix, Query{Text: "tie", Limit: 3})); !reflect.DeepEqual(got, want[:3]) {
			t.Fatalf("limit 3: %v", got)
		}
	}
	// Input order does not matter.
	rev := append([]Doc(nil), docs...)
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	dir2 := t.TempDir()
	if err := Rebuild(dir2, rev); err != nil {
		t.Fatal(err)
	}
	if got := mustSearch(t, mustOpen(t, dir2), Query{Text: "tie"}); !reflect.DeepEqual(got, first) {
		t.Fatalf("input order changed hits: %v", render(got))
	}
}

// testQueries exercises terms, phrases, filters, boosts and listing.
func testQueries() []Query {
	return []Query{
		{Text: "pricing discount"},
		{Text: "discount pricing enterprise", Limit: 50},
		{Text: "roadmap migration q2"},
		{Text: "alpha"},
		{Text: "kickoff", People: []string{"alice"}},
		{Text: "budget review", Boost: []string{"Bob"}},
		{Text: "budget", Kinds: []Kind{KindDelta}},
		{Text: "plan", From: "2026-01-03", To: "2026-01-20"},
		{Text: "", People: []string{"carol"}, Limit: 100},
		{Text: "the", Meetings: []string{"m-3", "m-7"}, Limit: 100},
		{Text: "会议 预算"},
	}
}

func meetingDocs(m, date, word string, n int) []Doc {
	people := [][]string{{"Alice"}, {"Bob", "carol"}, {"Carol"}, nil}
	var docs []Doc
	for i := 0; i < n; i++ {
		docs = append(docs, win(m, date, i, people[i%len(people)],
			fmt.Sprintf("%s kickoff budget review plan %d pricing discount enterprise roadmap migration q2 会议预算 %s", word, i, strings.Repeat("filler ", i%5))))
	}
	docs = append(docs, Doc{Meeting: m, Date: date, Kind: KindDelta, StartMS: 1000, EndMS: 2000, People: []string{"Bob"}, Text: "action budget review " + word, Ref: "A-" + m})
	docs = append(docs, Doc{Meeting: m, Date: date, Kind: KindOutline, StartMS: 0, EndMS: 5000, Text: "topic pricing plan " + word, Ref: "|" + m})
	return docs
}

func runQueries(t *testing.T, dir string) [][]Hit {
	t.Helper()
	ix := mustOpen(t, dir)
	defer ix.Close()
	var out [][]Hit
	for _, q := range testQueries() {
		out = append(out, mustSearch(t, ix, q))
	}
	return out
}

func TestCompactPreservesResults(t *testing.T) {
	dir := t.TempDir()
	ix := mustOpen(t, dir)
	live := map[string][]Doc{}
	update := func(u map[string][]Doc) {
		t.Helper()
		if err := ix.Update(u); err != nil {
			t.Fatal(err)
		}
		for m, d := range u {
			if len(d) == 0 {
				delete(live, m)
			} else {
				live[m] = d
			}
		}
	}
	for i := 0; i < 6; i++ {
		u := map[string][]Doc{}
		for j := 0; j < 3; j++ {
			m := fmt.Sprintf("m-%d", i*3+j)
			u[m] = meetingDocs(m, fmt.Sprintf("2026-01-%02d", i*3+j+1), "alpha", 3+j)
		}
		update(u)
	}
	update(map[string][]Doc{"m-4": meetingDocs("m-4", "2026-01-05", "omega", 2), "m-7": nil, "m-11": meetingDocs("m-11", "2026-01-12", "alpha", 6)})
	update(map[string][]Doc{"m-0": nil})
	if s := ix.Stats(); s.Segments < 3 {
		t.Fatalf("want several segments before compaction, got %+v", s)
	}
	before := runQueries(t, dir)
	if len(before[0]) == 0 || len(before[8]) == 0 {
		t.Fatal("test queries found nothing")
	}
	if err := ix.Compact(); err != nil {
		t.Fatal(err)
	}
	s := ix.Stats()
	if s.Segments != 1 || len(segFiles(t, dir)) != 1 {
		t.Fatalf("after Compact: %+v, files %v", s, segFiles(t, dir))
	}
	after := runQueries(t, dir)
	if !reflect.DeepEqual(before, after) {
		for i := range before {
			if !reflect.DeepEqual(before[i], after[i]) {
				t.Errorf("query %d changed:\n before %v\n after  %v", i, keys(before[i]), keys(after[i]))
			}
		}
	}
	// A Rebuild from the live docs gives the same results too.
	var all []Doc
	for _, d := range live {
		all = append(all, d...)
	}
	dir2 := t.TempDir()
	if err := Rebuild(dir2, all); err != nil {
		t.Fatal(err)
	}
	if rebuilt := runQueries(t, dir2); !reflect.DeepEqual(before, rebuilt) {
		t.Error("Rebuild results differ from the multi-segment index")
	}
	// Compacting a compact index is a no-op.
	if err := ix.Compact(); err != nil {
		t.Fatal(err)
	}
	if files := segFiles(t, dir); len(files) != 1 {
		t.Fatalf("second Compact: %v", files)
	}
}

func TestUpdateMergesWhenTooManySegments(t *testing.T) {
	dir := t.TempDir()
	ix := mustOpen(t, dir)
	var all []Doc
	for i := 0; i < 12; i++ {
		m := fmt.Sprintf("m-%d", i)
		docs := meetingDocs(m, fmt.Sprintf("2026-01-%02d", i+1), "alpha", 3)
		all = append(all, docs...)
		if err := ix.Update(map[string][]Doc{m: docs}); err != nil {
			t.Fatal(err)
		}
		if s := ix.Stats(); s.Segments > maxSegments || len(segFiles(t, dir)) != s.Segments {
			t.Fatalf("after update %d: %+v, files %v", i, s, segFiles(t, dir))
		}
	}
	dir2 := t.TempDir()
	if err := Rebuild(dir2, all); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(runQueries(t, dir), runQueries(t, dir2)) {
		t.Error("merged index differs from Rebuild")
	}
}

func TestCrashSafety(t *testing.T) {
	for _, stage := range []string{"segment", "manifest"} {
		t.Run(stage, func(t *testing.T) {
			dir := t.TempDir()
			ix := mustOpen(t, dir)
			if err := ix.Update(map[string][]Doc{"m-1": meetingDocs("m-1", "2026-01-01", "alpha", 3)}); err != nil {
				t.Fatal(err)
			}
			before := runQueries(t, dir)
			crash := errors.New("crash")
			ix.hook = func(s string) error {
				if s == stage {
					return crash
				}
				return nil
			}
			err := ix.Update(map[string][]Doc{"m-1": meetingDocs("m-1", "2026-01-01", "omega", 2), "m-2": meetingDocs("m-2", "2026-01-02", "alpha", 2)})
			if !errors.Is(err, crash) {
				t.Fatalf("Update error = %v, want crash", err)
			}
			// The failed write left files behind, but readers serve the old state.
			if files := segFiles(t, dir); len(files) < 2 {
				t.Fatalf("expected leftover files, got %v", files)
			}
			if after := runQueries(t, dir); !reflect.DeepEqual(before, after) {
				t.Fatal("old state not served after crash")
			}
			if after := mustSearch(t, ix, Query{Text: "omega"}); len(after) != 0 {
				t.Fatal("crashed update visible in the open index")
			}
			// The next successful write deletes the leftovers.
			ix.hook = nil
			if err := ix.Update(map[string][]Doc{"m-2": meetingDocs("m-2", "2026-01-02", "alpha", 2)}); err != nil {
				t.Fatal(err)
			}
			if files := segFiles(t, dir); len(files) != 2 {
				t.Fatalf("leftovers not deleted: %v", files)
			}
		})
	}
}

func TestConcurrentReadersSeeOldOrNew(t *testing.T) {
	dir := t.TempDir()
	ix := mustOpen(t, dir)
	version := func(v int) map[string][]Doc {
		var docs []Doc
		for i := 0; i < 3; i++ {
			docs = append(docs, Doc{Kind: KindDelta, StartMS: int64(i), Date: "2026-01-01", Text: "marker item", Ref: fmt.Sprint(v)})
		}
		return map[string][]Doc{"m": docs, fmt.Sprintf("x-%d", v%10): meetingDocs(fmt.Sprintf("x-%d", v%10), "2026-01-02", "alpha", 2)}
	}
	if err := ix.Update(version(0)); err != nil {
		t.Fatal(err)
	}
	var stop atomic.Bool
	var wg sync.WaitGroup
	var reads atomic.Int64
	errc := make(chan error, 8)
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func(fresh bool) {
			defer wg.Done()
			shared, err := Open(dir)
			if err != nil {
				errc <- err
				return
			}
			defer shared.Close()
			for !stop.Load() {
				rd := shared
				if fresh {
					if rd, err = Open(dir); err != nil {
						errc <- err
						return
					}
				}
				hits, err := rd.Search(Query{Text: "marker"})
				if fresh {
					rd.Close()
				}
				if err != nil {
					errc <- err
					return
				}
				if len(hits) != 3 || hits[0].Doc.Ref != hits[1].Doc.Ref || hits[1].Doc.Ref != hits[2].Doc.Ref {
					errc <- fmt.Errorf("mixed state: %v", keys(hits))
					return
				}
				reads.Add(1)
			}
		}(r%2 == 0)
	}
	for v := 1; v <= 30; v++ {
		if err := ix.Update(version(v)); err != nil {
			t.Fatal(err)
		}
	}
	stop.Store(true)
	wg.Wait()
	close(errc)
	for err := range errc {
		t.Fatal(err)
	}
	if reads.Load() == 0 {
		t.Fatal("readers did not run")
	}
}

func TestCorruption(t *testing.T) {
	dir := t.TempDir()
	if err := Rebuild(dir, sampleDocs()); err != nil {
		t.Fatal(err)
	}
	seg := filepath.Join(dir, segFiles(t, dir)[0])
	orig, err := os.ReadFile(seg)
	if err != nil {
		t.Fatal(err)
	}
	for _, off := range []int{3, 50, headerSize + 10, len(orig) / 2, len(orig) - 3} {
		bad := append([]byte(nil), orig...)
		bad[off] ^= 0x5a
		if err := os.WriteFile(seg, bad, 0o600); err != nil {
			t.Fatal(err)
		}
		ix, err := Open(dir)
		if err == nil {
			// Postings and text are checked when read; a flip there may only
			// change bytes inside a varint, so just require no panic.
			ix.Search(Query{Text: "pricing discount q1 migration"})
			ix.Search(Query{Limit: 100})
			ix.Close()
		} else if !errors.Is(err, ErrCorrupt) {
			t.Errorf("flip at %d: error %v is not ErrCorrupt", off, err)
		}
	}
	if err := os.WriteFile(seg, orig[:len(orig)-7], 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); !errors.Is(err, ErrCorrupt) {
		t.Errorf("truncated segment: %v", err)
	}
	// A damaged manifest fails Open; Rebuild repairs the index.
	if err := os.WriteFile(filepath.Join(dir, manifestName), []byte("mcseek-manifest 1\ngen 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); !errors.Is(err, ErrCorrupt) {
		t.Errorf("damaged manifest: %v", err)
	}
	if err := Rebuild(dir, sampleDocs()); err != nil {
		t.Fatal(err)
	}
	if hits := mustSearch(t, mustOpen(t, dir), Query{Text: "pricing"}); len(hits) == 0 {
		t.Error("Rebuild did not repair the index")
	}
}

func TestDocValidation(t *testing.T) {
	dir := t.TempDir()
	bad := [][]Doc{
		{{Meeting: "", Kind: KindWindow, Text: "x"}},
		{{Meeting: "m", Kind: 0, Text: "x"}},
		{{Meeting: "m", Kind: KindWindow, Date: "2026/01/01", Text: "x"}},
		{{Meeting: "m\nx", Kind: KindWindow, Text: "x"}},
	}
	for _, docs := range bad {
		if err := Rebuild(dir, docs); err == nil {
			t.Errorf("Rebuild accepted %+v", docs)
		}
	}
}
