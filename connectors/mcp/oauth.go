package mcp

// OAuth sign-in for MCP servers that require it (the MCP authorization spec:
// OAuth 2.1 with PKCE, RFC 9728 protected-resource metadata, RFC 8414
// authorization-server metadata, RFC 7591 dynamic client registration and
// RFC 8707 resource indicators).
//
// Login flow (run once per server, by `mcodec login`):
//
//  1. Send initialize without a token. A server that needs sign-in answers
//     401 with WWW-Authenticate: Bearer resource_metadata="...".
//  2. Read the protected-resource metadata (from that header, else the
//     well-known URL on the server's origin). Its "resource" must be on the
//     same origin as the configured url.
//  3. Read the authorization server's metadata; its issuer must match.
//  4. Register this client (dynamic registration) with a loopback redirect
//     http://127.0.0.1:<port>/callback, unless a client_id is configured.
//  5. Open the browser at the authorize URL (PKCE S256, random state,
//     resource = the server's resource). The user signs in at the vendor.
//  6. The vendor redirects to the loopback listener with a code; the state
//     (and iss, when the server sends it) must match.
//  7. Exchange the code for tokens and save them in a file only this user
//     can read (0600, folder 0700), outside the memory folder.
//
// At run time the connector reads that file, sends the access token only to
// the server's origin, refreshes it shortly before it expires or once after
// a 401, and saves the rotated tokens. The refresh token is sent only to the
// token endpoint. Scopes that would let the client change data (write,
// upload, delete, ...) are never requested.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/doluz/meeting-codec/connectors/internal/core"
)

// AuthDir is where sign-in tokens are kept: $MEETING_CODEC_AUTH_DIR, else
// <user config dir>/meeting-codec/auth. It is outside the memory folder, so
// exporting or sharing the memory never carries a token.
func AuthDir() string {
	if v := os.Getenv("MEETING_CODEC_AUTH_DIR"); v != "" {
		return v
	}
	d, err := os.UserConfigDir()
	if err != nil {
		d = "."
	}
	return filepath.Join(d, "meeting-codec", "auth")
}

// tokenFile is what a sign-in saves for one server.
type tokenFile struct {
	URL           string    `json:"url"`      // the MCP url signed in to
	Resource      string    `json:"resource"` // RFC 8707 resource
	Issuer        string    `json:"issuer"`
	TokenEndpoint string    `json:"token_endpoint"`
	ClientID      string    `json:"client_id"`
	ClientSecret  string    `json:"client_secret,omitempty"`
	AuthMethod    string    `json:"token_endpoint_auth_method,omitempty"`
	Scope         string    `json:"scope,omitempty"`
	AccessToken   string    `json:"access_token"`
	RefreshToken  string    `json:"refresh_token,omitempty"`
	Expiry        time.Time `json:"expiry,omitzero"`
}

var unsafeChars = regexp.MustCompile(`[^a-z0-9.-]+`)

// tokenPath names the file for a server: by label when set, else by host.
func tokenPath(dir, label, rawURL string) string {
	key := label
	if key == "" {
		if u, err := url.Parse(rawURL); err == nil {
			key = "host-" + unsafeChars.ReplaceAllString(strings.ToLower(u.Host), "-")
		}
	}
	return filepath.Join(dir, "mcp-"+key+".json")
}

func loadToken(path string) (*tokenFile, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var tf tokenFile
	if err := json.Unmarshal(b, &tf); err != nil {
		return nil, fmt.Errorf("%s: read %s: %w", name, path, err)
	}
	return &tf, nil
}

// saveToken writes the file atomically with owner-only permissions.
func saveToken(path string, tf *tokenFile) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(tf, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".token-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func sameURL(a, b string) bool { return strings.TrimRight(a, "/") == strings.TrimRight(b, "/") }

// --- run time ---

// oauthToken hands out the saved access token, refreshing it when needed.
type oauthToken struct {
	mu    sync.Mutex
	path  string
	tf    *tokenFile
	hc    *http.Client
	hint  string // how to sign in again
	now   func() time.Time
	stale bool // the server rejected the current access token
}

func (o *oauthToken) get(ctx context.Context) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	exp := !o.tf.Expiry.IsZero() && o.now().Add(time.Minute).After(o.tf.Expiry)
	if o.stale || exp {
		if o.tf.RefreshToken == "" {
			return "", fmt.Errorf("%s: %w: the sign-in expired; %s", name, core.ErrAuth, o.hint)
		}
		if err := o.refresh(ctx); err != nil {
			return "", err
		}
		o.stale = false
	}
	return o.tf.AccessToken, nil
}

// reject marks the access token as refused, so the next get refreshes it.
// It reports whether a refresh is possible.
func (o *oauthToken) reject() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.stale = true
	return o.tf.RefreshToken != ""
}

func (o *oauthToken) refresh(ctx context.Context) error {
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {o.tf.RefreshToken},
	}
	if o.tf.Resource != "" {
		form.Set("resource", o.tf.Resource)
	}
	tr, err := tokenRequest(ctx, o.hc, o.tf, form)
	if err != nil {
		return fmt.Errorf("%s: %w: refreshing the sign-in failed (%v); %s", name, core.ErrAuth, err, o.hint)
	}
	o.tf.AccessToken = tr.AccessToken
	if tr.RefreshToken != "" { // rotated
		o.tf.RefreshToken = tr.RefreshToken
	}
	o.tf.Expiry = expiry(o.now(), tr.ExpiresIn)
	if err := saveToken(o.path, o.tf); err != nil {
		return fmt.Errorf("%s: save refreshed sign-in: %w", name, err)
	}
	return nil
}

// --- protocol helpers ---

type resourceMeta struct {
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers"`
	ScopesSupported      []string `json:"scopes_supported"`
}

type serverMeta struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	RegistrationEndpoint  string   `json:"registration_endpoint"`
	ScopesSupported       []string `json:"scopes_supported"`
	CodeChallengeMethods  []string `json:"code_challenge_methods_supported"`
	IssParameter          bool     `json:"authorization_response_iss_parameter_supported"`
}

type tokenAnswer struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	Scope        string `json:"scope"`
}

func expiry(now time.Time, secs int64) time.Time {
	if secs <= 0 {
		return time.Time{}
	}
	return now.Add(time.Duration(secs) * time.Second)
}

const maxAuthBody = 1 << 20

func readLimited(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxAuthBody+1))
	if err == nil && len(b) > maxAuthBody {
		err = errors.New("answer too large")
	}
	return b, err
}

func getJSON(ctx context.Context, hc *http.Client, u string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", core.UserAgent())
	res, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, err := readLimited(res.Body)
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: HTTP %d", u, res.StatusCode)
	}
	return json.Unmarshal(b, out)
}

// tokenRequest posts a form to the token endpoint and reads the answer. The
// excerpt in an error never contains the tokens that were sent.
func tokenRequest(ctx context.Context, hc *http.Client, tf *tokenFile, form url.Values) (*tokenAnswer, error) {
	form.Set("client_id", tf.ClientID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tf.TokenEndpoint, nil)
	if err != nil {
		return nil, err
	}
	if tf.ClientSecret != "" && tf.AuthMethod == "client_secret_basic" {
		req.SetBasicAuth(url.QueryEscape(tf.ClientID), url.QueryEscape(tf.ClientSecret))
	} else if tf.ClientSecret != "" {
		form.Set("client_secret", tf.ClientSecret)
	}
	body := form.Encode()
	req.Body = io.NopCloser(strings.NewReader(body))
	req.ContentLength = int64(len(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", core.UserAgent())
	res, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	b, err := readLimited(res.Body)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
			Desc  string `json:"error_description"`
		}
		_ = json.Unmarshal(b, &e)
		if e.Error != "" {
			return nil, fmt.Errorf("token endpoint: HTTP %d: %s %s", res.StatusCode, e.Error, e.Desc)
		}
		return nil, fmt.Errorf("token endpoint: HTTP %d", res.StatusCode)
	}
	var tr tokenAnswer
	if err := json.Unmarshal(b, &tr); err != nil {
		return nil, fmt.Errorf("token endpoint: decode answer: %w", err)
	}
	if tr.AccessToken == "" {
		return nil, errors.New("token endpoint: no access_token in the answer")
	}
	if tr.TokenType != "" && !strings.EqualFold(tr.TokenType, "bearer") {
		return nil, fmt.Errorf("token endpoint: token type %q, want Bearer", tr.TokenType)
	}
	return &tr, nil
}

var authParam = regexp.MustCompile(`([A-Za-z_]+)="([^"]*)"`)

// challenge reads resource_metadata and scope from a WWW-Authenticate header.
func challenge(h string) (meta, scope string) {
	for _, m := range authParam.FindAllStringSubmatch(h, -1) {
		switch strings.ToLower(m[1]) {
		case "resource_metadata":
			meta = m[2]
		case "scope":
			scope = m[2]
		}
	}
	return meta, scope
}

// writeScope reports a scope that would let the client change data.
func writeScope(s string) bool {
	low := strings.ToLower(s)
	for _, w := range []string{"write", "upload", "delete", "create", "update", "manage", "send", "admin", "edit"} {
		if strings.Contains(low, w) {
			return true
		}
	}
	return false
}

// pickScope chooses the scopes to request: the configured ones, else the
// server's challenge, else what the resource metadata lists, minus any
// scope that allows writes; plus offline_access when the authorization
// server offers it (so a refresh token is issued).
func pickScope(configured, challenged string, rm *resourceMeta, sm *serverMeta) string {
	if configured != "" {
		return configured
	}
	var want []string
	if challenged != "" {
		want = strings.Fields(challenged)
	} else {
		want = rm.ScopesSupported
	}
	var out []string
	for _, s := range want {
		if !writeScope(s) && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	if slices.Contains(sm.ScopesSupported, "offline_access") && !slices.Contains(out, "offline_access") {
		out = append(out, "offline_access")
	}
	return strings.Join(out, " ")
}

func checkEndpoint(what, raw string, test bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("%s: %s %q is not a URL", name, what, raw)
	}
	if u.Scheme == "https" {
		return nil
	}
	if u.Scheme == "http" {
		ip := net.ParseIP(u.Hostname())
		if test || u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback()) {
			return nil
		}
	}
	return fmt.Errorf("%s: %s %q must be https", name, what, raw)
}

// serverMetaURLs lists where RFC 8414 and OpenID Connect put the metadata
// for an issuer, in the order the MCP spec tries them.
func serverMetaURLs(issuer string) []string {
	u, err := url.Parse(strings.TrimRight(issuer, "/"))
	if err != nil {
		return nil
	}
	origin := u.Scheme + "://" + u.Host
	p := strings.TrimRight(u.Path, "/")
	if p == "" {
		return []string{origin + "/.well-known/oauth-authorization-server", origin + "/.well-known/openid-configuration"}
	}
	return []string{
		origin + "/.well-known/oauth-authorization-server" + p,
		origin + "/.well-known/openid-configuration" + p,
		origin + p + "/.well-known/openid-configuration",
	}
}

func randomString(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand does not fail on supported platforms
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// --- login ---

// LoginOptions configures one sign-in.
type LoginOptions struct {
	URL          string // the MCP server's Streamable HTTP endpoint
	Label        string // the label used with --from mcp; names the token file
	Scope        string // optional: scopes to request instead of the server's
	ClientID     string // optional: a client registered by hand (no dynamic registration)
	ClientSecret string // optional, with ClientID
	RedirectPort int    // optional: fixed loopback port (for a hand-registered client)
	Dir          string // token folder; default AuthDir()
	HTTP         *http.Client
	// Open shows the sign-in page (normally: open the browser). The URL is
	// also printed to Out, so the user can open it by hand.
	Open    func(u string) error
	Out     io.Writer
	Timeout time.Duration // how long to wait for the browser; default 5 min
	test    bool          // allow http endpoints (tests)
}

// Login signs in to an MCP server and saves the tokens. It returns the
// path of the token file.
func Login(ctx context.Context, opt LoginOptions) (string, error) {
	if opt.Label != "" && !labelRe.MatchString(opt.Label) {
		return "", fmt.Errorf("%s: label %q: use lowercase letters, digits and dashes", name, opt.Label)
	}
	test := opt.test
	if err := checkURL(opt.URL, test); err != nil {
		return "", err
	}
	hc := opt.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	if opt.Out == nil {
		opt.Out = io.Discard
	}
	if opt.Timeout == 0 {
		opt.Timeout = 5 * time.Minute
	}
	dir := opt.Dir
	if dir == "" {
		dir = AuthDir()
	}

	// 1. Ask without a token.
	metaURL, challenged, err := probe(ctx, hc, opt.URL)
	if err != nil {
		return "", err
	}
	// 2. Protected-resource metadata.
	server, _ := url.Parse(opt.URL)
	origin := server.Scheme + "://" + server.Host
	candidates := []string{}
	if metaURL != "" {
		if core.Origin(metaURL) != strings.ToLower(origin) {
			return "", fmt.Errorf("%s: the server points its sign-in metadata at another host (%s)", name, core.Origin(metaURL))
		}
		candidates = append(candidates, metaURL)
	}
	if p := strings.TrimRight(server.Path, "/"); p != "" {
		candidates = append(candidates, origin+"/.well-known/oauth-protected-resource"+p)
	}
	candidates = append(candidates, origin+"/.well-known/oauth-protected-resource")
	var rm resourceMeta
	var lastErr error
	for _, c := range candidates {
		if lastErr = getJSON(ctx, hc, c, &rm); lastErr == nil {
			break
		}
	}
	if lastErr != nil {
		return "", fmt.Errorf("%s: the server needs sign-in but publishes no OAuth metadata: %w", name, lastErr)
	}
	if rm.Resource != "" && core.Origin(rm.Resource) != strings.ToLower(origin) {
		return "", fmt.Errorf("%s: the server's metadata names resource %s, not %s", name, rm.Resource, origin)
	}
	if len(rm.AuthorizationServers) == 0 {
		return "", fmt.Errorf("%s: the server's metadata names no authorization server", name)
	}
	issuer := rm.AuthorizationServers[0]
	if err := checkEndpoint("authorization server", issuer, test); err != nil {
		return "", err
	}
	// 3. Authorization-server metadata.
	var sm serverMeta
	for _, c := range serverMetaURLs(issuer) {
		sm = serverMeta{}
		if lastErr = getJSON(ctx, hc, c, &sm); lastErr == nil {
			break
		}
	}
	if lastErr != nil {
		return "", fmt.Errorf("%s: read the authorization server's metadata: %w", name, lastErr)
	}
	if !sameURL(sm.Issuer, issuer) {
		return "", fmt.Errorf("%s: authorization server metadata names issuer %q, want %q", name, sm.Issuer, issuer)
	}
	for what, e := range map[string]string{"authorization endpoint": sm.AuthorizationEndpoint, "token endpoint": sm.TokenEndpoint} {
		if err := checkEndpoint(what, e, test); err != nil {
			return "", err
		}
	}
	if len(sm.CodeChallengeMethods) > 0 && !slices.Contains(sm.CodeChallengeMethods, "S256") {
		return "", fmt.Errorf("%s: the authorization server does not support PKCE S256", name)
	}
	resource := rm.Resource
	if resource == "" {
		resource = opt.URL
	}
	scope := pickScope(opt.Scope, challenged, &rm, &sm)

	// 4. Loopback listener for the redirect.
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", opt.RedirectPort))
	if err != nil {
		return "", fmt.Errorf("%s: open the sign-in callback port: %w", name, err)
	}
	defer ln.Close()
	redirect := fmt.Sprintf("http://127.0.0.1:%d/callback", ln.Addr().(*net.TCPAddr).Port)

	tf := &tokenFile{URL: opt.URL, Resource: resource, Issuer: sm.Issuer, TokenEndpoint: sm.TokenEndpoint, Scope: scope,
		ClientID: opt.ClientID, ClientSecret: opt.ClientSecret}
	if tf.ClientSecret != "" {
		tf.AuthMethod = "client_secret_post"
	}
	if tf.ClientID == "" {
		if sm.RegistrationEndpoint == "" {
			return "", fmt.Errorf("%s: the authorization server has no client registration; register a client with the vendor and pass client_id", name)
		}
		if err := checkEndpoint("registration endpoint", sm.RegistrationEndpoint, test); err != nil {
			return "", err
		}
		if err := register(ctx, hc, sm.RegistrationEndpoint, redirect, scope, tf); err != nil {
			return "", err
		}
	}

	// 5. Authorize in the browser.
	verifier := randomString(32)
	sum := sha256.Sum256([]byte(verifier))
	state := randomString(24)
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {tf.ClientID},
		"redirect_uri":          {redirect},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
		"state":                 {state},
		"resource":              {resource},
	}
	if scope != "" {
		q.Set("scope", scope)
	}
	authURL := sm.AuthorizationEndpoint
	if strings.Contains(authURL, "?") {
		authURL += "&" + q.Encode()
	} else {
		authURL += "?" + q.Encode()
	}

	type result struct {
		code string
		err  error
	}
	got := make(chan result, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		v := r.URL.Query()
		var res result
		switch {
		case v.Get("state") != state:
			res.err = errors.New("the sign-in answer did not match this request (state); try again")
		case v.Get("error") != "":
			res.err = fmt.Errorf("the vendor refused the sign-in: %s %s", v.Get("error"), v.Get("error_description"))
		case sm.IssParameter && !sameURL(v.Get("iss"), sm.Issuer):
			res.err = fmt.Errorf("the sign-in answer came from issuer %q, want %q", v.Get("iss"), sm.Issuer)
		case v.Get("code") == "":
			res.err = errors.New("the sign-in answer has no code")
		default:
			res.code = v.Get("code")
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if res.err != nil {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, "<!doctype html><title>Meeting Codec</title><p>Sign-in failed. Return to the terminal for details.</p>")
		} else {
			fmt.Fprint(w, "<!doctype html><title>Meeting Codec</title><p>Signed in. You can close this tab and return to the terminal.</p>")
		}
		select {
		case got <- res:
		default:
		}
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln) //nolint:errcheck // stopped by Close below
	defer srv.Close()

	fmt.Fprintf(opt.Out, "Sign in to %s in your browser. If it does not open, open this link:\n\n  %s\n\n", server.Host, authURL)
	if opt.Open != nil {
		if err := opt.Open(authURL); err != nil {
			fmt.Fprintf(opt.Out, "(could not open the browser: %v)\n", err)
		}
	}
	wait, cancel := context.WithTimeout(ctx, opt.Timeout)
	defer cancel()
	var res result
	select {
	case res = <-got:
	case <-wait.Done():
		return "", fmt.Errorf("%s: no sign-in within %s", name, opt.Timeout)
	}
	if res.err != nil {
		return "", fmt.Errorf("%s: %w", name, res.err)
	}

	// 6. Exchange the code.
	tr, err := tokenRequest(ctx, hc, tf, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {res.code},
		"redirect_uri":  {redirect},
		"code_verifier": {verifier},
		"resource":      {resource},
	})
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	tf.AccessToken, tf.RefreshToken = tr.AccessToken, tr.RefreshToken
	tf.Expiry = expiry(time.Now(), tr.ExpiresIn)
	if tr.Scope != "" {
		tf.Scope = tr.Scope
	}
	path := tokenPath(dir, opt.Label, opt.URL)
	if err := saveToken(path, tf); err != nil {
		return "", fmt.Errorf("%s: save sign-in: %w", name, err)
	}
	return path, nil
}

// Logout deletes the saved sign-in for a server. It reports whether one existed.
func Logout(dir, label, rawURL string) (bool, error) {
	if dir == "" {
		dir = AuthDir()
	}
	err := os.Remove(tokenPath(dir, label, rawURL))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// probe sends initialize without a token. It returns the challenge of a 401,
// or an error when the server answers anything else.
func probe(ctx context.Context, hc *http.Client, u string) (metaURL, scope string, err error) {
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"` + protocolVersions[0] +
		`","capabilities":{},"clientInfo":{"name":"meeting-codec","version":"login"}}}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(body))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("User-Agent", core.UserAgent())
	res, err := hc.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("%s: reach %s: %w", name, u, err)
	}
	_, _ = readLimited(res.Body)
	res.Body.Close()
	switch res.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		metaURL, scope = challenge(res.Header.Get("WWW-Authenticate"))
		return metaURL, scope, nil
	case http.StatusOK, http.StatusAccepted:
		return "", "", fmt.Errorf("%s: %s answers without sign-in; no login needed", name, u)
	}
	return "", "", fmt.Errorf("%s: %s answered HTTP %d to an unauthenticated request", name, u, res.StatusCode)
}

// register performs dynamic client registration (RFC 7591).
func register(ctx context.Context, hc *http.Client, endpoint, redirect, scope string, tf *tokenFile) error {
	reg := map[string]any{
		"client_name":                "Meeting Codec",
		"redirect_uris":              []string{redirect},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	}
	if scope != "" {
		reg["scope"] = scope
	}
	b, _ := json.Marshal(reg)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(b)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", core.UserAgent())
	res, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("%s: register client: %w", name, err)
	}
	defer res.Body.Close()
	body, err := readLimited(res.Body)
	if err != nil {
		return fmt.Errorf("%s: register client: %w", name, err)
	}
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusCreated {
		return fmt.Errorf("%s: register client: HTTP %d: %s", name, res.StatusCode, core.Excerpt(body, ""))
	}
	var ans struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
		AuthMethod   string `json:"token_endpoint_auth_method"`
	}
	if err := json.Unmarshal(body, &ans); err != nil || ans.ClientID == "" {
		return fmt.Errorf("%s: register client: no client_id in the answer", name)
	}
	tf.ClientID, tf.ClientSecret, tf.AuthMethod = ans.ClientID, ans.ClientSecret, ans.AuthMethod
	return nil
}
