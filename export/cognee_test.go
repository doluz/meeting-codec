package export

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/doluz/meeting-codec/format"
)

// cogneeAPI mimics the Cognee add, cognify and delete-data endpoints.
type cogneeAPI struct {
	rec  *recorder
	key  string
	mu   sync.Mutex
	data map[string]string // data id -> document
	docs []cogneeUpload    // every upload, in order
	n    int
}

type cogneeUpload struct {
	dataset, filename, content string
}

func newCogneeAPI(key string) (http.Handler, *recorder) {
	f := &cogneeAPI{rec: &recorder{}, key: key, data: map[string]string{}}
	return f, f.rec
}

func (f *cogneeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.rec.add(r)
	if got := r.Header.Get("X-Api-Key"); got != f.key {
		deny(w, got)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	const dsID = "11111111-1111-1111-1111-111111111111"
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/add":
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
			return
		}
		files := r.MultipartForm.File["data"]
		if len(files) != 1 || r.FormValue("datasetName") == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "want one data file and datasetName"})
			return
		}
		fh, _ := files[0].Open()
		body, _ := io.ReadAll(fh)
		fh.Close()
		f.n++
		id := fmt.Sprintf("00000000-0000-0000-0000-%012d", f.n)
		f.data[id] = string(body)
		f.docs = append(f.docs, cogneeUpload{r.FormValue("datasetName"), files[0].Filename, string(body)})
		writeJSON(w, http.StatusOK, map[string]any{"status": "PipelineRunCompleted", "pipeline_run_id": "run", "dataset_id": dsID, "dataset_name": r.FormValue("datasetName"), "data_ids": []string{id}})
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/cognify":
		writeJSON(w, http.StatusOK, map[string]any{dsID: map[string]string{"status": "PipelineRunStarted"}})
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/datasets/"+dsID+"/data/"):
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/datasets/"+dsID+"/data/")
		if _, ok := f.data[id]; !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"message": "not found"})
			return
		}
		delete(f.data, id)
		writeJSON(w, http.StatusOK, map[string]any{"status": "success", "datasetId": dsID, "dataId": id})
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no route " + r.Method + " " + r.URL.Path})
	}
}

// frontBlock returns the leading --- block of a document.
func frontBlock(doc string) string {
	if !strings.HasPrefix(doc, "---\n") {
		return ""
	}
	end := strings.Index(doc[4:], "\n---\n")
	if end < 0 {
		return ""
	}
	return doc[:4+end]
}

func TestCognee(t *testing.T) {
	var api *cogneeAPI
	runScenario(t, scenario{
		target: "cognee",
		key:    "cognee-test-key",
		opts:   map[string]string{"dataset": "team-memory"},
		newAPI: func(key string) (http.Handler, *recorder) {
			h, rec := newCogneeAPI(key)
			api = h.(*cogneeAPI)
			return h, rec
		},
		authHeader:  "X-Api-Key",
		authValue:   "cognee-test-key",
		wantCreated: func(in *Input) int { return 3 * len(in.Meetings) },
		first: func(t *testing.T, in *Input, reqs []recorded) {
			if countMethod(reqs, http.MethodPost, "/api/v1/add") != 6 || countMethod(reqs, http.MethodPost, "/api/v1/cognify") != 1 || len(reqs) != 7 {
				t.Fatalf("want 6 adds + 1 cognify, got %v", reqs)
			}
			last := reqs[len(reqs)-1]
			var cg map[string]any
			_ = json.Unmarshal(last.Body, &cg)
			if last.Path != "/api/v1/cognify" || fmt.Sprint(cg["datasets"]) != "[team-memory]" {
				t.Errorf("cognify must come last, for the dataset: %s %s", last.Path, last.Body)
			}
			fronts := ""
			for _, d := range api.docs {
				if d.dataset != "team-memory" || !strings.HasSuffix(d.filename, ".md") {
					t.Errorf("upload %s to %s", d.filename, d.dataset)
				}
				fb := frontBlock(d.content)
				if !strings.HasPrefix(fb, "---\nsource: meeting-codec\n") || !strings.Contains(fb, "items:\n  - span: ") {
					t.Errorf("document %s has no front block:\n%s", d.filename, d.content)
				}
				fronts += fb
			}
			for _, m := range in.Meetings {
				for _, o := range m.Outline {
					if !strings.Contains(fronts, fmt.Sprintf("span: %q\n    hash: %q", o.Span.String(), o.Hash)) {
						t.Errorf("outline %s missing from front blocks", o.Span)
					}
				}
				for _, d := range m.Deltas {
					if !strings.Contains(fronts, fmt.Sprintf("span: %q\n    hash: %q", d.Span.String(), d.Hash)) {
						t.Errorf("delta %s missing from front blocks", d.ID)
					}
				}
				sp := format.Span{Meeting: m.Meta.ID, Rev: m.Meta.Rev, EndMS: m.Meta.DurationMS}
				if !strings.Contains(fronts, fmt.Sprintf("span: %q\n    hash: %q", sp.String(), format.HashText(m.Transcript))) {
					t.Errorf("transcript of %s missing from front blocks", m.Meta.ID)
				}
			}
		},
		change: func(in *Input) { in.Meetings[1].Deltas[3].Due = "2026-01-26" },
		afterChange: func(t *testing.T, reqs []recorded) {
			if len(reqs) != 3 || reqs[0].Path != "/api/v1/add" || reqs[1].Method != http.MethodDelete || reqs[2].Path != "/api/v1/cognify" {
				t.Fatalf("want add, delete old, cognify; got %v", reqs)
			}
			if d := api.docs[len(api.docs)-1]; !strings.Contains(d.content, "due: 2026-01-26") {
				t.Errorf("new digest %s", d.content)
			}
		},
		remove: func(in *Input) { in.Meetings[1].Outline = nil },
		afterRemove: func(t *testing.T, reqs []recorded) {
			if len(reqs) != 1 || reqs[0].Method != http.MethodDelete {
				t.Fatalf("want one DELETE and no cognify, got %v", reqs)
			}
		},
	})
}

func TestCogneeBearerAndTenant(t *testing.T) {
	in := loadInput(t)
	rep, err := cogneeTarget{}.Export(context.Background(), in, Options{DryRun: true, Target: map[string]string{"auth": "bearer", "tenant": "acme"}})
	if err != nil || rep.Created != 6 {
		t.Fatalf("dry run: %+v %v", rep, err)
	}
	if _, err := (cogneeTarget{}).Export(context.Background(), in, Options{DryRun: true, Target: map[string]string{"auth": "cookie"}}); err == nil {
		t.Fatal("unknown auth accepted")
	}
}
