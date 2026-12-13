package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/doluz/meeting-codec/connectors/internal/core"
)

// The test binary doubles as a stdio MCP server when this variable is set.
const fakeServerEnv = "MEETING_CODEC_FAKE_MCP_SERVER"

func TestMain(m *testing.M) {
	if os.Getenv(fakeServerEnv) != "" {
		serveStdio(os.Stdin, os.Stdout)
		return
	}
	os.Exit(m.Run())
}

var tools = []map[string]any{
	{"name": "list_meetings", "annotations": map[string]any{"readOnlyHint": true}},
	{"name": "get_transcript"},
	{"name": "export_meeting", "annotations": map[string]any{"destructiveHint": true}},
}

// answer returns the result for one request, shared by both fakes.
func answer(method string, params json.RawMessage) any {
	switch method {
	case "initialize":
		return map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}}
	case "tools/list":
		return map[string]any{"tools": tools}
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		json.Unmarshal(params, &p)
		switch p.Name {
		case "list_meetings":
			return map[string]any{"structuredContent": map[string]any{"data": map[string]any{"items": []any{
				map[string]any{"meeting_id": "a1", "name": "Weekly sync", "date": "2026-12-05T10:00:00Z"},
			}}}}
		case "get_transcript":
			if p.Arguments["id"] == "broken" {
				return map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": "meeting not found"}}}
			}
			return map[string]any{"content": []any{map[string]any{"type": "text", "text": "Alice: Hello there.\nBob: Hi Alice, ready when you are.\n"}}}
		}
	}
	return nil
}

// serveStdio is a minimal stdio server: it logs a line that is not JSON,
// pings the client once, then answers requests.
func serveStdio(in io.Reader, out io.Writer) {
	fmt.Fprintln(out, "fake server starting (not JSON)")
	fmt.Fprintln(out, `{"jsonrpc":"2.0","id":"srv-1","method":"ping"}`)
	sc := bufio.NewScanner(in)
	for sc.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil || len(req.ID) == 0 || req.Method == "" {
			continue // notifications and the client's reply to our ping
		}
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": answer(req.Method, req.Params)})
		fmt.Fprintln(out, string(b))
	}
}

func TestStdioServer(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(fakeServerEnv, "1")
	c, err := New(core.Config{Extra: map[string]string{"command": exe, "label": "notes", "list_tool": "list_meetings", "fetch_tool": "get_transcript"}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	refs, err := c.List(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 1 || refs[0].SourceID != "a1" || refs[0].Title != "Weekly sync" || refs[0].SourceRev == "" {
		t.Fatalf("refs = %+v", refs)
	}
	tr, err := c.Fetch(ctx, refs[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Utterances) != 2 || tr.Utterances[0].Speaker != "Alice" || tr.Utterances[1].Text != "Hi Alice, ready when you are." {
		t.Fatalf("utterances = %+v", tr.Utterances)
	}
	if c.Name() != "mcp-notes" || tr.Source != "mcp-notes" {
		t.Errorf("source %q / %q, want mcp-notes", c.Name(), tr.Source)
	}
	if tr.Title != "Weekly sync" || !tr.StartedAt.Equal(time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("title %q started %s: want them from the list", tr.Title, tr.StartedAt)
	}
	if _, err := c.Fetch(ctx, core.Ref{SourceID: "broken"}); err == nil || !strings.Contains(err.Error(), "meeting not found") {
		t.Errorf("isError result: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
}

// httpFake answers over Streamable HTTP as an event stream, with a session
// that it forgets once (404), to check the client starts a new one.
func httpFake(t *testing.T, inits, forget *atomic.Int32) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		raw, _ := io.ReadAll(r.Body)
		json.Unmarshal(raw, &req)
		if bytes.Contains(raw, []byte(`"params":null`)) { // as real servers do
			http.Error(w, `{"jsonrpc":"2.0","error":{"code":-32700,"message":"Parse error: Invalid JSON-RPC message"},"id":null}`, http.StatusBadRequest)
			return
		}
		session := fmt.Sprintf("s%d", inits.Load())
		if req.Method == "initialize" {
			inits.Add(1)
			w.Header().Set("Mcp-Session-Id", fmt.Sprintf("s%d", inits.Load()))
		} else if got := r.Header.Get("Mcp-Session-Id"); got != session {
			t.Errorf("%s: Mcp-Session-Id %q, want %q", req.Method, got, session)
		}
		if req.Method == "tools/call" && forget.Load() > 0 {
			forget.Add(-1)
			http.Error(w, "unknown session", http.StatusNotFound)
			return
		}
		if len(req.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": answer(req.Method, req.Params)})
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, ": comment\nevent: message\ndata: %s\n\n", b)
	}))
}

func TestHTTPEventStreamAndSession(t *testing.T) {
	var inits, forget atomic.Int32
	srv := httpFake(t, &inits, &forget)
	defer srv.Close()
	c, err := New(core.Config{BaseURL: srv.URL, HTTP: srv.Client(), Extra: map[string]string{"list_tool": "list_meetings", "fetch_tool": "get_transcript"}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	refs, err := c.List(ctx, time.Time{})
	if err != nil || len(refs) != 1 {
		t.Fatalf("List: %v %+v", err, refs)
	}
	forget.Store(1)
	tr, err := c.Fetch(ctx, refs[0])
	if err != nil {
		t.Fatalf("Fetch after the session expired: %v", err)
	}
	if len(tr.Utterances) != 2 {
		t.Errorf("utterances = %+v", tr.Utterances)
	}
	if inits.Load() != 2 {
		t.Errorf("initialize ran %d times, want 2 (once more after the 404)", inits.Load())
	}
}

func TestWriteToolsRefused(t *testing.T) {
	for _, tool := range []string{"delete_meeting", "sendEmail", "create-note", "update"} {
		if _, err := New(core.Config{BaseURL: "https://example.invalid/mcp", Extra: map[string]string{"list_tool": tool, "fetch_tool": "get_transcript"}}); err == nil {
			t.Errorf("list_tool %q accepted", tool)
		}
	}
	for _, tool := range []string{"list_meetings", "get_transcript", "search", "settings_list", "addressbook"} {
		if isWriteTool(tool) {
			t.Errorf("read tool %q looks like a write tool", tool)
		}
	}
	// Annotated as destructive by the server.
	var inits, forget atomic.Int32
	srv := httpFake(t, &inits, &forget)
	defer srv.Close()
	c, err := New(core.Config{BaseURL: srv.URL, HTTP: srv.Client(), Extra: map[string]string{"list_tool": "list_meetings", "fetch_tool": "export_meeting"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.List(context.Background(), time.Time{}); err == nil || !strings.Contains(err.Error(), "write tool") {
		t.Errorf("destructive fetch tool: %v", err)
	}
	c2, _ := New(core.Config{BaseURL: srv.URL, HTTP: srv.Client(), Extra: map[string]string{"list_tool": "list_meetings", "fetch_tool": "get_recording"}})
	if _, err := c2.List(context.Background(), time.Time{}); err == nil || !strings.Contains(err.Error(), "no tool") {
		t.Errorf("missing tool: %v", err)
	}
}

func TestMissingToolsListsTheServersTools(t *testing.T) {
	var inits, forget atomic.Int32
	srv := httpFake(t, &inits, &forget)
	defer srv.Close()
	c, err := New(core.Config{BaseURL: srv.URL, HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.List(context.Background(), time.Time{})
	if err == nil || !strings.Contains(err.Error(), "list_meetings, get_transcript, export_meeting") {
		t.Errorf("List without tools: %v", err)
	}
}

func TestSettings(t *testing.T) {
	base := map[string]string{"list_tool": "l", "fetch_tool": "f"}
	with := func(kv ...string) core.Config {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return core.Config{Extra: m}
	}
	bad := []core.Config{
		with(),                                // no transport
		with("url", "http://example.com/mcp"), // plain http off loopback
		with("url", "https://a.example/mcp", "command", "x"), // both
		with("url", "https://a.example/mcp", "list_args", "[1]"),
		with("url", "https://a.example/mcp", "label", "Granola MCP"),
	}
	for i, cfg := range bad {
		if _, err := New(cfg); err == nil {
			t.Errorf("case %d accepted: %v", i, cfg.Extra)
		}
	}
	for _, u := range []string{"https://a.example/mcp", "http://127.0.0.1:9000/mcp", "http://localhost:9000/mcp"} {
		if _, err := New(with("url", u)); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
}
