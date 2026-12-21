package export

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/doluz/meeting-codec/format"
)

var update = flag.Bool("update", false, "rewrite golden files in testdata")

// loadInput reads the fixed input in testdata/input. Root is a fresh temp
// folder, so every test has its own ledger.
func loadInput(t *testing.T) *Input {
	t.Helper()
	dir := filepath.Join("testdata", "input")
	read := func(rel ...string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(append([]string{dir}, rel...)...))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	in := &Input{Root: t.TempDir(), Keyframe: string(read("KEYFRAME.md"))}
	var err error
	if in.People, err = format.DecodePeople(read("people.tsv")); err != nil {
		t.Fatal(err)
	}
	if in.Edges, err = format.DecodeEdges(read("graph", "edges.tsv")); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "meetings"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		id := e.Name()
		var m Meeting
		if err := json.Unmarshal(read("meetings", id, "meta.json"), &m.Meta); err != nil {
			t.Fatal(err)
		}
		if m.Outline, err = format.DecodeOutline(read("meetings", id, "outline.tsv")); err != nil {
			t.Fatal(err)
		}
		if m.Deltas, err = format.DecodeDelta(read("meetings", id, "delta.tsv")); err != nil {
			t.Fatal(err)
		}
		m.Transcript = string(read("meetings", id, "transcript.md"))
		in.Meetings = append(in.Meetings, m)
	}
	return in
}

// allDeltas lists every delta row of the input.
func allDeltas(in *Input) []format.DeltaRow {
	var out []format.DeltaRow
	for _, m := range in.Meetings {
		out = append(out, m.Deltas...)
	}
	return out
}

type recorded struct {
	Method string
	Path   string
	Header http.Header
	Body   []byte
}

// recorder keeps every request a fake API received.
type recorder struct {
	mu   sync.Mutex
	reqs []recorded
}

func (r *recorder) add(req *http.Request) recorded {
	body, _ := io.ReadAll(req.Body)
	req.Body = io.NopCloser(bytes.NewReader(body))
	rec := recorded{Method: req.Method, Path: req.URL.Path, Header: req.Header.Clone(), Body: body}
	r.mu.Lock()
	r.reqs = append(r.reqs, rec)
	r.mu.Unlock()
	return rec
}

func (r *recorder) take() []recorded {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.reqs
	r.reqs = nil
	return out
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// deny answers 401 and echoes the credential, so tests can check that the
// export never repeats a key in its errors.
func deny(w http.ResponseWriter, got string) {
	writeJSON(w, http.StatusUnauthorized, map[string]string{"detail": "invalid credentials: " + got})
}

func countMethod(reqs []recorded, method, pathPrefix string) int {
	n := 0
	for _, r := range reqs {
		if r.Method == method && strings.HasPrefix(r.Path, pathPrefix) {
			n++
		}
	}
	return n
}

// scenario drives one remote target through the shared contract: first
// export, idempotent re-export, one changed item, one removed item, dry run
// and a refused key.
type scenario struct {
	target     string
	key        string
	opts       map[string]string
	newAPI     func(key string) (http.Handler, *recorder)
	authHeader string
	authValue  string
	// wantCreated is the number of items of the first export.
	wantCreated func(in *Input) int
	first       func(t *testing.T, in *Input, reqs []recorded)
	change      func(in *Input)
	afterChange func(t *testing.T, reqs []recorded)
	remove      func(in *Input)
	afterRemove func(t *testing.T, reqs []recorded)
	// extra runs more target-specific steps on the same server and input.
	extra func(t *testing.T, tg Target, in *Input, opt Options, rec *recorder)
}

func runScenario(t *testing.T, sc scenario) {
	ctx := context.Background()
	api, rec := sc.newAPI(sc.key)
	srv := httptest.NewServer(api)
	defer srv.Close()
	tg, err := New(sc.target)
	if err != nil {
		t.Fatal(err)
	}
	in := loadInput(t)
	opt := Options{Endpoint: srv.URL, APIKey: sc.key, Target: sc.opts, HTTP: srv.Client()}
	want := sc.wantCreated(in)

	t.Run("first export", func(t *testing.T) {
		rep, err := tg.Export(ctx, in, opt)
		if err != nil {
			t.Fatal(err)
		}
		if rep.Target != sc.target || rep.Created != want || rep.Updated != 0 || rep.Deleted != 0 || rep.Skipped != 0 {
			t.Fatalf("report %+v, want %d created", *rep, want)
		}
		reqs := rec.take()
		if len(reqs) == 0 {
			t.Fatal("no requests")
		}
		for _, r := range reqs {
			if got := r.Header.Get(sc.authHeader); got != sc.authValue {
				t.Errorf("%s %s: %s = %q, want %q", r.Method, r.Path, sc.authHeader, got, sc.authValue)
			}
		}
		sc.first(t, in, reqs)
		checkLedgerFile(t, in.Root, sc.target)
	})

	t.Run("re-export sends nothing", func(t *testing.T) {
		before, _ := os.ReadFile(ledgerPath(in.Root, sc.target))
		rep, err := tg.Export(ctx, in, opt)
		if err != nil {
			t.Fatal(err)
		}
		if reqs := rec.take(); len(reqs) != 0 {
			t.Fatalf("re-export sent %d requests, first %s %s", len(reqs), reqs[0].Method, reqs[0].Path)
		}
		if rep.Skipped != want || rep.Created+rep.Updated+rep.Deleted != 0 {
			t.Fatalf("report %+v, want %d skipped", *rep, want)
		}
		after, _ := os.ReadFile(ledgerPath(in.Root, sc.target))
		if !bytes.Equal(before, after) {
			t.Fatal("ledger changed on an unchanged re-export")
		}
	})

	t.Run("changed item is one update", func(t *testing.T) {
		sc.change(in)
		rep, err := tg.Export(ctx, in, opt)
		if err != nil {
			t.Fatal(err)
		}
		if rep.Updated != 1 || rep.Created != 0 || rep.Deleted != 0 {
			t.Fatalf("report %+v, want exactly 1 update", *rep)
		}
		sc.afterChange(t, rec.take())
	})

	t.Run("removed item is one delete", func(t *testing.T) {
		sc.remove(in)
		rep, err := tg.Export(ctx, in, opt)
		if err != nil {
			t.Fatal(err)
		}
		if rep.Deleted != 1 || rep.Created != 0 || rep.Updated != 0 {
			t.Fatalf("report %+v, want exactly 1 delete", *rep)
		}
		sc.afterRemove(t, rec.take())
		if reqs := rec.take(); len(reqs) != 0 {
			t.Fatalf("unexpected requests %v", reqs)
		}
		rep, err = tg.Export(ctx, in, opt)
		if err != nil || rep.Created+rep.Updated+rep.Deleted != 0 || len(rec.take()) != 0 {
			t.Fatalf("export after delete not idempotent: %+v %v", rep, err)
		}
	})

	if sc.extra != nil {
		t.Run("extra", func(t *testing.T) { sc.extra(t, tg, in, opt, rec) })
	}

	t.Run("dry run sends nothing", func(t *testing.T) {
		fresh := loadInput(t)
		dry := opt
		dry.DryRun = true
		rep, err := tg.Export(ctx, fresh, dry)
		if err != nil {
			t.Fatal(err)
		}
		if reqs := rec.take(); len(reqs) != 0 {
			t.Fatalf("dry run sent %d requests", len(reqs))
		}
		if rep.Created != sc.wantCreated(fresh) {
			t.Fatalf("dry run report %+v, want %d creates", *rep, sc.wantCreated(fresh))
		}
		if _, err := os.Stat(ledgerPath(fresh.Root, sc.target)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("dry run wrote a ledger: %v", err)
		}
	})

	t.Run("refused key is an auth error", func(t *testing.T) {
		fresh := loadInput(t)
		bad := opt
		bad.APIKey = "wrong-secret-key-123"
		_, err := tg.Export(ctx, fresh, bad)
		rec.take()
		if err == nil {
			t.Fatal("no error for a refused key")
		}
		if !errors.Is(err, ErrAuth) || !strings.Contains(err.Error(), "authentication failed") {
			t.Fatalf("error %q is not a clear auth error", err)
		}
		if strings.Contains(err.Error(), bad.APIKey) {
			t.Fatalf("error leaks the API key: %q", err)
		}
	})
}

func checkLedgerFile(t *testing.T, root, target string) {
	t.Helper()
	path := ledgerPath(root, target)
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	posix := runtime.GOOS != "windows" // Windows has no POSIX modes
	if posix && st.Mode().Perm() != 0o600 {
		t.Errorf("ledger mode %v, want 0600", st.Mode().Perm())
	}
	dst, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if posix && dst.Mode().Perm() != 0o700 {
		t.Errorf("exports folder mode %v, want 0700", dst.Mode().Perm())
	}
	data, _ := os.ReadFile(path)
	if !strings.HasPrefix(string(data), "key\thash\tremote_id\n") {
		t.Errorf("ledger header: %q", strings.SplitN(string(data), "\n", 2)[0])
	}
	rows, err := format.ReadTSV(data, LedgerHeader)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r[0] == "" || r[1] == "" && !strings.HasPrefix(r[0], zepNodePrefix) {
			t.Errorf("ledger row without key or hash: %q", r)
		}
	}
}

func TestNewAndNames(t *testing.T) {
	for _, n := range []string{"mem0", "zep", "letta", "cognee", "obsidian"} {
		tg, err := New(n)
		if err != nil || tg.Name() != n {
			t.Fatalf("New(%q) = %v, %v", n, tg, err)
		}
	}
	tg, err := New(" Markdown ")
	if err != nil || tg.Name() != "obsidian" {
		t.Fatalf("New(markdown) = %v, %v", tg, err)
	}
	if _, err := New("notion"); err == nil {
		t.Fatal("unknown target accepted")
	}
	env := map[string]string{}
	for _, i := range Names() {
		env[i.Name] = i.EnvVar
		if i.Description == "" {
			t.Errorf("%s has no description", i.Name)
		}
	}
	want := map[string]string{"mem0": "MEM0_API_KEY", "zep": "ZEP_API_KEY", "letta": "LETTA_API_KEY", "cognee": "COGNEE_API_KEY", "obsidian": ""}
	for k, v := range want {
		if got, ok := env[k]; !ok || got != v {
			t.Errorf("Names()[%s].EnvVar = %q, want %q", k, got, v)
		}
	}
}

func TestLedgerRoundTripAndScope(t *testing.T) {
	root := t.TempDir()
	l, err := openLedger(root, "mem0")
	if err != nil {
		t.Fatal(err)
	}
	if err := l.checkScope("mem0", "user_id=a"); err != nil {
		t.Fatal(err)
	}
	l.put("delta:m1:A1", "h1", "id\twith tab")
	if err := l.save(); err != nil {
		t.Fatal(err)
	}
	l2, err := openLedger(root, "mem0")
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := l2.get("delta:m1:A1"); !ok || r.Hash != "h1" || r.RemoteID != "id\twith tab" {
		t.Fatalf("round trip: %+v %v", r, ok)
	}
	if err := l2.checkScope("mem0", "user_id=b"); err == nil || !strings.Contains(err.Error(), "user_id=a") {
		t.Fatalf("scope change not refused: %v", err)
	}
	// No change, no write.
	st1, _ := os.Stat(ledgerPath(root, "mem0"))
	if err := l2.save(); err != nil {
		t.Fatal(err)
	}
	st2, _ := os.Stat(ledgerPath(root, "mem0"))
	if !st1.ModTime().Equal(st2.ModTime()) {
		t.Fatal("unchanged ledger rewritten")
	}
	entries, _ := os.ReadDir(filepath.Dir(ledgerPath(root, "mem0")))
	if len(entries) != 1 {
		t.Fatalf("temp files left behind: %v", entries)
	}
}

func TestTranscriptWindows(t *testing.T) {
	in := loadInput(t)
	m := &in.Meetings[0]
	ws := transcriptWindows(m, 120)
	if len(ws) < 2 {
		t.Fatalf("want several windows, got %d", len(ws))
	}
	var joined []string
	for i, w := range ws {
		if w.Key != "transcript:2026-01-05-weekly:"+string(rune('1'+i)) || w.N != i+1 || w.Of != len(ws) {
			t.Errorf("window %d: key %q n %d of %d", i, w.Key, w.N, w.Of)
		}
		if w.Hash != format.HashText(w.Text) {
			t.Errorf("window %d hash", i)
		}
		if i > 0 && w.Span.StartMS != ws[i-1].Span.EndMS {
			t.Errorf("window %d starts at %d, previous ends at %d", i, w.Span.StartMS, ws[i-1].Span.EndMS)
		}
		joined = append(joined, w.Text)
	}
	if ws[0].Span.StartMS != 0 || ws[len(ws)-1].Span.EndMS != m.Meta.DurationMS {
		t.Errorf("windows span %v..%v, want the whole meeting", ws[0].Span, ws[len(ws)-1].Span)
	}
	if got := strings.Join(joined, "\n"); got != strings.TrimSpace(m.Transcript) {
		t.Errorf("windows lose text:\n%s", got)
	}
	// Without clock times every window cites the whole meeting.
	plain := &Meeting{Meta: m.Meta, Transcript: strings.Repeat("words and more words\n", 20)}
	for _, w := range transcriptWindows(plain, 100) {
		if w.Span != meetingSpan(plain) {
			t.Errorf("untimed window span %v", w.Span)
		}
	}
}

func TestFitWithSuffixKeepsCitation(t *testing.T) {
	suffix := " [m@1:0:00-0:05 #0123456789abcdef]"
	got := fitWithSuffix(strings.Repeat("é", 300), suffix, 250)
	if len(got) > 250 || !strings.HasSuffix(got, suffix) || !strings.Contains(got, "...") {
		t.Fatalf("fit: %d bytes %q", len(got), got)
	}
}
