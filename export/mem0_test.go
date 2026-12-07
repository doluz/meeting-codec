package export

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// mem0API mimics the Mem0 platform endpoints the export uses.
type mem0API struct {
	rec  *recorder
	key  string
	mu   sync.Mutex
	mems map[string]string
	n    int
}

func newMem0API(key string) (http.Handler, *recorder) {
	f := &mem0API{rec: &recorder{}, key: key, mems: map[string]string{}}
	return f, f.rec
}

func (f *mem0API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.rec.add(r)
	if got := r.Header.Get("Authorization"); got != "Token "+f.key {
		deny(w, got)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/v1/memories/"), "/")
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v3/memories/add/":
		var body struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Messages) != 1 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad body"})
			return
		}
		f.n++
		id := fmt.Sprintf("mem-%d", f.n)
		f.mems[id] = body.Messages[0].Content
		writeJSON(w, http.StatusOK, map[string]any{"message": "ok", "results": []map[string]any{{"id": id, "event": "ADD", "data": map[string]string{"memory": body.Messages[0].Content}}}})
	case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v1/memories/") && strings.HasSuffix(r.URL.Path, "/"):
		if _, ok := f.mems[id]; !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"id": id})
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/memories/") && strings.HasSuffix(r.URL.Path, "/"):
		if _, ok := f.mems[id]; !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
			return
		}
		delete(f.mems, id)
		writeJSON(w, http.StatusOK, map[string]string{"message": "Memory deleted successfully!"})
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no route " + r.Method + " " + r.URL.Path})
	}
}

type mem0AddBody struct {
	Messages []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"messages"`
	UserID   string            `json:"user_id"`
	Infer    *bool             `json:"infer"`
	Metadata map[string]string `json:"metadata"`
}

func TestMem0(t *testing.T) {
	runScenario(t, scenario{
		target:      "mem0",
		key:         "mem0-test-key",
		opts:        map[string]string{"user_id": "u-test"},
		newAPI:      newMem0API,
		authHeader:  "Authorization",
		authValue:   "Token mem0-test-key",
		wantCreated: func(in *Input) int { return len(allDeltas(in)) },
		first: func(t *testing.T, in *Input, reqs []recorded) {
			byHash := map[string]mem0AddBody{}
			for _, r := range reqs {
				if r.Method != http.MethodPost || r.Path != "/v3/memories/add/" {
					t.Fatalf("unexpected %s %s", r.Method, r.Path)
				}
				var b mem0AddBody
				if err := json.Unmarshal(r.Body, &b); err != nil {
					t.Fatal(err)
				}
				if b.Infer == nil || *b.Infer {
					t.Errorf("infer must be false: %s", r.Body)
				}
				if b.UserID != "u-test" || len(b.Messages) != 1 || b.Messages[0].Role != "user" {
					t.Errorf("payload shape: %s", r.Body)
				}
				for _, k := range []string{"meeting", "kind", "id", "owner", "due", "span", "hash"} {
					if _, ok := b.Metadata[k]; !ok {
						t.Errorf("metadata lacks %q: %s", k, r.Body)
					}
				}
				byHash[b.Metadata["hash"]] = b
			}
			for _, d := range allDeltas(in) {
				b, ok := byHash[d.Hash]
				if !ok {
					t.Errorf("delta %s %s not exported", d.Kind, d.ID)
					continue
				}
				if b.Metadata["span"] != d.Span.String() || b.Metadata["kind"] != d.Kind || b.Metadata["id"] != d.ID {
					t.Errorf("delta %s metadata %v", d.ID, b.Metadata)
				}
				if c := b.Messages[0].Content; !strings.Contains(c, d.Span.String()) || !strings.Contains(c, d.Hash) {
					t.Errorf("memory text lacks span/hash: %q", c)
				}
			}
			a1 := byHash["1b1b1b1b1b1b1b01"]
			if a1.Metadata["owner"] != "Alice Smith" || a1.Metadata["due"] != "2026-01-12" || a1.Metadata["meeting"] != "2026-01-05-weekly" {
				t.Errorf("A1 metadata %v", a1.Metadata)
			}
		},
		change: func(in *Input) { in.Meetings[0].Deltas[0].Text = "Ship the export API and its docs" },
		afterChange: func(t *testing.T, reqs []recorded) {
			if len(reqs) != 1 || reqs[0].Method != http.MethodPut || !strings.HasPrefix(reqs[0].Path, "/v1/memories/mem-") {
				t.Fatalf("want one PUT, got %v", reqs)
			}
			var b struct {
				Text     string            `json:"text"`
				Metadata map[string]string `json:"metadata"`
			}
			if err := json.Unmarshal(reqs[0].Body, &b); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(b.Text, "and its docs") || b.Metadata["span"] == "" || b.Metadata["hash"] == "" {
				t.Errorf("update body %s", reqs[0].Body)
			}
		},
		remove: func(in *Input) {
			d := in.Meetings[1].Deltas
			in.Meetings[1].Deltas = append(d[:2:2], d[3:]...)
		},
		afterRemove: func(t *testing.T, reqs []recorded) {
			if len(reqs) != 1 || reqs[0].Method != http.MethodDelete || !strings.HasPrefix(reqs[0].Path, "/v1/memories/mem-") || !strings.HasSuffix(reqs[0].Path, "/") {
				t.Fatalf("want one DELETE, got %v", reqs)
			}
		},
	})
}
