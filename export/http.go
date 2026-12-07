package export

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrAuth matches (errors.Is) a request the remote side refused for its
// credentials (HTTP 401 or 403).
var ErrAuth = errors.New("export: authentication failed")

// HTTPError is a non-2xx answer from a remote target. Body is a short,
// redacted excerpt of the response.
type HTTPError struct {
	Target string
	Method string
	Path   string
	Status int
	Body   string
	EnvVar string
}

func (e *HTTPError) Error() string {
	if e.auth() {
		hint := "check the API key"
		if e.EnvVar != "" {
			hint += " (" + e.EnvVar + ")"
		}
		return fmt.Sprintf("%s: authentication failed: HTTP %d on %s %s: %s", e.Target, e.Status, e.Method, e.Path, hint)
	}
	msg := fmt.Sprintf("%s: %s %s: HTTP %d", e.Target, e.Method, e.Path, e.Status)
	if e.Body != "" {
		msg += ": " + e.Body
	}
	return msg
}

// Is lets errors.Is(err, ErrAuth) match 401 and 403 answers.
func (e *HTTPError) Is(target error) bool { return target == ErrAuth && e.auth() }

func (e *HTTPError) auth() bool {
	return e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden
}

func isStatus(err error, status int) bool {
	var he *HTTPError
	return errors.As(err, &he) && he.Status == status
}

const (
	maxResponse  = 16 << 20
	maxErrorBody = 300
)

// defaultHTTP is used when Options.HTTP is nil.
var defaultHTTP = &http.Client{Timeout: 2 * time.Minute}

// client sends JSON or multipart requests to one target. In a dry run it
// sends nothing and decodes nothing.
type client struct {
	target    string
	envVar    string
	base      string
	authName  string
	authValue string
	secret    string
	hc        *http.Client
	dry       bool
}

func newClient(target, envVar, defaultBase string, opt Options, authName, authPrefix string) (*client, error) {
	base := strings.TrimRight(strings.TrimSpace(opt.Endpoint), "/")
	if base == "" {
		base = defaultBase
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("export: %s: bad endpoint %q: want an http(s) base URL", target, base)
	}
	hc := opt.HTTP
	if hc == nil {
		hc = defaultHTTP
	}
	c := &client{target: target, envVar: envVar, base: base, hc: hc, dry: opt.DryRun, secret: opt.APIKey}
	if opt.APIKey != "" && authName != "" {
		c.authName = authName
		c.authValue = authPrefix + opt.APIKey
	}
	return c, nil
}

// requireKey fails early when a real run has no API key.
func (c *client) requireKey() error {
	if c.dry || c.secret != "" {
		return nil
	}
	if c.envVar != "" {
		return fmt.Errorf("export: %s: no API key (set %s)", c.target, c.envVar)
	}
	return fmt.Errorf("export: %s: no API key", c.target)
}

// json sends in (when not nil) as a JSON body and decodes the answer into
// out (when not nil).
func (c *client) json(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	ctype := ""
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("export: %s: encode %s %s: %w", c.target, method, path, err)
		}
		body = bytes.NewReader(b)
		ctype = "application/json"
	}
	return c.do(ctx, method, path, body, ctype, out)
}

func (c *client) do(ctx context.Context, method, path string, body io.Reader, ctype string, out any) error {
	if c.dry {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return fmt.Errorf("export: %s: %s %s: %w", c.target, method, path, err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "meeting-codec-export")
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	if c.authName != "" {
		req.Header.Set(c.authName, c.authValue)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("export: %s: %s %s: %s", c.target, method, path, c.redact(err.Error()))
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return fmt.Errorf("export: %s: %s %s: read response: %w", c.target, method, path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &HTTPError{Target: c.target, Method: method, Path: path, Status: resp.StatusCode, Body: c.excerpt(data), EnvVar: c.envVar}
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("export: %s: %s %s: decode response: %w", c.target, method, path, err)
		}
	}
	return nil
}

// excerpt returns a short, single-line, redacted piece of a response body.
func (c *client) excerpt(data []byte) string {
	s := strings.Join(strings.Fields(string(data)), " ")
	if len(s) > maxErrorBody {
		s = cutBytes(s, maxErrorBody) + "..."
	}
	return c.redact(s)
}

// redact removes the API key from text that may echo it.
func (c *client) redact(s string) string {
	if c.secret == "" {
		return s
	}
	return strings.ReplaceAll(s, c.secret, "[redacted]")
}

// pathID escapes one remote id for use as a path segment.
func pathID(id string) string { return url.PathEscape(id) }
