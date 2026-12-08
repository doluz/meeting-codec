package core

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeSleep records waits instead of sleeping.
func fakeSleep(t *testing.T) *[]time.Duration {
	t.Helper()
	var waits []time.Duration
	old := sleep
	sleep = func(ctx context.Context, d time.Duration) error {
		waits = append(waits, d)
		return ctx.Err()
	}
	t.Cleanup(func() { sleep = old })
	return &waits
}

func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		in   string
		want time.Duration
		ok   bool
	}{
		{"1", time.Second, true},
		{"2.5", 2500 * time.Millisecond, true},
		{"-3", 0, true},
		{"Mon, 07 Dec 2026 12:00:30 GMT", 30 * time.Second, true},
		{"Mon, 07 Dec 2026 11:00:00 GMT", 0, true},
		{"", 0, false},
		{"soon", 0, false},
	} {
		got, ok := retryAfter(tc.in, now)
		if got != tc.want || ok != tc.ok {
			t.Errorf("retryAfter(%q) = %v %v, want %v %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestBackoffBounds(t *testing.T) {
	for try := 1; try <= 4; try++ {
		full := baseBackoff << (try - 1)
		for i := 0; i < 50; i++ {
			if d := backoff(try); d < full/2 || d > full {
				t.Fatalf("backoff(%d) = %v, want in [%v, %v]", try, d, full/2, full)
			}
		}
	}
}

func TestDoRetriesWithBackoffThenSucceeds(t *testing.T) {
	waits := fakeSleep(t)
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()
	c := NewClient("src", Config{BaseURL: srv.URL}, "")
	resp, err := c.Do(context.Background(), Request{Path: "/x"})
	if err != nil || string(resp.Body) != `{"ok":true}` {
		t.Fatalf("Do = %v, %v", resp, err)
	}
	if len(*waits) != 2 || (*waits)[0] > baseBackoff || (*waits)[1] > 2*baseBackoff {
		t.Errorf("waits = %v, want two jittered backoffs", *waits)
	}
}

func TestDoGivesUpAfterMaxTries(t *testing.T) {
	waits := fakeSleep(t)
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, `{"error":"rate_limit_exceeded"}`)
	}))
	defer srv.Close()
	c := NewClient("src", Config{BaseURL: srv.URL}, "")
	_, err := c.Do(context.Background(), Request{Path: "/x"})
	if !HasStatus(err, 429) || n.Load() != maxTries || len(*waits) != maxTries-1 {
		t.Fatalf("err %v after %d tries and waits %v", err, n.Load(), *waits)
	}
	for _, w := range *waits {
		if w != 2*time.Second {
			t.Errorf("wait %v, want the Retry-After value 2s", w)
		}
	}
}

func TestDoRefusesWaitOverBudget(t *testing.T) {
	waits := fakeSleep(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	c := NewClient("src", Config{BaseURL: srv.URL}, "")
	_, err := c.Do(context.Background(), Request{Path: "/x"})
	if !HasStatus(err, 429) || len(*waits) != 0 || !strings.Contains(err.Error(), "retry budget") {
		t.Fatalf("err %v, waits %v: want an immediate 429 error", err, *waits)
	}
}

func TestDoMapsAuthAndRedactsKey(t *testing.T) {
	const key = "sk-live-abc123"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Key") != key {
			t.Errorf("auth header not sent")
		}
		if ua := r.Header.Get("User-Agent"); !strings.HasPrefix(ua, "meeting-codec/") {
			t.Errorf("User-Agent %q", ua)
		}
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"message":"bad key `+key+`"}`)
	}))
	defer srv.Close()
	c := NewClient("src", Config{BaseURL: srv.URL, APIKey: key}, "")
	c.Header.Set("X-Key", key)
	_, err := c.Do(context.Background(), Request{Path: "/x"})
	if !errors.Is(err, ErrAuth) {
		t.Fatalf("err %v, want ErrAuth", err)
	}
	if strings.Contains(err.Error(), key) || !strings.Contains(err.Error(), "[redacted]") {
		t.Errorf("error does not redact the key: %v", err)
	}
}

func TestDoOtherStatusIsNotRetried(t *testing.T) {
	waits := fakeSleep(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, strings.Repeat("x", 1000))
	}))
	defer srv.Close()
	c := NewClient("src", Config{BaseURL: srv.URL}, "")
	_, err := c.Do(context.Background(), Request{Path: "/x"})
	if !HasStatus(err, 404) || errors.Is(err, ErrAuth) || len(*waits) != 0 {
		t.Fatalf("err %v waits %v", err, *waits)
	}
	if len(err.Error()) > 400 {
		t.Errorf("error excerpt is not short: %d bytes", len(err.Error()))
	}
}

func TestDoCanceledWhileWaiting(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	c := NewClient("src", Config{BaseURL: srv.URL}, "")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := c.Do(ctx, Request{Path: "/x"})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2*time.Second {
		t.Fatalf("err %v after %s", err, time.Since(start))
	}
}

func TestURLJoin(t *testing.T) {
	c := &Client{BaseURL: "https://api.example.com/v1"}
	for in, want := range map[string]string{
		"":                       "https://api.example.com/v1",
		"/bots":                  "https://api.example.com/v1/bots",
		"bots":                   "https://api.example.com/v1/bots",
		"https://other.test/a?b": "https://other.test/a?b",
	} {
		got, err := c.url(Request{Path: in})
		if err != nil || got != want {
			t.Errorf("url(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestParseTime(t *testing.T) {
	want := time.Date(2026, 9, 20, 17, 0, 30, 354452000, time.UTC)
	for _, in := range []string{"2026-09-20T17:00:30.354452Z", "2026-09-20T17:00:30.354452", "2026-09-20 17:00:30.354452"} {
		if got := ParseTime(in); !got.Equal(want) {
			t.Errorf("ParseTime(%q) = %v", in, got)
		}
	}
	if got := ParseTime("1764774000000"); !got.Equal(time.Date(2025, 12, 3, 15, 0, 0, 0, time.UTC)) {
		t.Errorf("epoch ms: %v", got)
	}
	if got := ParseTime("1764774000"); !got.Equal(time.Date(2025, 12, 3, 15, 0, 0, 0, time.UTC)) {
		t.Errorf("epoch s: %v", got)
	}
	if !ParseTime("garbage").IsZero() {
		t.Errorf("garbage parsed")
	}
}

// A request to another origin (for example a "next" link a response points
// at) must not carry the user's key.
func TestAuthHeaderOnlyToAuthOrigin(t *testing.T) {
	const key = "sk-live-abc123"
	var leaked atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			leaked.Store(true)
		}
		io.WriteString(w, `{}`)
	}))
	defer other.Close()
	home := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key {
			t.Errorf("auth header not sent to its own origin")
		}
		io.WriteString(w, `{}`)
	}))
	defer home.Close()

	for _, base := range []string{home.URL, ""} {
		c := NewClient("src", Config{BaseURL: base, APIKey: key}, "")
		c.Header.Set("Authorization", "Bearer "+key)
		if _, err := c.Do(context.Background(), Request{Path: home.URL + "/a"}); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Do(context.Background(), Request{Path: other.URL + "/b"}); err != nil {
			t.Fatal(err)
		}
		if leaked.Load() {
			t.Fatalf("base %q: key sent to another origin", base)
		}
	}
}
