package export

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/doluz/meeting-codec/format"
)

const zepTestGraph = "graph-uuid-1"

// zepAPI mimics the Zep v4 edge endpoints the export uses.
type zepAPI struct {
	rec     *recorder
	key     string
	mu      sync.Mutex
	edges   map[string]zepEdgeInput
	nodes   map[string]string // uuid -> name
	n       int
	badRefs []string
}

func newZepAPI(key string) (http.Handler, *recorder) {
	f := &zepAPI{rec: &recorder{}, key: key, edges: map[string]zepEdgeInput{}, nodes: map[string]string{}}
	return f, f.rec
}

func (f *zepAPI) id(kind string) string {
	f.n++
	return fmt.Sprintf("%s-%d", kind, f.n)
}

func (f *zepAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.rec.add(r)
	if got := r.Header.Get("Authorization"); got != "Api-Key "+f.key {
		deny(w, got)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	base := "/api/v4/graphs/" + zepTestGraph + "/edges"
	task := map[string]string{"uuid": f.id("task"), "status": "pending"}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == base:
		var body struct {
			Edges []zepEdgeInput `json:"edges"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Edges) < 1 || len(body.Edges) > 100 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"message": "bad edges"}})
			return
		}
		named := map[string]string{} // one request shares nodes by name
		node := func(ref zepNodeRef) string {
			if ref.UUID != "" {
				if _, ok := f.nodes[ref.UUID]; !ok {
					f.badRefs = append(f.badRefs, ref.UUID)
				}
				return ref.UUID
			}
			if u, ok := named[ref.Name]; ok {
				return u
			}
			u := f.id("node")
			named[ref.Name] = u
			f.nodes[u] = ref.Name
			return u
		}
		var acks []map[string]string
		for _, e := range body.Edges {
			if len(e.Fact) > zepMaxFact || len(e.FactName) > zepMaxFactName || len(e.Metadata) > 10 {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"message": "limits"}})
				return
			}
			u := f.id("edge")
			f.edges[u] = e
			acks = append(acks, map[string]string{"uuid": u, "source_node_uuid": node(e.SourceNode), "target_node_uuid": node(e.TargetNode)})
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"edges": acks, "task": task})
	case strings.HasPrefix(r.URL.Path, base+"/") && (r.Method == http.MethodPatch || r.Method == http.MethodDelete):
		u := strings.TrimPrefix(r.URL.Path, base+"/")
		e, ok := f.edges[u]
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]string{"message": "edge not found"}})
			return
		}
		if r.Method == http.MethodDelete {
			delete(f.edges, u)
			writeJSON(w, http.StatusAccepted, map[string]any{"task": task})
			return
		}
		var body struct {
			Fact string `json:"fact"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		e.Fact = body.Fact
		f.edges[u] = e
		writeJSON(w, http.StatusOK, map[string]string{"uuid": u, "fact": e.Fact})
	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]string{"message": "no route " + r.Method + " " + r.URL.Path}})
	}
}

type zepAddBody struct {
	Edges []zepEdgeInput `json:"edges"`
}

func decodeZepAdd(t *testing.T, r recorded) []zepEdgeInput {
	t.Helper()
	var b zepAddBody
	if err := json.Unmarshal(r.Body, &b); err != nil {
		t.Fatal(err)
	}
	return b.Edges
}

var factNameRE = regexp.MustCompile(`^[A-Z0-9]+(_[A-Z0-9]+)*$`)

func TestZep(t *testing.T) {
	base := "/api/v4/graphs/" + zepTestGraph + "/edges"
	var api *zepAPI
	runScenario(t, scenario{
		target: "zep",
		key:    "zep-test-key",
		opts:   map[string]string{"graph_id": zepTestGraph},
		newAPI: func(key string) (http.Handler, *recorder) {
			h, rec := newZepAPI(key)
			api = h.(*zepAPI)
			return h, rec
		},
		authHeader: "Authorization",
		authValue:  "Api-Key zep-test-key",
		wantCreated: func(in *Input) int {
			n := len(in.Edges)
			for _, d := range allDeltas(in) {
				if d.Kind == format.KindDecision {
					n++
				}
			}
			return n
		},
		first: func(t *testing.T, in *Input, reqs []recorded) {
			if len(reqs) != 1 || reqs[0].Method != http.MethodPost || reqs[0].Path != base {
				t.Fatalf("want one batched POST %s, got %v", base, reqs)
			}
			edges := decodeZepAdd(t, reqs[0])
			byHash := map[string]zepEdgeInput{}
			for _, e := range edges {
				if len(e.Fact) > zepMaxFact || !factNameRE.MatchString(e.FactName) {
					t.Errorf("fact limits: %+v", e)
				}
				if e.SourceNode.Name == "" || e.TargetNode.Name == "" {
					t.Errorf("nodes: %+v", e)
				}
				if _, err := time.Parse(time.RFC3339, e.ValidAt); err != nil {
					t.Errorf("valid_at %q: %v", e.ValidAt, err)
				}
				if !strings.Contains(e.Fact, e.Metadata["span"]) || !strings.Contains(e.Fact, "#"+e.Metadata["hash"]) || e.Metadata["hash"] == "" || e.Metadata["span"] == "" {
					t.Errorf("fact lacks span/hash: %q %v", e.Fact, e.Metadata)
				}
				byHash[e.Metadata["hash"]] = e
			}
			for _, ed := range in.Edges {
				e, ok := byHash[edgeHash(ed)]
				if !ok || e.Metadata["span"] != ed.Span.String() {
					t.Errorf("edge %s %s %s not exported with its span", ed.Src, ed.Rel, ed.Dst)
				}
			}
			works := byHash[edgeHash(in.Edges[0])]
			if works.FactName != "WORKS_ON" || works.SourceNode.Name != "Alice Smith" || works.TargetNode.Name != "Export API" || works.ValidAt != "2026-01-05T15:00:00Z" {
				t.Errorf("edge fact %+v", works)
			}
			d1, d2 := byHash["1b1b1b1b1b1b1b02"], byHash["2d2d2d2d2d2d2d05"]
			if d1.FactName != "DECIDED" || d1.SourceNode.Name != "Bob Lee" || !strings.Contains(d1.Fact, "Use Postgres for the ledger") {
				t.Errorf("D1 fact %+v", d1)
			}
			if d1.ValidAt != "2026-01-05T15:00:00Z" || d1.InvalidAt != "2026-01-12T15:00:00Z" {
				t.Errorf("reversed D1 valid %q invalid %q, want closed at the reversing meeting", d1.ValidAt, d1.InvalidAt)
			}
			if d2.InvalidAt != "" || d2.ValidAt != "2026-01-12T15:00:00Z" {
				t.Errorf("standing D2 %+v", d2)
			}
		},
		change: func(in *Input) { in.Meetings[1].Deltas[4].Text = "Launch on 2026-01-21" },
		afterChange: func(t *testing.T, reqs []recorded) {
			if len(reqs) != 1 || reqs[0].Method != http.MethodPatch || !strings.HasPrefix(reqs[0].Path, base+"/edge-") {
				t.Fatalf("want one PATCH, got %v", reqs)
			}
			var b map[string]string
			_ = json.Unmarshal(reqs[0].Body, &b)
			if !strings.Contains(b["fact"], "2026-01-21") || !strings.Contains(b["fact"], "#2d2d2d2d2d2d2d05") || len(b) != 1 {
				t.Errorf("patch body %s", reqs[0].Body)
			}
		},
		remove: func(in *Input) { in.Edges = in.Edges[:1] },
		afterRemove: func(t *testing.T, reqs []recorded) {
			if len(reqs) != 1 || reqs[0].Method != http.MethodDelete || !strings.HasPrefix(reqs[0].Path, base+"/edge-") {
				t.Fatalf("want one DELETE, got %v", reqs)
			}
		},
		extra: func(t *testing.T, tg Target, in *Input, opt Options, rec *recorder) {
			// A later meeting reverses D2: its fact is closed, and the
			// replacement reuses the known nodes by UUID.
			in.Meetings = append(in.Meetings, Meeting{
				Meta: format.Meta{ID: "2026-01-19-weekly", Title: "Weekly sync", Date: "2026-01-19", StartedAt: time.Date(2026, 1, 19, 15, 0, 0, 0, time.UTC), Rev: 1, DurationMS: 60000},
				Deltas: []format.DeltaRow{{Kind: format.KindReverse, ID: "D2", Text: "Launch slips to February", Owner: "p-alice",
					Span: format.Span{Meeting: "2026-01-19-weekly", Rev: 1, StartMS: 5000, EndMS: 9000}, Hash: "3e3e3e3e3e3e3e01"}},
			})
			rep, err := tg.Export(context.Background(), in, opt)
			if err != nil {
				t.Fatal(err)
			}
			if rep.Updated != 1 || rep.Created != 0 || rep.Deleted != 0 {
				t.Fatalf("report %+v, want D2 replaced", *rep)
			}
			reqs := rec.take()
			if countMethod(reqs, http.MethodDelete, base+"/") != 1 || countMethod(reqs, http.MethodPost, base) != 1 || len(reqs) != 2 {
				t.Fatalf("want DELETE + POST, got %v", reqs)
			}
			var post recorded
			for _, r := range reqs {
				if r.Method == http.MethodPost {
					post = r
				}
			}
			edges := decodeZepAdd(t, post)
			if len(edges) != 1 || edges[0].InvalidAt != "2026-01-19T15:00:00Z" || edges[0].Metadata["reversed_by"] == "" {
				t.Fatalf("closed D2 %+v", edges)
			}
			if edges[0].SourceNode.UUID == "" || edges[0].SourceNode.Name != "" || edges[0].TargetNode.UUID == "" {
				t.Errorf("known nodes not referenced by uuid: %+v", edges[0])
			}
			if len(api.badRefs) != 0 {
				t.Errorf("unknown node uuids sent: %v", api.badRefs)
			}
		},
	})
}

func TestZepNeedsOneScope(t *testing.T) {
	in := loadInput(t)
	for _, tgt := range []map[string]string{nil, {"graph_id": "g", "user_id": "u"}} {
		_, err := zepTarget{}.Export(context.Background(), in, Options{APIKey: "k", Target: tgt, DryRun: true})
		if err == nil || !strings.Contains(err.Error(), "exactly one") {
			t.Errorf("target %v: err %v", tgt, err)
		}
	}
}

func TestZepFactName(t *testing.T) {
	for in, want := range map[string]string{"works_on": "WORKS_ON", "reports to": "REPORTS_TO", "--": "RELATES_TO", "a-b c": "A_B_C"} {
		if got := zepFactName(in); got != want {
			t.Errorf("zepFactName(%q) = %q, want %q", in, got, want)
		}
	}
}
