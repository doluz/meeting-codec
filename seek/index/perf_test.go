package index

import (
	"os"
	"runtime"
	"sort"
	"sync"
	"testing"
	"time"
)

const perfP99Limit = 100 * time.Millisecond

func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	i := int(float64(len(sorted))*p+0.999999) - 1
	return sorted[max(0, min(i, len(sorted)-1))]
}

// coldSearch opens the index, runs one query and closes it, like one CLI run.
func coldSearch(dir string, q Query) ([]Hit, time.Duration, error) {
	start := time.Now()
	ix, err := Open(dir)
	if err != nil {
		return nil, 0, err
	}
	hits, err := ix.Search(q)
	ix.Close()
	return hits, time.Since(start), err
}

// TestPerf500 builds the 500-meeting synthetic corpus and checks that a cold
// Open + Search stays under 100 ms at p99 over 200 varied queries.
func TestPerf500(t *testing.T) {
	if testing.Short() {
		t.Skip("perf test skipped in -short mode")
	}
	const meetings = 500
	c := newCorpus(meetings, 1)
	start := time.Now()
	var docs []Doc
	for i := 0; i < meetings; i++ {
		docs = append(docs, c.meeting(i)...)
	}
	genTime := time.Since(start)
	nDocs := len(docs)

	dir := t.TempDir()
	start = time.Now()
	if err := Rebuild(dir, docs); err != nil {
		t.Fatal(err)
	}
	buildTime := time.Since(start)
	docs = nil
	runtime.GC()

	ix := mustOpen(t, dir)
	st := ix.Stats()
	ix.Close()
	if st.Docs != nDocs {
		t.Fatalf("Stats.Docs = %d, want %d", st.Docs, nDocs)
	}

	queries := c.queries(200)
	durs := make([]time.Duration, 0, len(queries))
	byKind := map[string]time.Duration{}
	for _, bq := range queries {
		hits, d, err := coldSearch(dir, bq.q)
		if err != nil {
			t.Fatalf("query %+v: %v", bq.q, err)
		}
		durs = append(durs, d)
		byKind[bq.kind] = max(byKind[bq.kind], d)
		if bq.kind == "rare" {
			found := map[string]bool{}
			for _, h := range hits {
				found[h.Doc.Meeting] = true
			}
			for _, m := range bq.homes {
				if !found[c.meetingID(m)] {
					t.Errorf("rare query %q missed meeting %s", bq.q.Text, c.meetingID(m))
				}
			}
		}
		if bq.kind == "head" && len(hits) != defaultLimit {
			t.Errorf("head query %q returned %d hits", bq.q.Text, len(hits))
		}
	}
	sort.Slice(durs, func(i, j int) bool { return durs[i] < durs[j] })
	p50, p99 := percentile(durs, 0.50), percentile(durs, 0.99)
	t.Logf("corpus: %d meetings, %d docs, generated in %v", meetings, nDocs, genTime.Round(time.Millisecond))
	t.Logf("build (Rebuild): %v; on disk: %d bytes (%.1f MiB) in %d segment(s)", buildTime.Round(time.Millisecond), st.Bytes, float64(st.Bytes)/(1<<20), st.Segments)
	t.Logf("cold Open+Search over %d queries: p50 %v, p99 %v, max %v", len(durs), p50.Round(10*time.Microsecond), p99.Round(10*time.Microsecond), durs[len(durs)-1].Round(10*time.Microsecond))
	kinds := make([]string, 0, len(byKind))
	for k := range byKind {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	for _, k := range kinds {
		t.Logf("  max %-17s %v", k, byKind[k].Round(10*time.Microsecond))
	}
	if p99 > perfP99Limit {
		t.Errorf("p99 cold search %v exceeds %v", p99, perfP99Limit)
	}
}

// bench5000 holds the 5,000-meeting index, built once per test process.
var bench5000 struct {
	once  sync.Once
	dir   string
	err   error
	stats Stats
	build time.Duration
}

func TestMain(m *testing.M) {
	code := m.Run()
	if bench5000.dir != "" {
		os.RemoveAll(bench5000.dir)
	}
	os.Exit(code)
}

// BenchmarkSearch5000 measures a cold Open + Search over 5,000 meetings
// (about 390,000 docs). The index is built with Updates of 500 meetings, so
// it exercises several segments and the automatic merge. Run it with
//
//	go test -run '^$' -bench Search5000 -benchtime 200x ./seek/index/
func BenchmarkSearch5000(b *testing.B) {
	const meetings = 5000
	c := newCorpus(meetings, 1)
	bench5000.once.Do(func() {
		dir, err := os.MkdirTemp("", "seek-bench-5000-")
		if err != nil {
			bench5000.err = err
			return
		}
		bench5000.dir = dir
		ix, err := Open(dir)
		if err != nil {
			bench5000.err = err
			return
		}
		defer ix.Close()
		start := time.Now()
		for batch := 0; batch < meetings; batch += 500 {
			u := map[string][]Doc{}
			for i := batch; i < batch+500; i++ {
				u[c.meetingID(i)] = c.meeting(i)
			}
			if err := ix.Update(u); err != nil {
				bench5000.err = err
				return
			}
		}
		bench5000.build = time.Since(start)
		bench5000.stats = ix.Stats()
		runtime.GC()
	})
	if bench5000.err != nil {
		b.Fatal(bench5000.err)
	}
	queries := c.queries(200)
	durs := make([]time.Duration, 0, b.N)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, d, err := coldSearch(bench5000.dir, queries[i%len(queries)].q)
		if err != nil {
			b.Fatal(err)
		}
		durs = append(durs, d)
	}
	b.StopTimer()
	sort.Slice(durs, func(i, j int) bool { return durs[i] < durs[j] })
	b.ReportMetric(float64(percentile(durs, 0.50).Microseconds())/1000, "p50-ms")
	b.ReportMetric(float64(percentile(durs, 0.99).Microseconds())/1000, "p99-ms")
	if b.N >= 100 {
		s := bench5000.stats
		b.Logf("5,000 meetings: %d docs, %d segment(s), %.1f MiB on disk, build with 10 Updates %v",
			s.Docs, s.Segments, float64(s.Bytes)/(1<<20), bench5000.build.Round(time.Millisecond))
	}
}
