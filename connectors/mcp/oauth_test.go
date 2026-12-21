package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/doluz/meeting-codec/connectors/internal/core"
)

// vendor is a fake notetaker: an authorization server on one origin and an
// MCP server on another, as the real ones are (for example a separate
// mcp-auth host). The MCP server answers only with a live access token.
type vendor struct {
	t      *testing.T
	as, rs *httptest.Server

	mu         sync.Mutex
	clients    map[string]string // client_id -> registered redirect
	challenge  string
	resource   string
	scope      string
	code       string
	access     map[string]bool
	refresh    string
	n          int
	refreshes  int
	failRefr   bool
	badIss     bool
	wrongState bool
	mcpCalls   int
}

func newVendor(t *testing.T) *vendor {
	v := &vendor{t: t, clients: map[string]string{}, access: map[string]bool{}}
	v.as = httptest.NewServer(http.HandlerFunc(v.serveAS))
	v.rs = httptest.NewServer(http.HandlerFunc(v.serveRS))
	t.Cleanup(func() { v.as.Close(); v.rs.Close() })
	return v
}

func (v *vendor) mcpURL() string { return v.rs.URL + "/mcp" }

func (v *vendor) serveAS(w http.ResponseWriter, r *http.Request) {
	v.mu.Lock()
	defer v.mu.Unlock()
	switch r.URL.Path {
	case "/.well-known/oauth-authorization-server":
		json.NewEncoder(w).Encode(map[string]any{
			"issuer": v.as.URL, "authorization_endpoint": v.as.URL + "/authorize", "token_endpoint": v.as.URL + "/token",
			"registration_endpoint": v.as.URL + "/register", "code_challenge_methods_supported": []string{"S256"},
			"scopes_supported": []string{"meetings:read", "offline_access"}, "authorization_response_iss_parameter_supported": true,
		})
	case "/register":
		var reg struct {
			RedirectURIs []string `json:"redirect_uris"`
			AuthMethod   string   `json:"token_endpoint_auth_method"`
		}
		json.NewDecoder(r.Body).Decode(&reg)
		if len(reg.RedirectURIs) != 1 || !strings.HasPrefix(reg.RedirectURIs[0], "http://127.0.0.1:") || reg.AuthMethod != "none" {
			v.t.Errorf("register: %+v", reg)
		}
		id := fmt.Sprintf("client-%d", len(v.clients)+1)
		v.clients[id] = reg.RedirectURIs[0]
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"client_id": id, "token_endpoint_auth_method": "none"})
	case "/authorize":
		q := r.URL.Query()
		redirect := q.Get("redirect_uri")
		if v.clients[q.Get("client_id")] != redirect || q.Get("code_challenge_method") != "S256" || q.Get("response_type") != "code" {
			http.Error(w, "bad authorize request", http.StatusBadRequest)
			return
		}
		v.challenge, v.resource, v.scope = q.Get("code_challenge"), q.Get("resource"), q.Get("scope")
		v.code = "code-xyz"
		state, iss := q.Get("state"), v.as.URL
		if v.wrongState {
			state = "forged"
		}
		if v.badIss {
			iss = "https://evil.example"
		}
		http.Redirect(w, r, redirect+"?"+url.Values{"code": {v.code}, "state": {state}, "iss": {iss}}.Encode(), http.StatusFound)
	case "/token":
		r.ParseForm()
		f := r.PostForm
		switch f.Get("grant_type") {
		case "authorization_code":
			sum := sha256.Sum256([]byte(f.Get("code_verifier")))
			if f.Get("code") != v.code || base64.RawURLEncoding.EncodeToString(sum[:]) != v.challenge ||
				f.Get("resource") != v.resource || v.clients[f.Get("client_id")] != f.Get("redirect_uri") {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
				return
			}
			v.code = "" // single use
		case "refresh_token":
			v.refreshes++
			if v.failRefr || f.Get("refresh_token") != v.refresh || f.Get("resource") != v.resource {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": "refresh token revoked"})
				return
			}
		default:
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		v.n++
		v.access = map[string]bool{fmt.Sprintf("at-%d", v.n): true} // older tokens stop working
		v.refresh = fmt.Sprintf("rt-%d", v.n)
		json.NewEncoder(w).Encode(map[string]any{"access_token": fmt.Sprintf("at-%d", v.n), "token_type": "Bearer",
			"refresh_token": v.refresh, "expires_in": 3600, "scope": v.scope})
	default:
		http.NotFound(w, r)
	}
}

func (v *vendor) serveRS(w http.ResponseWriter, r *http.Request) {
	v.mu.Lock()
	if r.URL.Path == "/.well-known/oauth-protected-resource/mcp" {
		json.NewEncoder(w).Encode(map[string]any{"resource": v.mcpURL(), "authorization_servers": []string{v.as.URL},
			"scopes_supported": []string{"meetings:read", "meetings:write"}})
		v.mu.Unlock()
		return
	}
	ok := v.access[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
	v.mcpCalls++
	v.mu.Unlock()
	if !ok {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+v.rs.URL+`/.well-known/oauth-protected-resource/mcp"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	json.NewDecoder(r.Body).Decode(&req)
	if len(req.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": answer(req.Method, req.Params)})
}

// browser follows the authorize redirect to the loopback callback, as a
// browser would after the user signs in.
func browser(t *testing.T) func(string) error {
	return func(u string) error {
		go func() {
			res, err := http.Get(u)
			if err != nil {
				t.Errorf("browser: %v", err)
				return
			}
			res.Body.Close()
		}()
		return nil
	}
}

func login(t *testing.T, v *vendor, dir string) (string, error) {
	return Login(context.Background(), LoginOptions{URL: v.mcpURL(), Label: "notes", Dir: dir, Open: browser(t), Timeout: 5 * time.Second})
}

func connector(t *testing.T, v *vendor) *Connector {
	c, err := New(core.Config{Extra: map[string]string{"url": v.mcpURL(), "label": "notes", "list_tool": "list_meetings", "fetch_tool": "get_transcript"}})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestLoginThenReadThenRefresh(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MEETING_CODEC_AUTH_DIR", dir)
	v := newVendor(t)

	// Without a sign-in the server refuses, and the error says how to sign in.
	_, err := connector(t, v).List(context.Background(), time.Time{})
	if !errors.Is(err, core.ErrAuth) || !strings.Contains(err.Error(), "mcodec login "+v.mcpURL()+" --label notes") {
		t.Fatalf("List before login: %v", err)
	}

	path, err := login(t, v, dir)
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if v.resource != v.mcpURL() {
		t.Errorf("resource = %q, want %q", v.resource, v.mcpURL())
	}
	if v.scope != "meetings:read offline_access" {
		t.Errorf("scope = %q: write scopes must be dropped and offline_access added", v.scope)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("token file %s: %v", path, err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 { // Windows has no POSIX modes
		t.Fatalf("token file %s: mode %v", path, st.Mode())
	}
	if st, _ := os.Stat(dir); runtime.GOOS != "windows" && st.Mode().Perm() != 0o700 && dir != filepath.Dir(path) {
		t.Errorf("token folder mode %v", st.Mode())
	}

	c := connector(t, v)
	refs, err := c.List(context.Background(), time.Time{})
	if err != nil || len(refs) != 1 {
		t.Fatalf("List after login: %v %+v", err, refs)
	}

	// The vendor revokes the access token: the connector refreshes once,
	// resends, and saves the rotated tokens.
	v.mu.Lock()
	v.access = map[string]bool{}
	v.mu.Unlock()
	tr, err := c.Fetch(context.Background(), refs[0])
	if err != nil || len(tr.Utterances) != 2 {
		t.Fatalf("Fetch after revoke: %v", err)
	}
	if v.refreshes != 1 {
		t.Errorf("refreshes = %d, want 1", v.refreshes)
	}
	tf, _ := loadToken(path)
	if tf.RefreshToken != "rt-2" || tf.AccessToken != "at-2" {
		t.Errorf("saved tokens not rotated: %+v", tf)
	}
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), "code-xyz") {
		t.Error("the authorization code was saved")
	}

	// A new connector refreshes before an expiring token is used.
	tf.Expiry = time.Now().Add(10 * time.Second)
	saveToken(path, tf)
	c2 := connector(t, v)
	if _, err := c2.List(context.Background(), time.Time{}); err != nil {
		t.Fatalf("List with an expiring token: %v", err)
	}
	if v.refreshes != 2 {
		t.Errorf("refreshes = %d, want 2", v.refreshes)
	}

	// The vendor revokes the refresh token too: the error says to sign in again.
	v.mu.Lock()
	v.access, v.failRefr = map[string]bool{}, true
	v.mu.Unlock()
	_, err = connector(t, v).List(context.Background(), time.Time{})
	if !errors.Is(err, core.ErrAuth) || !strings.Contains(err.Error(), "mcodec login") {
		t.Fatalf("List after the refresh token was revoked: %v", err)
	}

	// Logout deletes the file.
	if ok, err := Logout(dir, "notes", v.mcpURL()); !ok || err != nil {
		t.Fatalf("Logout: %v %v", ok, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("token file still there: %v", err)
	}
}

func TestLoginRefusesForgedAnswers(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(v *vendor)
		want string
	}{
		{"state", func(v *vendor) { v.wrongState = true }, "state"},
		{"issuer", func(v *vendor) { v.badIss = true }, "issuer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			v := newVendor(t)
			tc.set(v)
			_, err := login(t, v, dir)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Login: %v, want an error about %s", err, tc.want)
			}
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Errorf("a token was saved after a forged answer")
			}
		})
	}
}

func TestSavedSignInIsTiedToItsURL(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MEETING_CODEC_AUTH_DIR", dir)
	v := newVendor(t)
	if _, err := login(t, v, dir); err != nil {
		t.Fatal(err)
	}
	other := newVendor(t)
	c, err := New(core.Config{Extra: map[string]string{"url": other.mcpURL(), "label": "notes", "list_tool": "list_meetings", "fetch_tool": "get_transcript"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.List(context.Background(), time.Time{})
	if !errors.Is(err, core.ErrAuth) || !strings.Contains(err.Error(), "is for "+v.mcpURL()) {
		t.Fatalf("a token for one server was offered to another: %v", err)
	}
	if other.mcpCalls != 0 {
		t.Errorf("the other server was called %d times", other.mcpCalls)
	}
}

func TestLoginChecksMetadata(t *testing.T) {
	// The resource metadata names a resource on another host.
	rs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/.well-known/") {
			json.NewEncoder(w).Encode(map[string]any{"resource": "https://elsewhere.example/mcp", "authorization_servers": []string{"https://as.example"}})
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer rs.Close()
	_, err := Login(context.Background(), LoginOptions{URL: rs.URL + "/mcp", Dir: t.TempDir(), Timeout: time.Second})
	if err == nil || !strings.Contains(err.Error(), "elsewhere.example") {
		t.Fatalf("Login: %v", err)
	}

	// A server that needs no sign-in says so.
	open := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) }))
	defer open.Close()
	_, err = Login(context.Background(), LoginOptions{URL: open.URL + "/mcp", Dir: t.TempDir(), Timeout: time.Second})
	if err == nil || !strings.Contains(err.Error(), "no login needed") {
		t.Fatalf("Login to an open server: %v", err)
	}
}

func TestPickScopeAndChallenge(t *testing.T) {
	rm := &resourceMeta{ScopesSupported: []string{"profile", "email", "meetings.upload", "askfred.read", "askfred.write"}}
	sm := &serverMeta{}
	if got := pickScope("", "", rm, sm); got != "profile email askfred.read" {
		t.Errorf("pickScope = %q", got)
	}
	if got := pickScope("custom", "", rm, sm); got != "custom" {
		t.Errorf("configured scope not used: %q", got)
	}
	if got := pickScope("", "a:read b:write", rm, &serverMeta{ScopesSupported: []string{"offline_access"}}); got != "a:read offline_access" {
		t.Errorf("challenge scope = %q", got)
	}
	meta, scope := challenge(`Bearer error="invalid_token", resource_metadata="https://x.example/.well-known/oauth-protected-resource", scope="a b"`)
	if meta != "https://x.example/.well-known/oauth-protected-resource" || scope != "a b" {
		t.Errorf("challenge = %q %q", meta, scope)
	}
	if got := serverMetaURLs("https://api.fireflies.ai/"); got[0] != "https://api.fireflies.ai/.well-known/oauth-authorization-server" {
		t.Errorf("serverMetaURLs = %v", got)
	}
	if got := serverMetaURLs("https://id.example/tenant1"); got[0] != "https://id.example/.well-known/oauth-authorization-server/tenant1" || len(got) != 3 {
		t.Errorf("serverMetaURLs with a path = %v", got)
	}
}
