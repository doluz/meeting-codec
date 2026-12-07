// Package core holds the types, errors and HTTP helper that every connector
// shares. Package connectors re-exports them; connector packages import this
// package so that connectors can import them without an import cycle.
package core

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/doluz/meeting-codec/format"
)

// Ref is one meeting as a source lists it, before its transcript is fetched.
type Ref struct {
	SourceID  string
	Title     string
	StartedAt time.Time
	SourceRev string // changes when the source's transcript changes
	Deleted   bool   // the source reports this meeting as deleted
}

// Connector lists a source's meetings and fetches their transcripts.
type Connector interface {
	Name() string
	// List returns meetings that started at or after since (zero = all),
	// newest first, following pagination to the end. It must not download
	// transcripts.
	List(ctx context.Context, since time.Time) ([]Ref, error)
	// Fetch downloads one meeting's transcript. Source = Name(), SourceID =
	// ref.SourceID, SourceRev = ref.SourceRev, Payload = the verbatim JSON
	// the source returned.
	Fetch(ctx context.Context, ref Ref) (*format.Transcript, error)
}

// Config is what a connector needs to reach its source.
type Config struct {
	APIKey  string            // API key or OAuth access token
	BaseURL string            // override for tests and mocks
	HTTP    *http.Client      // nil = default client with a 30 s timeout
	Extra   map[string]string // connector-specific settings
}

// Errors that callers test with errors.Is.
var (
	ErrAuth        = errors.New("source rejected the credentials (expired or invalid)")
	ErrNotReady    = errors.New("transcript not ready yet")
	ErrUnsupported = errors.New("not supported by this source")
	// ErrFailed means the source says this meeting has no transcript and
	// never will (the run failed, or transcription was not enabled).
	// Retrying does not help.
	ErrFailed = errors.New("transcript failed at the source")
)

// UserAgent returns the User-Agent header value. Package connectors replaces
// it so the header carries connectors.Version.
var UserAgent = func() string { return "meeting-codec/dev" }

// Get returns cfg.Extra[key], or def when it is empty.
func (c Config) Get(key, def string) string {
	if v := strings.TrimSpace(c.Extra[key]); v != "" {
		return v
	}
	return def
}

// PageSize reads Extra["page_size"], clamped to [1, max]; def when unset or bad.
func (c Config) PageSize(def, max int) int {
	n, err := strconv.Atoi(c.Get("page_size", ""))
	if err != nil || n < 1 {
		return def
	}
	if n > max {
		return max
	}
	return n
}
