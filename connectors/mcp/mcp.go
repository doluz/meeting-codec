// Package mcp reads meetings through a Model Context Protocol server that a
// meeting tool already runs (many notetakers publish one). It is an MCP
// client: it calls one tool to list meetings and one to fetch a meeting's
// transcript, and turns the result into the codec's transcript shape with
// the same parsers that read files.
//
// Flow:
//
//  1. Connect: Streamable HTTP to Extra["url"] (POST JSON-RPC; the answer is
//     JSON or a text/event-stream), or a local server started from
//     Extra["command"] and spoken to over stdio, one JSON message per line.
//  2. initialize, then notifications/initialized, then tools/list. The two
//     configured tools must exist and must not be write tools: a tool whose
//     annotations say readOnlyHint false or destructiveHint true, or whose
//     name starts with a write verb (create, delete, send, ...), is refused.
//     No other tool is ever called.
//  3. List: call list_tool with list_args, read the array of meetings from
//     the result, follow a next-cursor field page by page, filter by since.
//  4. Fetch: call fetch_tool with {id_arg: meeting id} plus fetch_args. A
//     JSON result goes through the JSON transcript reader; text goes through
//     the plain-text reader (timed lines, "Name: text", Otter, Meet, VTT).
//
// A tool result is read from structuredContent when the server sends it,
// else from its text content, parsed as JSON when it is JSON.
//
// Settings (Config.Extra), all optional except one transport and the tools:
//
//	label        names this server, so two servers stay separate sources:
//	             label "granola" makes the source "mcp-granola" (deletions are
//	             checked per source, so give every server its own label)
//	url          Streamable HTTP endpoint (https, or http on loopback)
//	command      local stdio server, split on spaces ("npx -y some-server")
//	list_tool    tool that lists meetings (required; when it or fetch_tool
//	             is missing, List fails with the server's tool names)
//	list_args    JSON object sent to list_tool on every page
//	items        dotted path to the meetings array; default: the first of
//	             meetings, items, notes, documents, transcripts, results,
//	             data, or the result itself when it is an array
//	id_field     default: id, meeting_id, meetingId, note_id, document_id, uuid
//	title_field  default: title, name, meeting_title, subject
//	start_field  default: started_at, start_time, startTime, start, date,
//	             created_at, createdAt
//	rev_field    default: updated_at, updatedAt, modified_at, version;
//	             else a hash of the listed item
//	url_field    default: url, meeting_url, link
//	cursor_field dotted path to the next cursor; default: next_cursor,
//	             nextCursor, cursor, next_page_token, nextPageToken
//	cursor_arg   argument that carries the cursor; default: cursor
//	fetch_tool   tool that returns one meeting's transcript (required)
//	id_arg       argument that carries the meeting id; default: id
//	fetch_args   JSON object merged into every fetch_tool call
//
// Config.APIKey (MEETING_CODEC_MCP_TOKEN) is sent as a bearer token on the
// HTTP transport only, and only to the url's origin. Without it, a sign-in
// saved by Login (`mcodec login`, see oauth.go) is used and refreshed.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/doluz/meeting-codec/connectors/internal/core"
	"github.com/doluz/meeting-codec/format"
	"github.com/doluz/meeting-codec/ingest"
)

const name = "mcp"

// Protocol versions this client speaks, newest first.
var protocolVersions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

const maxPages = 1000

var writeVerbs = []string{"create", "update", "delete", "remove", "send", "post", "write", "set", "add", "edit", "patch", "put", "upload", "share", "invite", "move", "archive", "rename", "cancel", "schedule"}

// isWriteTool reports a tool name that starts with a verb that changes data
// ("delete_meeting", "sendEmail", "create-note"); such tools are never called.
func isWriteTool(tool string) bool {
	low := strings.ToLower(tool)
	for _, v := range writeVerbs {
		if !strings.HasPrefix(low, v) {
			continue
		}
		if len(tool) == len(v) {
			return true
		}
		next := tool[len(v)]
		if next == '_' || next == '-' || next == '.' || (next >= 'A' && next <= 'Z') {
			return true
		}
	}
	return false
}

type profile struct {
	listTool, fetchTool, itemsPath, idArg, cursorArg, cursorPath string
	listArgs, fetchArgs                                          map[string]any
	idFields, titleFields, startFields, revFields, urlFields     []string
}

// Connector is an MCP client for one server.
type Connector struct {
	cfg  core.Config
	prof profile
	name string // "mcp" or "mcp-<label>"

	mu    sync.Mutex
	t     transport
	ready bool
}

// New checks the settings. It does not connect.
func New(cfg core.Config) (*Connector, error) {
	p := profile{
		listTool:   cfg.Get("list_tool", ""),
		fetchTool:  cfg.Get("fetch_tool", ""),
		itemsPath:  cfg.Get("items", ""),
		idArg:      cfg.Get("id_arg", "id"),
		cursorArg:  cfg.Get("cursor_arg", "cursor"),
		cursorPath: cfg.Get("cursor_field", ""),
	}
	for _, tool := range []string{p.listTool, p.fetchTool} {
		if isWriteTool(tool) {
			return nil, fmt.Errorf("%s: %q looks like a write tool; only read tools are called", name, tool)
		}
	}
	var err error
	if p.listArgs, err = jsonObject(cfg.Get("list_args", "")); err != nil {
		return nil, fmt.Errorf("%s: list_args: %w", name, err)
	}
	if p.fetchArgs, err = jsonObject(cfg.Get("fetch_args", "")); err != nil {
		return nil, fmt.Errorf("%s: fetch_args: %w", name, err)
	}
	fields := func(key string, def ...string) []string {
		if v := cfg.Get(key, ""); v != "" {
			return []string{v}
		}
		return def
	}
	p.idFields = fields("id_field", "id", "meeting_id", "meetingId", "note_id", "document_id", "uuid")
	p.titleFields = fields("title_field", "title", "name", "meeting_title", "subject")
	p.startFields = fields("start_field", "started_at", "start_time", "startTime", "start", "date", "created_at", "createdAt")
	p.revFields = fields("rev_field", "updated_at", "updatedAt", "modified_at", "version")
	p.urlFields = fields("url_field", "url", "meeting_url", "link")

	u, cmd := cfg.Get("url", cfg.BaseURL), cfg.Get("command", "")
	switch {
	case u != "" && cmd != "":
		return nil, fmt.Errorf("%s: set url or command, not both", name)
	case u == "" && cmd == "":
		return nil, fmt.Errorf("%s: set url (a Streamable HTTP endpoint) or command (a local stdio server)", name)
	case u != "":
		if err := checkURL(u, cfg.HTTP != nil); err != nil {
			return nil, err
		}
	}
	src := name
	if l := cfg.Get("label", ""); l != "" {
		if !labelRe.MatchString(l) {
			return nil, fmt.Errorf("%s: label %q: use lowercase letters, digits and dashes", name, l)
		}
		src = name + "-" + l
	}
	return &Connector{cfg: cfg, prof: p, name: src}, nil
}

var labelRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// Name returns "mcp", or "mcp-<label>" when a label is set.
func (c *Connector) Name() string { return c.name }

// Close stops a local server. It is safe to call more than once.
func (c *Connector) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ready = false
	if c.t == nil {
		return nil
	}
	err := c.t.close()
	c.t = nil
	return err
}

// Tools returns the server's tool names, for choosing list_tool and fetch_tool.
func (c *Connector) Tools(ctx context.Context) ([]string, error) {
	t, err := c.transport()
	if err != nil {
		return nil, err
	}
	tools, err := c.handshake(ctx, t)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(tools))
	for _, tl := range tools {
		out = append(out, tl.Name)
	}
	return out, nil
}

// List returns meetings that started at or after since, newest first.
func (c *Connector) List(ctx context.Context, since time.Time) ([]core.Ref, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if err := c.ensure(ctx); err != nil {
		return nil, err
	}
	var refs []core.Ref
	seen := map[string]bool{}
	cursor := ""
	for page := 0; ; page++ {
		if page >= maxPages {
			return nil, fmt.Errorf("%s: more than %d pages; stopping", name, maxPages)
		}
		args := clone(c.prof.listArgs)
		if cursor != "" {
			args[c.prof.cursorArg] = cursor
		}
		res, err := c.callTool(ctx, c.prof.listTool, args)
		if err != nil {
			return nil, err
		}
		v, _, err := resultValue(res)
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", name, c.prof.listTool, err)
		}
		if v == nil {
			return nil, fmt.Errorf("%s: %s answered with text, not JSON; this server cannot be listed", name, c.prof.listTool)
		}
		items, ok := c.items(v)
		if !ok {
			return nil, fmt.Errorf("%s: %s: no meetings array in the result (set items)", name, c.prof.listTool)
		}
		for _, it := range items {
			m, ok := it.(map[string]any)
			if !ok {
				continue
			}
			id := scalar(pick(m, c.prof.idFields))
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			start := core.ParseTime(scalar(pick(m, c.prof.startFields)))
			if !core.After(start, since) {
				continue
			}
			rev := scalar(pick(m, c.prof.revFields))
			if rev == "" {
				rev = core.HashRev(m)
			}
			refs = append(refs, core.Ref{SourceID: id, Title: scalar(pick(m, c.prof.titleFields)), StartedAt: start, SourceRev: rev})
		}
		next := c.next(v)
		if next == "" || next == cursor {
			break
		}
		cursor = next
	}
	core.SortNewestFirst(refs)
	return refs, nil
}

// Fetch calls fetch_tool for one meeting and parses its transcript.
func (c *Connector) Fetch(ctx context.Context, ref core.Ref) (*format.Transcript, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if err := c.ensure(ctx); err != nil {
		return nil, err
	}
	args := clone(c.prof.fetchArgs)
	args[c.prof.idArg] = ref.SourceID
	res, err := c.callTool(ctx, c.prof.fetchTool, args)
	if err != nil {
		return nil, err
	}
	v, text, err := resultValue(res)
	if err != nil {
		return nil, fmt.Errorf("%s: %s %s: %w", name, c.prof.fetchTool, ref.SourceID, err)
	}
	var tr *format.Transcript
	if v != nil {
		raw, _ := json.Marshal(v)
		tr, err = ingest.Parse("transcript.json", raw)
	} else {
		tr, err = ingest.Parse("transcript.txt", []byte(text))
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %s %s: %w", name, c.prof.fetchTool, ref.SourceID, err)
	}
	if m, ok := v.(map[string]any); ok && tr.URL == "" {
		tr.URL = scalar(pick(m, c.prof.urlFields))
	}
	tr.Source, tr.SourceID, tr.SourceRev = c.name, ref.SourceID, ref.SourceRev
	if tr.Title == "" {
		tr.Title = ref.Title
	}
	if tr.StartedAt.IsZero() {
		tr.StartedAt = ref.StartedAt
	}
	tr.Payload = append(json.RawMessage(nil), res...)
	if tr.Utterances == nil {
		tr.Utterances = []format.Utterance{}
	}
	return tr, nil
}

// --- protocol ---

type tool struct {
	Name        string `json:"name"`
	Annotations struct {
		ReadOnly    *bool `json:"readOnlyHint"`
		Destructive *bool `json:"destructiveHint"`
	} `json:"annotations"`
}

func (c *Connector) transport() (transport, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.t != nil {
		return c.t, nil
	}
	if cmd := c.cfg.Get("command", ""); cmd != "" {
		t, err := startStdio(strings.Fields(cmd))
		if err != nil {
			return nil, err
		}
		c.t = t
		return t, nil
	}
	u := c.cfg.Get("url", c.cfg.BaseURL)
	cl := core.NewClient(name, c.cfg, u)
	h := &httpTransport{c: cl, hint: c.loginHint(u)}
	if c.cfg.APIKey != "" {
		cl.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	} else {
		tok, err := c.savedSignIn(u)
		if err != nil {
			return nil, err
		}
		if tok != nil {
			cl.Auth, h.oauth = tok.get, tok
		}
	}
	c.t = h
	return c.t, nil
}

func (c *Connector) loginHint(u string) string {
	if l := c.cfg.Get("label", ""); l != "" {
		return fmt.Sprintf("sign in with: mcodec login %s --label %s", u, l)
	}
	return "sign in with: mcodec login " + u
}

// savedSignIn loads the token file that `mcodec login` saved for this
// server, or returns nil when there is none.
func (c *Connector) savedSignIn(u string) (*oauthToken, error) {
	path := tokenPath(AuthDir(), c.cfg.Get("label", ""), u)
	tf, err := loadToken(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !sameURL(tf.URL, u) {
		return nil, fmt.Errorf("%s: %w: the saved sign-in %s is for %s, not %s; %s", name, core.ErrAuth, path, tf.URL, u, c.loginHint(u))
	}
	hc := c.cfg.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	return &oauthToken{path: path, tf: tf, hc: hc, hint: c.loginHint(u), now: time.Now}, nil
}

// ensure connects, initializes and checks the two tools once per connector.
func (c *Connector) ensure(ctx context.Context) error {
	c.mu.Lock()
	ready := c.ready
	c.mu.Unlock()
	if ready {
		return nil
	}
	t, err := c.transport()
	if err != nil {
		return err
	}
	tools, err := c.handshake(ctx, t)
	if err != nil {
		return err
	}
	if c.prof.listTool == "" || c.prof.fetchTool == "" {
		return fmt.Errorf("%s: set list_tool (lists meetings) and fetch_tool (returns one transcript); the server has: %s", name, strings.Join(names(tools), ", "))
	}
	have := map[string]tool{}
	for _, tl := range tools {
		have[tl.Name] = tl
	}
	for _, want := range []string{c.prof.listTool, c.prof.fetchTool} {
		tl, ok := have[want]
		if !ok {
			return fmt.Errorf("%s: the server has no tool %q (it has: %s)", name, want, strings.Join(names(tools), ", "))
		}
		if a := tl.Annotations; (a.ReadOnly != nil && !*a.ReadOnly) || (a.Destructive != nil && *a.Destructive) {
			return fmt.Errorf("%s: the server marks %q as a write tool; only read tools are called", name, want)
		}
	}
	c.mu.Lock()
	c.ready = true
	c.mu.Unlock()
	return nil
}

func (c *Connector) handshake(ctx context.Context, t transport) ([]tool, error) {
	res, err := t.call(ctx, "initialize", map[string]any{
		"protocolVersion": protocolVersions[0],
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "meeting-codec", "version": strings.TrimPrefix(core.UserAgent(), "meeting-codec/")},
	})
	if err != nil {
		return nil, err
	}
	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if err := json.Unmarshal(res, &init); err != nil {
		return nil, fmt.Errorf("%s: initialize: %w", name, err)
	}
	if !contains(protocolVersions, init.ProtocolVersion) {
		return nil, fmt.Errorf("%s: server speaks protocol %q; this client speaks %s", name, init.ProtocolVersion, strings.Join(protocolVersions, ", "))
	}
	t.setVersion(init.ProtocolVersion)
	if err := t.notify(ctx, "notifications/initialized", nil); err != nil {
		return nil, err
	}
	var tools []tool
	cursor := ""
	for page := 0; page < maxPages; page++ {
		var params map[string]any
		if cursor != "" {
			params = map[string]any{"cursor": cursor}
		}
		res, err := t.call(ctx, "tools/list", params)
		if err != nil {
			return nil, err
		}
		var out struct {
			Tools      []tool `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := json.Unmarshal(res, &out); err != nil {
			return nil, fmt.Errorf("%s: tools/list: %w", name, err)
		}
		tools = append(tools, out.Tools...)
		if out.NextCursor == "" || out.NextCursor == cursor {
			break
		}
		cursor = out.NextCursor
	}
	return tools, nil
}

func (c *Connector) callTool(ctx context.Context, tool string, args map[string]any) (json.RawMessage, error) {
	c.mu.Lock()
	t := c.t
	c.mu.Unlock()
	if t == nil {
		return nil, fmt.Errorf("%s: not connected", name)
	}
	res, err := t.call(ctx, "tools/call", map[string]any{"name": tool, "arguments": args})
	if errors.Is(err, errSessionGone) {
		// The server dropped the HTTP session: start a new one and retry once.
		c.mu.Lock()
		c.ready = false
		c.mu.Unlock()
		if err := c.ensure(ctx); err != nil {
			return nil, err
		}
		res, err = t.call(ctx, "tools/call", map[string]any{"name": tool, "arguments": args})
	}
	if err != nil {
		return nil, err
	}
	var r struct {
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(res, &r); err != nil {
		return nil, fmt.Errorf("%s: %s: %w", name, tool, err)
	}
	if r.IsError {
		_, text, _ := resultValue(res)
		return nil, fmt.Errorf("%s: %s reported an error: %s", name, tool, core.Excerpt([]byte(text), c.cfg.APIKey))
	}
	return res, nil
}

// resultValue reads a tools/call result: structuredContent when present,
// else the text content, decoded when it is JSON. v is nil for plain text.
func resultValue(res json.RawMessage) (v any, text string, err error) {
	var r struct {
		Structured json.RawMessage `json:"structuredContent"`
		Content    []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(res, &r); err != nil {
		return nil, "", err
	}
	if len(r.Structured) > 0 && !bytes.Equal(r.Structured, []byte("null")) {
		return decode(r.Structured)
	}
	var parts []string
	for _, c := range r.Content {
		if c.Type == "text" {
			parts = append(parts, c.Text)
		}
	}
	text = strings.Join(parts, "\n")
	if t := strings.TrimSpace(text); t != "" && (t[0] == '{' || t[0] == '[') && json.Valid([]byte(t)) {
		return decode([]byte(t))
	}
	if strings.TrimSpace(text) == "" {
		return nil, "", errors.New("empty result")
	}
	return nil, text, nil
}

func decode(b []byte) (any, string, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, "", err
	}
	return v, string(b), nil
}

func (c *Connector) items(v any) ([]any, bool) {
	if c.prof.itemsPath != "" {
		a, ok := path(v, c.prof.itemsPath).([]any)
		return a, ok
	}
	if a, ok := v.([]any); ok {
		return a, true
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, false
	}
	for _, k := range []string{"meetings", "items", "notes", "documents", "transcripts", "results", "data"} {
		if a, ok := m[k].([]any); ok {
			return a, true
		}
		if inner, ok := m[k].(map[string]any); ok { // {"data": {"meetings": [...]}}
			for _, k2 := range []string{"meetings", "items", "notes", "documents", "transcripts", "results"} {
				if a, ok := inner[k2].([]any); ok {
					return a, true
				}
			}
		}
	}
	return nil, false
}

func (c *Connector) next(v any) string {
	if c.prof.cursorPath != "" {
		return scalar(path(v, c.prof.cursorPath))
	}
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	for _, k := range []string{"next_cursor", "nextCursor", "cursor", "next_page_token", "nextPageToken"} {
		if s := scalar(m[k]); s != "" {
			return s
		}
	}
	if p, ok := m["pagination"].(map[string]any); ok {
		for _, k := range []string{"next_cursor", "nextCursor", "cursor"} {
			if s := scalar(p[k]); s != "" {
				return s
			}
		}
	}
	return ""
}

// --- transports ---

var errSessionGone = errors.New("MCP session expired")

type transport interface {
	call(ctx context.Context, method string, params any) (json.RawMessage, error)
	notify(ctx context.Context, method string, params any) error
	setVersion(v string)
	close() error
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  any             `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func rpcErr(m *rpcMessage, method string) error {
	if m.Error != nil {
		return fmt.Errorf("%s: %s: server error %d: %s", name, method, m.Error.Code, m.Error.Message)
	}
	if len(m.Result) == 0 {
		return fmt.Errorf("%s: %s: answer has no result", name, method)
	}
	return nil
}

// httpTransport is Streamable HTTP: every message is one POST. Requests use
// id 1: each POST carries exactly one request, so ids never overlap.
type httpTransport struct {
	c       *core.Client
	oauth   *oauthToken // nil without a saved sign-in
	hint    string      // how to sign in, for a 401
	mu      sync.Mutex
	session string
	version string
}

func (h *httpTransport) setVersion(v string) {
	h.mu.Lock()
	h.version = v
	h.mu.Unlock()
}

func (h *httpTransport) headers(method string) http.Header {
	h.mu.Lock()
	defer h.mu.Unlock()
	hd := http.Header{"Accept": {"application/json, text/event-stream"}}
	if method == "initialize" {
		h.session = "" // a new handshake starts a new session
		return hd
	}
	if h.session != "" {
		hd.Set("Mcp-Session-Id", h.session)
	}
	if h.version != "" {
		hd.Set("MCP-Protocol-Version", h.version)
	}
	return hd
}

func (h *httpTransport) post(ctx context.Context, msg rpcMessage) (*core.Response, error) {
	hd := h.headers(msg.Method)
	resp, err := h.c.Do(ctx, core.Request{Method: http.MethodPost, Body: msg, Header: hd})
	if err != nil && core.HasStatus(err, http.StatusUnauthorized) {
		if h.oauth != nil && h.oauth.reject() { // refresh once and resend
			resp, err = h.c.Do(ctx, core.Request{Method: http.MethodPost, Body: msg, Header: hd})
		}
		if err != nil && core.HasStatus(err, http.StatusUnauthorized) && h.c.Header.Get("Authorization") == "" {
			err = fmt.Errorf("%w; %s", err, h.hint)
		}
	}
	if err != nil && hd.Get("Mcp-Session-Id") != "" && core.HasStatus(err, http.StatusNotFound) {
		return nil, errSessionGone
	}
	return resp, err
}

func (h *httpTransport) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	resp, err := h.post(ctx, rpcMessage{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: method, Params: omitNull(params)})
	if err != nil {
		return nil, err
	}
	if method == "initialize" {
		if s := resp.Header.Get("Mcp-Session-Id"); s != "" {
			h.mu.Lock()
			h.session = s
			h.mu.Unlock()
		}
	}
	m, err := readAnswer(resp)
	if err != nil {
		return nil, fmt.Errorf("%s: %s: %w", name, method, err)
	}
	if err := rpcErr(m, method); err != nil {
		return nil, err
	}
	return m.Result, nil
}

func (h *httpTransport) notify(ctx context.Context, method string, params any) error {
	_, err := h.post(ctx, rpcMessage{JSONRPC: "2.0", Method: method, Params: omitNull(params)})
	return err
}

func (h *httpTransport) close() error { return nil }

// readAnswer finds the response in a JSON body or an event stream.
func readAnswer(resp *core.Response) (*rpcMessage, error) {
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if !strings.HasPrefix(ct, "text/event-stream") {
		var m rpcMessage
		if err := json.Unmarshal(resp.Body, &m); err != nil {
			return nil, fmt.Errorf("decode answer: %w", err)
		}
		return &m, nil
	}
	// Server-sent events: data lines of one event are joined with newlines;
	// the answer is the first event that carries a result or an error.
	var data []string
	flush := func() *rpcMessage {
		defer func() { data = data[:0] }()
		if len(data) == 0 {
			return nil
		}
		var m rpcMessage
		if json.Unmarshal([]byte(strings.Join(data, "\n")), &m) != nil {
			return nil
		}
		if len(m.Result) > 0 || m.Error != nil {
			return &m
		}
		return nil
	}
	sc := bufio.NewScanner(bytes.NewReader(resp.Body))
	sc.Buffer(make([]byte, 1<<16), 1<<28)
	for sc.Scan() {
		l := strings.TrimRight(sc.Text(), "\r")
		switch {
		case l == "":
			if m := flush(); m != nil {
				return m, nil
			}
		case strings.HasPrefix(l, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(l, "data:"), " "))
		}
	}
	if m := flush(); m != nil {
		return m, nil
	}
	return nil, errors.New("event stream ended without an answer")
}

// stdioTransport runs a local server and speaks newline-delimited JSON-RPC.
type stdioTransport struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	wmu    sync.Mutex
	mu     sync.Mutex
	nextID int64
	wait   map[string]chan *rpcMessage
	done   chan struct{}
	stderr *tail
	err    error
}

func startStdio(argv []string) (*stdioTransport, error) {
	if len(argv) == 0 {
		return nil, fmt.Errorf("%s: empty command", name)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = os.Environ()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	t := &stdioTransport{cmd: cmd, stdin: stdin, wait: map[string]chan *rpcMessage{}, done: make(chan struct{}), stderr: &tail{max: 2048}}
	cmd.Stderr = t.stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("%s: start %s: %w", name, argv[0], err)
	}
	go t.read(stdout)
	return t, nil
}

func (s *stdioTransport) read(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<16), 1<<28)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var m rpcMessage
		if json.Unmarshal(line, &m) != nil {
			continue // servers sometimes log to stdout; skip what is not JSON-RPC
		}
		if m.Method != "" {
			if len(m.ID) > 0 { // a request from the server (ping, roots/list, ...)
				reply := map[string]any{"jsonrpc": "2.0", "id": m.ID}
				if m.Method == "ping" {
					reply["result"] = map[string]any{}
				} else {
					reply["error"] = map[string]any{"code": -32601, "message": "not supported by this client"}
				}
				s.write(reply)
			}
			continue
		}
		s.mu.Lock()
		ch := s.wait[string(m.ID)]
		delete(s.wait, string(m.ID))
		s.mu.Unlock()
		if ch != nil {
			ch <- &m
		}
	}
	s.mu.Lock()
	s.err = fmt.Errorf("%s: server exited", name)
	if t := strings.TrimSpace(s.stderr.String()); t != "" {
		s.err = fmt.Errorf("%s: server exited: %s", name, core.Excerpt([]byte(t), ""))
	}
	s.mu.Unlock()
	close(s.done)
}

func (s *stdioTransport) write(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_, err = s.stdin.Write(append(b, '\n'))
	return err
}

func (s *stdioTransport) setVersion(string) {}

func (s *stdioTransport) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	s.mu.Lock()
	if s.err != nil {
		err := s.err
		s.mu.Unlock()
		return nil, err
	}
	s.nextID++
	id := strconv.FormatInt(s.nextID, 10)
	ch := make(chan *rpcMessage, 1)
	s.wait[id] = ch
	s.mu.Unlock()
	if err := s.write(rpcMessage{JSONRPC: "2.0", ID: json.RawMessage(id), Method: method, Params: omitNull(params)}); err != nil {
		return nil, fmt.Errorf("%s: %s: %w", name, method, err)
	}
	select {
	case m := <-ch:
		if err := rpcErr(m, method); err != nil {
			return nil, err
		}
		return m.Result, nil
	case <-s.done:
		s.mu.Lock()
		defer s.mu.Unlock()
		return nil, s.err
	case <-ctx.Done():
		s.mu.Lock()
		delete(s.wait, id)
		s.mu.Unlock()
		// Tell the server to stop working on it.
		s.write(rpcMessage{JSONRPC: "2.0", Method: "notifications/cancelled", Params: map[string]any{"requestId": json.RawMessage(id)}})
		return nil, fmt.Errorf("%s: %w", name, ctx.Err())
	}
}

func (s *stdioTransport) notify(_ context.Context, method string, params any) error {
	return s.write(rpcMessage{JSONRPC: "2.0", Method: method, Params: omitNull(params)})
}

func (s *stdioTransport) close() error {
	s.stdin.Close()
	select {
	case <-s.done:
	case <-time.After(2 * time.Second):
		s.cmd.Process.Kill()
		<-s.done
	}
	s.cmd.Wait()
	return nil
}

// tail keeps the last max bytes written, for error messages.
type tail struct {
	mu  sync.Mutex
	max int
	b   []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = t.b[len(t.b)-t.max:]
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}

// --- helpers ---

// omitNull turns a typed nil (a nil map, say) into a plain nil, so params is
// left out of the message: servers reject "params": null as invalid JSON-RPC.
func omitNull(p any) any {
	if p == nil {
		return nil
	}
	switch v := reflect.ValueOf(p); v.Kind() {
	case reflect.Map, reflect.Pointer, reflect.Slice, reflect.Interface:
		if v.IsNil() {
			return nil
		}
	}
	return p
}

// checkURL allows https anywhere and http only on loopback, unless a test
// client is injected.
func checkURL(raw string, test bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("%s: bad url %q", name, raw)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		host := u.Hostname()
		if ip := net.ParseIP(host); test || host == "localhost" || (ip != nil && ip.IsLoopback()) {
			return nil
		}
		return fmt.Errorf("%s: url must be https (http only on localhost)", name)
	}
	return fmt.Errorf("%s: url must be https", name)
}

func jsonObject(s string) (map[string]any, error) {
	if strings.TrimSpace(s) == "" {
		return map[string]any{}, nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil, fmt.Errorf("want a JSON object: %w", err)
	}
	return m, nil
}

func clone(m map[string]any) map[string]any {
	out := make(map[string]any, len(m)+1)
	for k, v := range m {
		out[k] = v
	}
	return out
}

func pick(m map[string]any, keys []string) any {
	for _, k := range keys {
		if strings.Contains(k, ".") {
			if v := path(m, k); v != nil {
				return v
			}
			continue
		}
		if v, ok := m[k]; ok && v != nil {
			return v
		}
	}
	return nil
}

// path follows a dotted path through nested objects.
func path(v any, p string) any {
	for _, k := range strings.Split(p, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

func scalar(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	}
	return ""
}

func names(ts []tool) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.Name
	}
	return out
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}
