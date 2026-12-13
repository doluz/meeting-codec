package connectors_test

// T21: one contract test that every connector except otter runs against
// recorded fixtures served by httptest. Fixtures live in
// <connector>/testdata/contract/; files in v2/ override them after the
// source "changes" (a transcript is revised, a meeting is deleted). A
// fixture named <name>.<status> (for example detail_x.json.404) is served
// with that HTTP status.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/doluz/meeting-codec/connectors"
	"github.com/doluz/meeting-codec/format"
)

const testKey = "test-key-S3CRET-do-not-print"

// Server modes.
const (
	modeOK       = iota
	mode429Once  // the next request gets 429 with Retry-After: 1
	modeExpired  // every request gets 401
	modeHang     // requests block until the client gives up
	modeReadOnly // like modeOK; marks that no request is expected
)

type route struct {
	file string // fixture name; "" answers 404
	list bool   // a list page (counted for the pagination check)
}

type fake struct {
	t       *testing.T
	dir     string
	version atomic.Int32
	mode    atomic.Int32
	hits    atomic.Int32
	mu      sync.Mutex
	pages   map[string]bool // list pages served in this version
	got429  atomic.Bool
	router  func(t *testing.T, r *http.Request, body []byte) route
	auth    [2]string // header name and exact value every request must carry
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.hits.Add(1)
	body, _ := io.ReadAll(r.Body)
	if got := r.Header.Get(f.auth[0]); got != f.auth[1] {
		f.t.Errorf("%s %s: %s header = %q, want %q", r.Method, r.URL, f.auth[0], got, f.auth[1])
	}
	if ua := r.Header.Get("User-Agent"); !strings.HasPrefix(ua, "meeting-codec/") {
		f.t.Errorf("User-Agent = %q, want meeting-codec/<version>", ua)
	}
	w.Header().Set("Content-Type", "application/json")
	switch f.mode.Load() {
	case mode429Once:
		f.mode.Store(modeOK)
		f.got429.Store(true)
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, `{"message":"rate limit exceeded"}`)
		return
	case modeExpired:
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"message":"token expired"}`)
		return
	case modeHang:
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
		return
	case modeReadOnly:
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL)
	}
	rt := f.router(f.t, r, body)
	status, data := f.fixture(rt.file)
	if rt.list && status == http.StatusOK {
		f.mu.Lock()
		f.pages[r.URL.String()+"|"+string(body)] = true
		f.mu.Unlock()
	}
	w.WriteHeader(status)
	w.Write(data)
}

// fixture finds name in v<version>/ then in the base folder, as a plain
// file (200) or as name.<status>.
func (f *fake) fixture(name string) (int, []byte) {
	if name == "" {
		return http.StatusNotFound, []byte(`{"message":"no route"}`)
	}
	for _, dir := range []string{filepath.Join(f.dir, fmt.Sprintf("v%d", f.version.Load())), f.dir} {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
			return http.StatusOK, b
		}
		matches, _ := filepath.Glob(filepath.Join(dir, name+".[1-5][0-9][0-9]"))
		if len(matches) > 0 {
			code, _ := strconv.Atoi(filepath.Ext(matches[0])[1:])
			b, _ := os.ReadFile(matches[0])
			return code, b
		}
	}
	return http.StatusNotFound, []byte(`{"message":"no fixture"}`)
}

func (f *fake) setVersion(v int32) {
	f.version.Store(v)
	f.mu.Lock()
	f.pages = map[string]bool{}
	f.mu.Unlock()
}

func (f *fake) pageCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.pages)
}

type wantUtt struct {
	i              int
	speaker, email string
	start, end     int64
	text           string
}

type spot struct {
	id, title, url string
	started        string // RFC 3339, "" = not checked
	utterances     int
	checks         []wantUtt
	participants   int
	firstPerson    format.Participant
	payloadHas     string // substring of the payload
}

type contractCase struct {
	name     string
	base     func(srvURL string) string
	extra    func(srvURL string) map[string]string
	auth     [2]string
	router   func(t *testing.T, r *http.Request, body []byte) route
	wantIDs  []string // v1 list, newest first
	since    time.Time
	sinceIDs []string
	spots    []spot
	notReady []string // v1 fetches that must be ErrNotReady
	also     []string // v1 fetches that must succeed with utterances
	changed  string   // its transcript changes in v2
	newText  string   // in a v2 utterance text or speaker of changed
	same     string   // its transcript does not change in v2
	deleted  string   // deleted in v2
	flagged  bool     // deleted shows as Ref.Deleted (else it is absent)
}

func between(p, prefix, suffix string) (string, bool) {
	if strings.HasPrefix(p, prefix) && strings.HasSuffix(p, suffix) && len(p) > len(prefix)+len(suffix) {
		return p[len(prefix) : len(p)-len(suffix)], true
	}
	return "", false
}

func day(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func cases() []contractCase {
	return []contractCase{
		{
			name: "meetstream",
			base: func(u string) string { return u }, // bare host: the connector adds /api/v1
			auth: [2]string{"Authorization", "Token " + testKey},
			router: func(t *testing.T, r *http.Request, _ []byte) route {
				p, q := r.URL.Path, r.URL.Query()
				if p == "/api/v1/bots" {
					if q.Get("limit") == "" {
						t.Errorf("list without limit: %s", r.URL)
					}
					switch q.Get("cursor") {
					case "":
						return route{"bots_page1.json", true}
					case "c2":
						return route{"bots_page2.json", true}
					}
					return route{}
				}
				if id, ok := between(p, "/api/v1/bots/", "/detail"); ok {
					return route{file: "detail_" + id + ".json"}
				}
				if id, ok := between(p, "/api/v1/bots/", "/get_participants"); ok {
					return route{file: "participants_" + id + ".json"}
				}
				if id, ok := between(p, "/api/v1/transcript/", "/get_transcript"); ok {
					return route{file: "transcript_" + id + ".json"}
				}
				return route{}
			},
			wantIDs:  []string{"ms-bot-0003", "ms-bot-0002", "ms-bot-0001"}, // ms-bot-0004 is still recording
			since:    day("2026-12-02T00:00:00Z"),
			sinceIDs: []string{"ms-bot-0003", "ms-bot-0002"},
			spots: []spot{{
				id: "ms-bot-0003", title: "Launch sync", url: "https://meet.example.invalid/qrs-tuvw-xyz",
				started: "2026-12-03T15:00:00Z", utterances: 4,
				checks: []wantUtt{
					{i: 0, speaker: "Jane Smith", start: 2000, end: 9500, text: "Can everyone hear me? Let's start with the launch plan."},
					{i: 1, speaker: "Ravi Kumar", start: 9500, end: 17200, text: "Yes. The CLI release candidate is ready for testing on Thursday."},
					{i: 3, speaker: "Ana Lopez", start: 21800, end: 21800, text: "I do. I will send the scores on Friday."},
				},
				participants: 3, firstPerson: format.Participant{Name: "Jane Smith"},
				payloadHas: `"speaker":"Jane Smith"`,
			}, {
				id: "ms-bot-0002", title: "Design review", utterances: 3,
				checks: []wantUtt{
					{i: 0, speaker: "Alice", start: 500, end: 3200, text: "Hello everyone, let's get started."},
					{i: 1, speaker: "Bob", start: 3600, end: 8400, text: "Thanks Alice. I have the numbers ready."},
					{i: 2, speaker: "Alice", start: 9000, end: 11250, text: "First item is the launch date."},
				},
				payloadHas: `"participant"`,
			}},
			changed: "ms-bot-0003", newText: "testing on Wednesday", same: "ms-bot-0002",
			deleted: "ms-bot-0001", flagged: true, // detail answers 404
		},
		{
			name:  "fireflies",
			base:  func(u string) string { return u + "/graphql" },
			extra: func(string) map[string]string { return map[string]string{"page_size": "2"} },
			auth:  [2]string{"Authorization", "Bearer " + testKey},
			router: func(t *testing.T, r *http.Request, body []byte) route {
				if r.Method != http.MethodPost || r.URL.Path != "/graphql" {
					return route{}
				}
				var req struct {
					Query     string         `json:"query"`
					Variables map[string]any `json:"variables"`
				}
				if err := json.Unmarshal(body, &req); err != nil {
					t.Errorf("GraphQL body: %v", err)
					return route{}
				}
				switch {
				case strings.Contains(req.Query, "transcripts("):
					if strings.Contains(req.Query, "sentences") {
						t.Errorf("list query downloads sentences")
					}
					limit, _ := req.Variables["limit"].(float64)
					skip, _ := req.Variables["skip"].(float64)
					if limit != 2 {
						t.Errorf("limit = %v, want page_size 2", limit)
					}
					return route{fmt.Sprintf("list_page%d.json", int(skip/limit)+1), true}
				case strings.Contains(req.Query, "transcript("):
					id, _ := req.Variables["id"].(string)
					return route{file: "transcript_" + id + ".json"}
				}
				return route{}
			},
			wantIDs:  []string{"01KBFF0003", "01KBFF0002", "01KBFF0001"},
			since:    day("2026-12-02T00:00:00Z"),
			sinceIDs: []string{"01KBFF0003", "01KBFF0002"},
			spots: []spot{{
				id: "01KBFF0002", title: "Customer call: Acme", url: "https://zoom.example.invalid/j/81234567890",
				started: "2026-12-02T11:00:00Z", utterances: 3,
				checks: []wantUtt{
					{i: 0, speaker: "Dana Whitfield", start: 240, end: 4120, text: "Thanks for joining, everyone."},
					{i: 1, speaker: "Lee Park", start: 4500, end: 9875, text: "Happy to be here. Let's look at the renewal."}, // times sent as strings
					{i: 2, speaker: "Dana Whitfield", start: 10200, end: 15000, text: "We need the new seat count by Friday."},
				},
				participants: 2, firstPerson: format.Participant{Name: "Dana Whitfield", Email: "dana@acme.example"},
				payloadHas: `"sentences"`,
			}},
			notReady: []string{"01KBFF0003"}, // is_live
			changed:  "01KBFF0003", newText: "new tiers start in January", same: "01KBFF0002",
			deleted: "01KBFF0001",
		},
		{
			name: "fathom",
			base: func(u string) string { return u + "/external/v1" },
			auth: [2]string{"X-Api-Key", testKey},
			router: func(t *testing.T, r *http.Request, _ []byte) route {
				p, q := r.URL.Path, r.URL.Query()
				if p == "/external/v1/meetings" {
					if q.Get("include_transcript") == "true" {
						t.Errorf("list downloads transcripts: %s", r.URL)
					}
					switch q.Get("cursor") {
					case "":
						return route{"meetings_page1.json", true}
					case "cur-2":
						return route{"meetings_page2.json", true}
					}
					return route{}
				}
				if id, ok := between(p, "/external/v1/recordings/", "/transcript"); ok {
					return route{file: "transcript_" + id + ".json"}
				}
				return route{}
			},
			wantIDs:  []string{"123456103", "123456102", "123456101"},
			since:    day("2026-12-02T00:00:00Z"),
			sinceIDs: []string{"123456103", "123456102"},
			spots: []spot{{
				id: "123456102", title: "Discovery call", started: "2026-12-02T11:00:00Z", utterances: 3,
				checks: []wantUtt{
					{i: 0, speaker: "Priya Nair", email: "priya@ourco.example", start: 2000, end: 6000, text: "Thanks for making time today."},
					{i: 1, speaker: "Kim Osei", email: "kim@prospect.example", start: 6000, end: 75000, text: "Of course. We are evaluating three tools."},
					{i: 2, speaker: "Priya Nair", start: 75000, end: 75000, text: "Which one is the current front runner?"},
				},
				participants: 2, firstPerson: format.Participant{Name: "Priya Nair", Email: "priya@ourco.example"},
				payloadHas: `"timestamp":"00:01:15"`,
			}},
			changed: "123456103", newText: "Tom Reyes", same: "123456102",
			deleted: "123456101",
		},
		{
			name: "readai",
			base: func(u string) string { return u },
			auth: [2]string{"Authorization", "Bearer " + testKey},
			router: func(t *testing.T, r *http.Request, _ []byte) route {
				p, q := r.URL.Path, r.URL.Query()
				if p == "/v1/meetings" {
					switch q.Get("cursor") {
					case "":
						return route{"meetings_page1.json", true}
					case "01JE3K0A6JM4R7MZ2E6X5T9B02":
						return route{"meetings_page2.json", true}
					}
					return route{}
				}
				if id, ok := strings.CutPrefix(p, "/v1/meetings/"); ok {
					if q.Get("expand[]") != "transcript" {
						t.Errorf("fetch without expand[]=transcript: %s", r.URL)
					}
					return route{file: "meeting_" + id + ".json"}
				}
				return route{}
			},
			wantIDs:  []string{"01JE3K0A6JM4R7MZ2E6X5T9B03", "01JE3K0A6JM4R7MZ2E6X5T9B02", "01JE3K0A6JM4R7MZ2E6X5T9B01"},
			since:    day("2026-12-02T00:00:00Z"),
			sinceIDs: []string{"01JE3K0A6JM4R7MZ2E6X5T9B03", "01JE3K0A6JM4R7MZ2E6X5T9B02"},
			spots: []spot{{
				id: "01JE3K0A6JM4R7MZ2E6X5T9B02", title: "Weekly status sync",
				url:     "https://app.read.ai/analytics/meetings/01JE3K0A6JM4R7MZ2E6X5T9B02",
				started: "2026-12-02T11:00:00Z", utterances: 3,
				checks: []wantUtt{
					{i: 0, speaker: "Alice Example", start: 0, end: 3500, text: "Let's start with blockers."},
					{i: 1, speaker: "Bruno Silva", start: 4000, end: 6250, text: "No blockers on my side."},
				},
				participants: 2, firstPerson: format.Participant{Name: "Alice Example", Email: "alice@example.com"},
				payloadHas: `"turns"`,
			}},
			notReady: []string{"01JE3K0A6JM4R7MZ2E6X5T9B03"}, // still running
			changed:  "01JE3K0A6JM4R7MZ2E6X5T9B03", newText: "Q1 themes", same: "01JE3K0A6JM4R7MZ2E6X5T9B02",
			deleted: "01JE3K0A6JM4R7MZ2E6X5T9B01",
		},
		{
			name: "granola",
			base: func(u string) string { return u + "/v1" },
			auth: [2]string{"Authorization", "Bearer " + testKey},
			router: func(t *testing.T, r *http.Request, _ []byte) route {
				p, q := r.URL.Path, r.URL.Query()
				if p == "/v1/notes" {
					switch q.Get("cursor") {
					case "":
						return route{"notes_page1.json", true}
					case "eyJwIjoyfQ==":
						return route{"notes_page2.json", true}
					}
					return route{}
				}
				if id, ok := between(p, "/v1/notes/", "/transcript"); ok {
					return route{file: "transcript_" + id + "_" + q.Get("cursor") + ".json"}
				}
				if id, ok := strings.CutPrefix(p, "/v1/notes/"); ok {
					if q.Get("include") == "transcript" {
						return route{file: "note_" + id + "_full.json"}
					}
					return route{file: "note_" + id + ".json"}
				}
				return route{}
			},
			wantIDs:  []string{"not_1d3tmYTlCIC003", "not_1d3tmYTlCIC002", "not_1d3tmYTlCIC001"},
			since:    day("2026-12-02T00:00:00Z"),
			sinceIDs: []string{"not_1d3tmYTlCIC003", "not_1d3tmYTlCIC002"},
			spots: []spot{{
				id: "not_1d3tmYTlCIC002", title: "Vendor intro", url: "https://notes.granola.ai/d/not_1d3tmYTlCIC002",
				started: "2026-12-02T11:00:00Z", utterances: 3,
				checks: []wantUtt{
					{i: 0, speaker: "Alice Example", email: "alice@acme.example", start: 0, end: 3000, text: "Hi Raj, thanks for the time."},
					{i: 1, speaker: "Others", start: 4000, end: 8000, text: "Happy to walk you through the product."},
					{i: 2, speaker: "Raj Patel", start: 15500, end: 18000, text: "Pricing is per seat."},
				},
				participants: 2, firstPerson: format.Participant{Name: "Alice Example", Email: "alice@acme.example"},
				payloadHas: `"microphone"`,
			}},
			also:    []string{"not_1d3tmYTlCIC001"}, // 413 TRANSCRIPT_TOO_LARGE, then the paged transcript
			changed: "not_1d3tmYTlCIC003", newText: "up five percent", same: "not_1d3tmYTlCIC002",
			deleted: "not_1d3tmYTlCIC001", flagged: true, // deleted_at
		},
		{
			name:  "json",
			base:  func(string) string { return "" },
			extra: func(u string) map[string]string { return map[string]string{"url": u + "/feed"} },
			auth:  [2]string{"Authorization", "Bearer " + testKey},
			router: func(t *testing.T, r *http.Request, _ []byte) route {
				if r.URL.Path != "/feed" {
					return route{}
				}
				switch r.URL.Query().Get("page") {
				case "":
					return route{"feed_page1.json", true}
				case "2":
					return route{"feed_page2.json", true}
				}
				return route{}
			},
			wantIDs:  []string{"m-03", "m-02", "m-01"},
			since:    day("2026-12-02T00:00:00Z"),
			sinceIDs: []string{"m-03", "m-02"},
			spots: []spot{{
				id: "m-02", title: "Support escalation", url: "https://meet.example.com/m-02",
				started: "2026-12-02T11:00:00Z", utterances: 2,
				checks: []wantUtt{
					{i: 0, speaker: "Ben Ode", start: 1200, end: 4800, text: "The outage started at noon."},
					{i: 1, speaker: "Ana Lopez", start: 5000, end: 7400, text: "Who is on call?"},
				},
				participants: 2, firstPerson: format.Participant{Name: "Ana Lopez", Email: "ana@example.com"},
				payloadHas: `"vendor_meeting_id":"m-02"`,
			}},
			changed: "m-03", newText: "due tomorrow morning", same: "m-02",
			deleted: "m-01", flagged: true,
		},
		{
			name: "mcp",
			base: func(u string) string { return u + "/mcp" },
			extra: func(string) map[string]string {
				return map[string]string{"list_tool": "list_meetings", "fetch_tool": "get_transcript", "id_arg": "meeting_id"}
			},
			auth: [2]string{"Authorization", "Bearer " + testKey},
			router: func(t *testing.T, r *http.Request, body []byte) route {
				if r.Method != http.MethodPost || r.URL.Path != "/mcp" {
					return route{}
				}
				if a := r.Header.Get("Accept"); !strings.Contains(a, "application/json") || !strings.Contains(a, "text/event-stream") {
					t.Errorf("Accept = %q, want application/json and text/event-stream", a)
				}
				var req struct {
					Method string `json:"method"`
					Params struct {
						Name      string            `json:"name"`
						Arguments map[string]string `json:"arguments"`
					} `json:"params"`
				}
				if err := json.Unmarshal(body, &req); err != nil {
					t.Errorf("JSON-RPC body: %v", err)
					return route{}
				}
				if req.Method != "initialize" && r.Header.Get("MCP-Protocol-Version") != "2025-06-18" {
					t.Errorf("%s without MCP-Protocol-Version", req.Method)
				}
				switch req.Method {
				case "initialize":
					return route{file: "initialize.json"}
				case "notifications/initialized":
					return route{file: "accepted.json"}
				case "tools/list":
					return route{file: "tools.json"}
				case "tools/call":
					switch req.Params.Name {
					case "list_meetings":
						switch req.Params.Arguments["cursor"] {
						case "":
							return route{"list_page1.json", true}
						case "p2":
							return route{"list_page2.json", true}
						}
					case "get_transcript":
						return route{file: "transcript_" + req.Params.Arguments["meeting_id"] + ".json"}
					default:
						t.Errorf("called tool %q", req.Params.Name)
					}
				}
				return route{}
			},
			wantIDs:  []string{"mtg-003", "mtg-002", "mtg-001"},
			since:    day("2026-12-02T00:00:00Z"),
			sinceIDs: []string{"mtg-003", "mtg-002"},
			spots: []spot{{
				id: "mtg-002", title: "Customer call", url: "https://meet.example.invalid/abc-defg-hij",
				started: "2026-12-02T11:00:00Z", utterances: 3,
				checks: []wantUtt{
					{i: 0, speaker: "Dana Whitfield", start: 240, end: 4120, text: "Thanks for joining, everyone."},
					{i: 1, speaker: "Lee Park", start: 4500, end: 9875, text: "Happy to be here. Let's look at the renewal."},
					{i: 2, speaker: "Dana Whitfield", start: 10200, end: 15000, text: "We need the new seat count by Friday."},
				},
				participants: 2, firstPerson: format.Participant{Name: "Dana Whitfield", Email: "dana@acme.example"},
				payloadHas: `"structuredContent"`,
			}, {
				id: "mtg-003", title: "Pricing follow-up", started: "2026-12-03T15:00:00Z", utterances: 3, // plain text with timed lines
				checks: []wantUtt{
					{i: 0, speaker: "Jane Smith", start: 2000, end: 9000, text: "Let's settle the annual discount."},
					{i: 1, speaker: "Ravi Kumar", start: 9000, end: 21000, text: "Fifteen percent for annual plans."},
				},
				payloadHas: `"type":"text"`,
			}},
			also:    []string{"mtg-001"}, // JSON sent as text content
			changed: "mtg-003", newText: "new tiers start in January", same: "mtg-002",
			deleted: "mtg-001",
		},
	}
}

func TestContract(t *testing.T) {
	for _, tc := range cases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fake{t: t, dir: filepath.Join(tc.name, "testdata", "contract"), router: tc.router, auth: tc.auth}
			f.setVersion(1)
			srv := httptest.NewServer(f)
			defer srv.Close()
			cfg := connectors.Config{APIKey: testKey, BaseURL: tc.base(srv.URL), HTTP: srv.Client()}
			if tc.extra != nil {
				cfg.Extra = tc.extra(srv.URL)
			}
			c, err := connectors.New(tc.name, cfg)
			if err != nil {
				t.Fatal(err)
			}
			if c.Name() != tc.name {
				t.Fatalf("Name() = %q", c.Name())
			}
			ctx := context.Background()

			// Listing, newest first, across at least two pages.
			refs := mustList(t, c, time.Time{})
			if got := ids(refs); !equal(got, tc.wantIDs) {
				t.Fatalf("List ids = %v, want %v", got, tc.wantIDs)
			}
			if n := f.pageCount(); n < 2 {
				t.Errorf("List read %d list pages, want at least 2", n)
			}
			for _, r := range refs {
				if r.Deleted || r.SourceRev == "" || r.StartedAt.IsZero() {
					t.Errorf("v1 ref %+v: want not deleted, with SourceRev and StartedAt", r)
				}
			}
			if got := ids(mustList(t, c, tc.since)); !equal(got, tc.sinceIDs) {
				t.Errorf("List(since %s) = %v, want %v", tc.since.Format(time.RFC3339), got, tc.sinceIDs)
			}

			// Speakers and timings.
			for _, sp := range tc.spots {
				checkSpot(t, c, find(t, refs, sp.id), sp)
			}
			for _, id := range tc.notReady {
				if _, err := c.Fetch(ctx, find(t, refs, id)); !errors.Is(err, connectors.ErrNotReady) {
					t.Errorf("Fetch(%s) error = %v, want ErrNotReady", id, err)
				}
			}
			for _, id := range tc.also {
				tr := mustFetch(t, c, find(t, refs, id))
				if len(tr.Utterances) == 0 {
					t.Errorf("Fetch(%s): no utterances", id)
				}
			}

			// Revisions and deletion.
			oldChanged, oldSame := find(t, refs, tc.changed).SourceRev, find(t, refs, tc.same).SourceRev
			f.setVersion(2)
			refs2 := mustList(t, c, time.Time{})
			changed := find(t, refs2, tc.changed)
			if changed.SourceRev == oldChanged {
				t.Errorf("%s: SourceRev %q did not change with the transcript", tc.changed, oldChanged)
			}
			if got := find(t, refs2, tc.same).SourceRev; got != oldSame {
				t.Errorf("%s: SourceRev changed %q -> %q without a transcript change", tc.same, oldSame, got)
			}
			tr := mustFetch(t, c, changed)
			if !hasText(tr, tc.newText) {
				t.Errorf("%s v2: no utterance with %q", tc.changed, tc.newText)
			}
			if tc.flagged {
				if d := find(t, refs2, tc.deleted); !d.Deleted {
					t.Errorf("%s: want Deleted in v2, got %+v", tc.deleted, d)
				}
			} else if contains(ids(refs2), tc.deleted) {
				t.Errorf("%s: deleted meeting still listed in v2", tc.deleted)
			}
			f.setVersion(1)

			// Rate limit: 429 with Retry-After: 1, then success.
			f.mode.Store(mode429Once)
			start := time.Now()
			if got := ids(mustList(t, c, time.Time{})); !equal(got, tc.wantIDs) {
				t.Errorf("List after 429 = %v", got)
			}
			if !f.got429.Load() {
				t.Errorf("the 429 was not served")
			}
			if waited := time.Since(start); waited < 900*time.Millisecond {
				t.Errorf("retried after %s, want Retry-After: 1 honored", waited)
			}
			f.mode.Store(mode429Once)
			mustFetch(t, c, find(t, refs, tc.spots[0].id))

			// Expired token.
			f.mode.Store(modeExpired)
			if _, err := c.List(ctx, time.Time{}); !errors.Is(err, connectors.ErrAuth) {
				t.Errorf("List with expired token: %v, want ErrAuth", err)
			} else if strings.Contains(err.Error(), testKey) {
				t.Errorf("error leaks the key: %v", err)
			}
			fresh, err := connectors.New(tc.name, cfg) // nothing cached from earlier calls
			if err != nil {
				t.Fatal(err)
			}
			if _, err := fresh.Fetch(ctx, find(t, refs, tc.spots[0].id)); !errors.Is(err, connectors.ErrAuth) {
				t.Errorf("Fetch with expired token: %v, want ErrAuth", err)
			}

			// Context cancellation: a hung source, and a context already done.
			f.mode.Store(modeHang)
			cctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
			start = time.Now()
			_, err = c.List(cctx, time.Time{})
			cancel()
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("List on a hung source: %v, want context.DeadlineExceeded", err)
			}
			if d := time.Since(start); d > 3*time.Second {
				t.Errorf("List took %s after its context ended", d)
			}
			f.mode.Store(modeReadOnly)
			done, cancel := context.WithCancel(ctx)
			cancel()
			if _, err := c.List(done, time.Time{}); !errors.Is(err, context.Canceled) {
				t.Errorf("List with a canceled context: %v, want context.Canceled", err)
			}
			if _, err := c.Fetch(done, find(t, refs, tc.spots[0].id)); !errors.Is(err, context.Canceled) {
				t.Errorf("Fetch with a canceled context: %v, want context.Canceled", err)
			}
		})
	}
}

func checkSpot(t *testing.T, c connectors.Connector, ref connectors.Ref, sp spot) {
	t.Helper()
	tr := mustFetch(t, c, ref)
	if tr.Title != sp.title {
		t.Errorf("%s: title %q, want %q", sp.id, tr.Title, sp.title)
	}
	if sp.url != "" && tr.URL != sp.url {
		t.Errorf("%s: url %q, want %q", sp.id, tr.URL, sp.url)
	}
	if sp.started != "" && !tr.StartedAt.Equal(day(sp.started)) {
		t.Errorf("%s: started %s, want %s", sp.id, tr.StartedAt.Format(time.RFC3339), sp.started)
	}
	if len(tr.Utterances) != sp.utterances {
		t.Fatalf("%s: %d utterances, want %d: %+v", sp.id, len(tr.Utterances), sp.utterances, tr.Utterances)
	}
	for _, w := range sp.checks {
		u := tr.Utterances[w.i]
		if u.Speaker != w.speaker || u.StartMS != w.start || u.EndMS != w.end || u.Text != w.text || (w.email != "" && u.Email != w.email) {
			t.Errorf("%s utterance %d = %+v, want speaker %q email %q %d-%d %q", sp.id, w.i, u, w.speaker, w.email, w.start, w.end, w.text)
		}
	}
	if sp.participants > 0 {
		if len(tr.Participants) != sp.participants {
			t.Errorf("%s: participants %+v, want %d", sp.id, tr.Participants, sp.participants)
		} else if tr.Participants[0] != sp.firstPerson {
			t.Errorf("%s: first participant %+v, want %+v", sp.id, tr.Participants[0], sp.firstPerson)
		}
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, tr.Payload); err != nil || !strings.Contains(compact.String(), sp.payloadHas) {
		t.Errorf("%s: payload does not contain %s", sp.id, sp.payloadHas)
	}
}

func mustList(t *testing.T, c connectors.Connector, since time.Time) []connectors.Ref {
	t.Helper()
	refs, err := c.List(context.Background(), since)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	return refs
}

func mustFetch(t *testing.T, c connectors.Connector, ref connectors.Ref) *format.Transcript {
	t.Helper()
	tr, err := c.Fetch(context.Background(), ref)
	if err != nil {
		t.Fatalf("Fetch(%s): %v", ref.SourceID, err)
	}
	if tr.Source != c.Name() || tr.SourceID != ref.SourceID || tr.SourceRev != ref.SourceRev {
		t.Errorf("Fetch(%s): source %q id %q rev %q, want %q %q %q", ref.SourceID, tr.Source, tr.SourceID, tr.SourceRev, c.Name(), ref.SourceID, ref.SourceRev)
	}
	if len(tr.Payload) == 0 || !json.Valid(tr.Payload) {
		t.Errorf("Fetch(%s): payload is not JSON: %.80s", ref.SourceID, tr.Payload)
	}
	if tr.Utterances == nil {
		t.Errorf("Fetch(%s): nil utterances", ref.SourceID)
	}
	return tr
}

func find(t *testing.T, refs []connectors.Ref, id string) connectors.Ref {
	t.Helper()
	for _, r := range refs {
		if r.SourceID == id {
			return r
		}
	}
	t.Fatalf("%s not listed (have %v)", id, ids(refs))
	return connectors.Ref{}
}

func hasText(tr *format.Transcript, s string) bool {
	for _, u := range tr.Utterances {
		if strings.Contains(u.Text, s) || strings.Contains(u.Speaker, s) {
			return true
		}
	}
	return false
}

func ids(refs []connectors.Ref) []string {
	out := make([]string, len(refs))
	for i, r := range refs {
		out[i] = r.SourceID
	}
	return out
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}
