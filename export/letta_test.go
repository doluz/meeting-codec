package export

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/doluz/meeting-codec/format"
)

const lettaTestAgent = "agent-0000"

// lettaAPI mimics the Letta block and archival-memory endpoints.
type lettaAPI struct {
	rec      *recorder
	key      string
	mu       sync.Mutex
	blocks   map[string]map[string]string // id -> {label, value}
	attached map[string]string            // label -> block id
	passages map[string]string
	n        int
}

func newLettaAPI(key string) (http.Handler, *recorder) {
	f := &lettaAPI{rec: &recorder{}, key: key, blocks: map[string]map[string]string{}, attached: map[string]string{}, passages: map[string]string{}}
	return f, f.rec
}

func (f *lettaAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.rec.add(r)
	if got := r.Header.Get("Authorization"); got != "Bearer "+f.key {
		deny(w, got)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	agent := "/v1/agents/" + lettaTestAgent
	blocks := agent + "/core-memory/blocks/"
	archival := agent + "/archival-memory"
	p := r.URL.Path
	notFound := func() { writeJSON(w, http.StatusNotFound, map[string]string{"detail": "not found"}) }
	switch {
	case r.Method == http.MethodPatch && strings.HasPrefix(p, blocks+"attach/"):
		id := strings.TrimPrefix(p, blocks+"attach/")
		b, ok := f.blocks[id]
		if !ok {
			notFound()
			return
		}
		f.attached[b["label"]] = id
		writeJSON(w, http.StatusOK, map[string]string{"id": lettaTestAgent})
	case r.Method == http.MethodPatch && strings.HasPrefix(p, blocks+"detach/"):
		id := strings.TrimPrefix(p, blocks+"detach/")
		for l, bid := range f.attached {
			if bid == id {
				delete(f.attached, l)
			}
		}
		writeJSON(w, http.StatusOK, map[string]string{"id": lettaTestAgent})
	case r.Method == http.MethodPatch && strings.HasPrefix(p, blocks):
		id, ok := f.attached[strings.TrimPrefix(p, blocks)]
		if !ok {
			notFound()
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.blocks[id]["value"], _ = body["value"].(string)
		writeJSON(w, http.StatusOK, map[string]string{"id": id, "label": f.blocks[id]["label"], "value": f.blocks[id]["value"]})
	case r.Method == http.MethodPost && p == "/v1/blocks/":
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.n++
		id := fmt.Sprintf("block-%d", f.n)
		label, _ := body["label"].(string)
		value, _ := body["value"].(string)
		f.blocks[id] = map[string]string{"label": label, "value": value}
		writeJSON(w, http.StatusOK, map[string]string{"id": id, "label": label, "value": value})
	case r.Method == http.MethodPost && p == archival:
		var body struct {
			Text string `json:"text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.n++
		id := fmt.Sprintf("passage-%d", f.n)
		f.passages[id] = body.Text
		writeJSON(w, http.StatusOK, []map[string]string{{"id": id, "text": body.Text}})
	case r.Method == http.MethodDelete && strings.HasPrefix(p, archival+"/"):
		id := strings.TrimPrefix(p, archival+"/")
		if _, ok := f.passages[id]; !ok {
			notFound()
			return
		}
		delete(f.passages, id)
		writeJSON(w, http.StatusOK, map[string]string{})
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"detail": "no route " + r.Method + " " + p})
	}
}

type lettaPassageBody struct {
	Text      string   `json:"text"`
	Tags      []string `json:"tags"`
	CreatedAt string   `json:"created_at"`
}

func TestLetta(t *testing.T) {
	agent := "/v1/agents/" + lettaTestAgent
	opts := map[string]string{"agent_id": lettaTestAgent, "window_chars": "150"}
	runScenario(t, scenario{
		target:     "letta",
		key:        "letta-test-key",
		opts:       opts,
		newAPI:     newLettaAPI,
		authHeader: "Authorization",
		authValue:  "Bearer letta-test-key",
		wantCreated: func(in *Input) int {
			n := 1 + len(allDeltas(in))
			for i := range in.Meetings {
				n += len(transcriptWindows(&in.Meetings[i], 150))
			}
			return n
		},
		first: func(t *testing.T, in *Input, reqs []recorded) {
			// Keyframe: PATCH by label (404), create the block, attach it.
			if reqs[0].Method != http.MethodPatch || reqs[0].Path != agent+"/core-memory/blocks/meeting_state" ||
				reqs[1].Method != http.MethodPost || reqs[1].Path != "/v1/blocks/" ||
				reqs[2].Method != http.MethodPatch || reqs[2].Path != agent+"/core-memory/blocks/attach/block-1" {
				t.Fatalf("keyframe requests: %v", reqs[:3])
			}
			var blk map[string]any
			_ = json.Unmarshal(reqs[1].Body, &blk)
			v, _ := blk["value"].(string)
			if blk["label"] != "meeting_state" || !strings.HasPrefix(v, "[meeting-codec keyframe #"+format.HashText(in.Keyframe)+" as of 2026-01-12-weekly@2]\n") || !strings.HasSuffix(v, in.Keyframe) {
				t.Errorf("block body %s", reqs[1].Body)
			}
			var texts []string
			windows := 0
			for _, r := range reqs[3:] {
				if r.Method != http.MethodPost || r.Path != agent+"/archival-memory" {
					t.Fatalf("unexpected %s %s", r.Method, r.Path)
				}
				var b lettaPassageBody
				if err := json.Unmarshal(r.Body, &b); err != nil {
					t.Fatal(err)
				}
				if !strings.HasPrefix(b.Text, "[20") || len(b.Tags) == 0 || b.Tags[0] != "meeting-codec" || b.CreatedAt == "" {
					t.Errorf("passage %s", r.Body)
				}
				if strings.Contains(b.Text, " transcript ") {
					windows++
				}
				texts = append(texts, b.Text)
			}
			for _, d := range allDeltas(in) {
				prefix := cite(d.Span.String(), d.Hash) + " " + d.Kind + " " + d.ID + ":"
				found := false
				for _, tx := range texts {
					found = found || strings.HasPrefix(tx, prefix)
				}
				if !found {
					t.Errorf("no passage starts with %q", prefix)
				}
			}
			for i := range in.Meetings {
				for _, w := range transcriptWindows(&in.Meetings[i], 150) {
					prefix := cite(w.Span.String(), w.Hash) + " transcript "
					found := false
					for _, tx := range texts {
						found = found || (strings.HasPrefix(tx, prefix) && strings.HasSuffix(tx, w.Text))
					}
					if !found {
						t.Errorf("no passage for window %s", w.Key)
					}
				}
			}
			if windows < 4 {
				t.Errorf("want several transcript windows, got %d", windows)
			}
		},
		change: func(in *Input) { in.Meetings[0].Deltas[1].Text = "Use Postgres 17 for the ledger" },
		afterChange: func(t *testing.T, reqs []recorded) {
			if len(reqs) != 2 || reqs[0].Method != http.MethodDelete || reqs[1].Method != http.MethodPost || !strings.Contains(string(reqs[1].Body), "Postgres 17") {
				t.Fatalf("want DELETE + POST of one passage, got %v", reqs)
			}
		},
		remove: func(in *Input) { in.Meetings[0].Deltas = in.Meetings[0].Deltas[:3] },
		afterRemove: func(t *testing.T, reqs []recorded) {
			if len(reqs) != 1 || reqs[0].Method != http.MethodDelete || !strings.HasPrefix(reqs[0].Path, agent+"/archival-memory/passage-") {
				t.Fatalf("want one passage DELETE, got %v", reqs)
			}
		},
		extra: func(t *testing.T, tg Target, in *Input, opt Options, rec *recorder) {
			// A new keyframe updates the block in place.
			in.Keyframe += "\n- Q2 Who owns support?\n"
			rep, err := tg.Export(context.Background(), in, opt)
			if err != nil {
				t.Fatal(err)
			}
			reqs := rec.take()
			if rep.Updated != 1 || len(reqs) != 1 || reqs[0].Method != http.MethodPatch || reqs[0].Path != agent+"/core-memory/blocks/meeting_state" {
				t.Fatalf("keyframe update: %+v %v", *rep, reqs)
			}
		},
	})
}

func TestLettaNeedsAgent(t *testing.T) {
	_, err := lettaTarget{}.Export(context.Background(), loadInput(t), Options{DryRun: true})
	if err == nil || !strings.Contains(err.Error(), "agent_id") {
		t.Fatalf("err %v", err)
	}
}
