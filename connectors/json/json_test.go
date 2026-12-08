package json

import (
	"context"
	stdjson "encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/doluz/meeting-codec/connectors/internal/core"
)

func TestFolder(t *testing.T) {
	c, err := New(core.Config{Extra: map[string]string{"path": filepath.Join("testdata", "files"), "name": "acme-bot"}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	refs, err := c.List(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range refs {
		got = append(got, r.SourceID+"@"+r.SourceRev)
	}
	// Newest first; no start time sorts last; hidden folders are skipped.
	if len(refs) != 4 || refs[0].SourceID != "f-4" || refs[1].SourceID != "f-2" || refs[2].SourceID != "f-1" || refs[3].SourceID != "f-3" {
		t.Fatalf("refs %v", got)
	}
	if refs[1].SourceRev != "r7" || !strings.HasPrefix(refs[0].SourceRev, "h") {
		t.Errorf("revs %v", got)
	}
	since, _ := time.Parse(time.RFC3339, "2026-12-01T00:00:00Z")
	recent, _ := c.List(ctx, since)
	if len(recent) != 3 { // f-4, f-2, and f-3 (no start time)
		t.Errorf("since: %d refs", len(recent))
	}

	tr, err := c.Fetch(ctx, refs[2])
	if err != nil {
		t.Fatal(err)
	}
	if tr.Source != "acme-bot" || c.Name() != "acme-bot" || tr.SourceRev != refs[2].SourceRev {
		t.Errorf("source %q rev %q", tr.Source, tr.SourceRev)
	}
	if len(tr.Utterances) != 2 || tr.Utterances[0].Speaker != "Ben" || tr.Utterances[1].EndMS != 3000 {
		t.Errorf("utterances %+v", tr.Utterances)
	}
	var whole map[string]any
	if err := stdjson.Unmarshal(tr.Payload, &whole); err != nil || whole["source_id"] != "f-1" {
		t.Errorf("payload without a payload field should be the object: %s", tr.Payload)
	}
	tr4, _ := c.Fetch(ctx, refs[0])
	if string(tr4.Payload) != `{"vendor":"x"}` {
		t.Errorf("payload field: %s", tr4.Payload)
	}
	tr3, _ := c.Fetch(ctx, refs[3])
	if tr3 == nil || tr3.Utterances == nil {
		t.Errorf("empty utterances should be an empty slice")
	}
}

func TestSingleFileAndErrors(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.json")
	os.WriteFile(bad, []byte(`{"meetings":[{"title":"no id"}]}`), 0o600)
	c, _ := New(core.Config{Extra: map[string]string{"path": bad}})
	if _, err := c.List(context.Background(), time.Time{}); err == nil || !strings.Contains(err.Error(), "no source_id") {
		t.Errorf("missing source_id: %v", err)
	}
	next := filepath.Join(dir, "next.json")
	os.WriteFile(next, []byte(`{"meetings":[],"next":"/page2"}`), 0o600)
	c, _ = New(core.Config{Extra: map[string]string{"path": next}})
	if _, err := c.List(context.Background(), time.Time{}); err == nil {
		t.Errorf("next link in a file should be an error")
	}
	for _, extra := range []map[string]string{
		{},
		{"url": "ftp://x"},
		{"url": "https://x.test/feed", "path": "a.json"},
	} {
		if _, err := New(core.Config{Extra: extra}); err == nil {
			t.Errorf("New(%v) succeeded", extra)
		}
	}
	c, _ = New(core.Config{Extra: map[string]string{"path": filepath.Join(dir, "missing.json")}})
	if _, err := c.Fetch(context.Background(), core.Ref{SourceID: "x"}); err == nil {
		t.Errorf("fetch from a missing file succeeded")
	}
}

// A feed whose next link points at another host is refused, and the other
// host never sees the user's key.
func TestNextLinkToOtherHostRefused(t *testing.T) {
	const key = "sk-live-abc123"
	var otherHit, leaked bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherHit = true
		leaked = leaked || r.Header.Get("Authorization") != ""
		io.WriteString(w, `{"meetings":[]}`)
	}))
	defer other.Close()
	home := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"meetings":[],"next":"`+other.URL+`/steal"}`)
	}))
	defer home.Close()
	c, err := New(core.Config{APIKey: key, Extra: map[string]string{"url": home.URL + "/feed"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.List(context.Background(), time.Time{})
	if err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("err %v, want a refusal", err)
	}
	if otherHit || leaked {
		t.Fatalf("other host contacted (hit=%v, key sent=%v)", otherHit, leaked)
	}
}
