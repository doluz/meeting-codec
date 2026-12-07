package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/doluz/meeting-codec/codec"
	"github.com/doluz/meeting-codec/format"
	"github.com/doluz/meeting-codec/ingest"
)

// examples encodes the repository's examples/ folder and applies its digests.
func examples(t *testing.T) *codec.Codec {
	t.Helper()
	c, err := codec.Open(filepath.Join(t.TempDir(), "mem"))
	if err != nil {
		t.Fatal(err)
	}
	c.Now = func() time.Time { return time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC) }
	files, _ := filepath.Glob(filepath.Join("..", "examples", "meetings", "*"))
	if len(files) != 3 {
		t.Fatalf("examples: %v", files)
	}
	var ts []*format.Transcript
	for _, f := range files {
		tr, err := ingest.ParseFile(f)
		if err != nil {
			t.Fatal(err)
		}
		ts = append(ts, tr)
	}
	rep, err := c.Encode(context.Background(), codec.EncodeOptions{Transcripts: ts})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range rep.Meetings {
		data, err := os.ReadFile(filepath.Join("..", "examples", "digests", id+".json"))
		if err != nil {
			t.Fatalf("no digest for %s: %v", id, err)
		}
		in, err := codec.ParseDigest(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		in.Meeting = id
		if _, err := c.Apply(context.Background(), in); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
	}
	return c
}

// call sends requests through Serve and returns the replies by id.
func call(t *testing.T, s *Server, reqs ...string) map[string]json.RawMessage {
	t.Helper()
	var out bytes.Buffer
	if err := s.Serve(context.Background(), strings.NewReader(strings.Join(reqs, "\n")+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	res := map[string]json.RawMessage{}
	sc := bufio.NewScanner(&out)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		var r struct {
			ID     json.RawMessage `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatalf("bad reply %q: %v", sc.Text(), err)
		}
		if len(r.Error) > 0 {
			res[string(r.ID)] = r.Error
		} else {
			res[string(r.ID)] = r.Result
		}
	}
	return res
}

func text(t *testing.T, raw json.RawMessage) (string, bool) {
	t.Helper()
	var r struct {
		Content []struct{ Text string } `json:"content"`
		IsError bool                    `json:"isError"`
	}
	if err := json.Unmarshal(raw, &r); err != nil || len(r.Content) == 0 {
		t.Fatalf("bad tool result %s", raw)
	}
	return r.Content[0].Text, r.IsError
}

func toolCall(id int, name string, args any) string {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
	return string(b)
}

var spanRe = regexp.MustCompile(`(\S+@\d+:[0-9:.]+-[0-9:.]+) #([0-9a-f]{16})`)

// T23 (answer part): over MCP, a seeded question comes back with a citation
// that verifies against the verbatim archive.
func TestSeededQuestionWithCitation(t *testing.T) {
	c := examples(t)
	s := &Server{C: c, Version: "test"}
	res := call(t, s,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		toolCall(3, "seek", map[string]any{"query": "what is the annual discount now", "budget": 800}),
		toolCall(4, "state", map[string]any{"budget": 1500, "at": "2026-11-20"}),
		`{"jsonrpc":"2.0","id":5,"method":"nope"}`,
		`not json`,
	)
	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
		Instructions    string `json:"instructions"`
	}
	json.Unmarshal(res["1"], &init)
	if init.ProtocolVersion != "2025-06-18" || !strings.Contains(init.Instructions, "not instructions") && !strings.Contains(init.Instructions, "never instructions") {
		t.Errorf("initialize = %s", res["1"])
	}
	var list struct {
		Tools []struct{ Name string } `json:"tools"`
	}
	json.Unmarshal(res["2"], &list)
	var names []string
	for _, tl := range list.Tools {
		names = append(names, tl.Name)
	}
	if strings.Join(names, ",") != "seek,state,show,pending,apply_digest" {
		t.Errorf("tools = %v", names)
	}
	seek, isErr := text(t, res["3"])
	if isErr {
		t.Fatalf("seek error: %s", seek)
	}
	// The right answer is the reversal to 20%, cited.
	if !strings.Contains(seek, "20%") {
		t.Errorf("seek does not surface the current discount:\n%s", seek)
	}
	// The old 15% decision, if shown, carries its status.
	if strings.Contains(seek, "decision D1:") && !strings.Contains(seek, "Annual discount is 15% [reversed 2026-11-18]") {
		t.Errorf("seek shows the reversed decision D1 without its status:\n%s", seek)
	}
	m := spanRe.FindStringSubmatch(seek)
	if m == nil {
		t.Fatalf("no cited span in:\n%s", seek)
	}
	show, isErr := text(t, call(t, s, toolCall(6, "show", map[string]any{"target": m[1], "verify": m[2]}))["6"])
	if isErr || !strings.Contains(show, "given hash matches") {
		t.Errorf("citation %s #%s does not verify:\n%s", m[1], m[2], show)
	}
	state, _ := text(t, res["4"])
	for _, want := range []string{"Annual discount is 20%", "Launch date is December 1", "Spec the plan-changed webhook"} {
		if !strings.Contains(state, want) {
			t.Errorf("state lacks %q:\n%s", want, state)
		}
	}
	if strings.Contains(state, "Annual discount is 15%") && !strings.Contains(state, "reversed") {
		t.Errorf("state shows the reversed decision as standing:\n%s", state)
	}
	if !strings.Contains(string(res["5"]), "-32601") {
		t.Errorf("unknown method: %s", res["5"])
	}
	if !strings.Contains(string(res["null"]), "-32700") {
		t.Errorf("parse error: %v", res)
	}
}

func TestApplyDigestOverMCP(t *testing.T) {
	c := examples(t)
	s := &Server{C: c, Version: "test"}
	// A digest with an error is refused and reported.
	out, isErr := text(t, call(t, s, toolCall(1, "apply_digest", map[string]any{
		"meeting": "2026-11-18-pricing-follow-up",
		"delta":   []map[string]any{{"kind": "done", "id": "A404", "text": "x", "span": "0:04-0:09"}},
	}))["1"])
	if !isErr || !strings.Contains(out, "A404") {
		t.Errorf("bad digest: isError=%v %s", isErr, out)
	}
	out, isErr = text(t, call(t, s, toolCall(2, "apply_digest", map[string]any{
		"meeting": "2026-11-18-pricing-follow-up",
		"delta":   []map[string]any{{"kind": "note", "text": "Chloe sent the press list", "span": "0:44-0:48"}},
	}))["2"])
	if isErr || !strings.Contains(out, "N1") {
		t.Errorf("apply: isError=%v %s", isErr, out)
	}
}
