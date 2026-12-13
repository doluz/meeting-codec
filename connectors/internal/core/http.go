package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Retry policy for the shared client.
const (
	maxTries     = 5                // attempts per request, the first included
	maxTotalWait = 60 * time.Second // cap on the sum of all waits for one request
	baseBackoff  = 500 * time.Millisecond
	maxBodyBytes = 256 << 20 // refuse responses larger than this
	excerptBytes = 300
)

var defaultHTTP = &http.Client{Timeout: 30 * time.Second}

// sleep waits for d or until ctx is done. Tests replace it.
var sleep = func(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Client sends JSON requests to one source with retries and error mapping.
type Client struct {
	Source  string // connector name, used in errors
	BaseURL string // joined with relative request paths
	HTTP    *http.Client
	Header  http.Header // sent only to the auth origin (auth goes here)
	Secret  string      // removed from error excerpts

	// AuthOrigin is the only scheme://host[:port] that receives Header.
	// Empty means the origin of BaseURL, or, when BaseURL is empty, the
	// origin of the first request. A request to any other origin (a "next"
	// link from a response, say) is sent without Header, so a source can
	// never redirect the user's key to another host.
	AuthOrigin string

	// Auth, when set, returns the bearer token for each request to the
	// auth origin (it may refresh an OAuth token). Like Header, it is never
	// sent to any other origin.
	Auth func(ctx context.Context) (string, error)
}

// Origin returns scheme://host[:port] of raw in lower case, or "" if raw
// does not parse as an absolute URL.
func Origin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Scheme + "://" + u.Host)
}

// authOrigin pins and returns the origin allowed to receive Header.
func (c *Client) authOrigin(u string) string {
	if c.AuthOrigin == "" {
		if c.BaseURL != "" {
			c.AuthOrigin = Origin(c.BaseURL)
		} else {
			c.AuthOrigin = Origin(u)
		}
	}
	return c.AuthOrigin
}

// NewClient builds a client for source from cfg. base is used when
// cfg.BaseURL is empty.
func NewClient(source string, cfg Config, base string) *Client {
	if cfg.BaseURL != "" {
		base = cfg.BaseURL
	}
	hc := cfg.HTTP
	if hc == nil {
		hc = defaultHTTP
	}
	return &Client{Source: source, BaseURL: strings.TrimRight(base, "/"), HTTP: hc, Header: http.Header{}, Secret: cfg.APIKey}
}

// Request is one API call.
type Request struct {
	Method string     // default GET
	Path   string     // relative to BaseURL, or an absolute http(s) URL
	Query  url.Values // merged into the URL query
	Body   any        // JSON-encoded when not nil
	// Header is added to this request only, after the defaults (so it can
	// replace Accept). Unlike Client.Header it goes to any origin, so it
	// must never carry a credential.
	Header http.Header
}

// Response is a finished API call.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// StatusError is a non-2xx answer. It unwraps to ErrAuth for 401 and 403.
type StatusError struct {
	Source  string
	Status  int
	Excerpt string // short, whitespace-collapsed start of the body
	Note    string // extra context, such as an exhausted retry budget
}

func (e *StatusError) Error() string {
	var b strings.Builder
	b.WriteString(e.Source)
	b.WriteString(": ")
	if e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden {
		b.WriteString(ErrAuth.Error())
		b.WriteString(": ")
	}
	fmt.Fprintf(&b, "HTTP %d", e.Status)
	if e.Note != "" {
		b.WriteString(" (" + e.Note + ")")
	}
	if e.Excerpt != "" {
		b.WriteString(": " + e.Excerpt)
	}
	return b.String()
}

// Unwrap maps 401 and 403 to ErrAuth.
func (e *StatusError) Unwrap() error {
	if e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden {
		return ErrAuth
	}
	return nil
}

// HasStatus reports whether err is a StatusError with the given status.
func HasStatus(err error, status int) bool {
	var se *StatusError
	return errors.As(err, &se) && se.Status == status
}

func retryable(status int) bool {
	switch status {
	case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// Do sends the request. A 2xx answer returns (resp, nil). Any other answer
// returns (resp, *StatusError). 429 and 5xx gateway errors are retried up to
// 5 tries, honoring Retry-After (seconds or HTTP date) and otherwise backing
// off exponentially with jitter, with at most 60 s of waiting in total.
func (c *Client) Do(ctx context.Context, r Request) (*Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", c.Source, err)
	}
	u, err := c.url(r)
	if err != nil {
		return nil, err
	}
	var body []byte
	if r.Body != nil {
		if body, err = json.Marshal(r.Body); err != nil {
			return nil, fmt.Errorf("%s: encode request: %w", c.Source, err)
		}
	}
	method := r.Method
	if method == "" {
		method = http.MethodGet
	}
	var waited time.Duration
	for try := 1; ; try++ {
		resp, err := c.once(ctx, method, u, body, r.Header)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("%s: %w", c.Source, ctxErr)
		}
		var wait time.Duration
		switch {
		case err != nil && errors.Is(err, ErrAuth): // the Auth hook failed
			return nil, err
		case err != nil:
			var ne net.Error
			if try >= maxTries || (errors.As(err, &ne) && ne.Timeout()) {
				return nil, fmt.Errorf("%s: %s %s: %w", c.Source, method, redactURL(u), err)
			}
			wait = backoff(try)
		case resp.Status >= 200 && resp.Status < 300:
			return resp, nil
		case retryable(resp.Status):
			var ok bool
			wait, ok = retryAfter(resp.Header.Get("Retry-After"), time.Now())
			if !ok {
				wait = backoff(try)
			}
			if try >= maxTries || waited+wait > maxTotalWait {
				se := c.statusError(resp)
				if try >= maxTries {
					se.Note = fmt.Sprintf("gave up after %d tries", try)
				} else {
					se.Note = fmt.Sprintf("server asks to wait %s, over the %s retry budget", wait.Round(time.Second), maxTotalWait)
				}
				return resp, se
			}
		default:
			return resp, c.statusError(resp)
		}
		if err := sleep(ctx, wait); err != nil {
			return nil, fmt.Errorf("%s: %w", c.Source, err)
		}
		waited += wait
	}
}

// GetJSON sends a GET and decodes a 2xx JSON body into out.
func (c *Client) GetJSON(ctx context.Context, path string, q url.Values, out any) (*Response, error) {
	resp, err := c.Do(ctx, Request{Path: path, Query: q})
	if err != nil {
		return resp, err
	}
	if out != nil {
		if err := json.Unmarshal(resp.Body, out); err != nil {
			return resp, fmt.Errorf("%s: decode %s: %w", c.Source, path, err)
		}
	}
	return resp, nil
}

func (c *Client) once(ctx context.Context, method, u string, body []byte, extra http.Header) (*Response, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, err
	}
	if o := Origin(u); o != "" && o == c.authOrigin(u) {
		for k, vs := range c.Header {
			for _, v := range vs {
				req.Header.Add(k, v)
			}
		}
		if c.Auth != nil {
			tok, err := c.Auth(ctx)
			if err != nil {
				return nil, err
			}
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	}
	req.Header.Set("User-Agent", UserAgent())
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, vs := range extra {
		req.Header.Del(k)
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBodyBytes {
		return nil, fmt.Errorf("response larger than %d MiB", maxBodyBytes>>20)
	}
	return &Response{Status: res.StatusCode, Header: res.Header, Body: data}, nil
}

func (c *Client) url(r Request) (string, error) {
	raw := r.Path
	switch {
	case strings.HasPrefix(raw, "http://"), strings.HasPrefix(raw, "https://"):
	case strings.TrimLeft(raw, "/") == "":
		raw = c.BaseURL
	default:
		raw = c.BaseURL + "/" + strings.TrimLeft(raw, "/")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("%s: bad URL %q: %w", c.Source, redactURL(raw), err)
	}
	if len(r.Query) > 0 {
		q := u.Query()
		for k, vs := range r.Query {
			for _, v := range vs {
				q.Add(k, v)
			}
		}
		u.RawQuery = q.Encode()
	}
	return u.String(), nil
}

func (c *Client) statusError(resp *Response) *StatusError {
	return &StatusError{Source: c.Source, Status: resp.Status, Excerpt: Excerpt(resp.Body, c.Secret)}
}

// Excerpt returns a short single-line start of body with secret removed.
func Excerpt(body []byte, secret string) string {
	s := strings.Join(strings.Fields(string(body)), " ")
	if secret != "" {
		s = strings.ReplaceAll(s, secret, "[redacted]")
	}
	if len(s) > excerptBytes {
		s = s[:excerptBytes] + "..."
	}
	return s
}

// redactURL drops the query string, which may carry tokens.
func redactURL(u string) string {
	if i := strings.IndexByte(u, '?'); i >= 0 {
		return u[:i] + "?..."
	}
	return u
}

// retryAfter parses a Retry-After value: delay seconds or an HTTP date.
func retryAfter(v string, now time.Time) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	if n, err := strconv.ParseFloat(v, 64); err == nil {
		if n < 0 {
			n = 0
		}
		return time.Duration(n * float64(time.Second)), true
	}
	if t, err := http.ParseTime(v); err == nil {
		d := t.Sub(now)
		if d < 0 {
			d = 0
		}
		return d, true
	}
	return 0, false
}

// backoff returns the wait before try+1: 0.5 s doubling per try, with
// jitter in [d/2, d].
func backoff(try int) time.Duration {
	d := baseBackoff << (try - 1)
	return d/2 + time.Duration(rand.Int64N(int64(d/2)+1))
}
