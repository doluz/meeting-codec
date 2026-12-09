// Package connectors lists meetings from meeting tools and turns each one's
// transcript into a *format.Transcript. Each connector does only that:
// identity resolution and duplicate alignment happen elsewhere.
//
// Every connector shares one HTTP helper: JSON requests bound to the
// context, retries on 429 and 5xx gateway errors that honor Retry-After
// (seconds or HTTP date) with at most 60 s of waiting and 5 tries, 401/403
// mapped to ErrAuth, and other non-2xx answers reported with the status and
// a short body excerpt (never the key).
package connectors

import (
	"fmt"
	"os"
	"strings"

	"github.com/doluz/meeting-codec/connectors/fathom"
	"github.com/doluz/meeting-codec/connectors/fireflies"
	"github.com/doluz/meeting-codec/connectors/granola"
	"github.com/doluz/meeting-codec/connectors/internal/core"
	jsonsrc "github.com/doluz/meeting-codec/connectors/json"
	mcpsrc "github.com/doluz/meeting-codec/connectors/mcp"
	"github.com/doluz/meeting-codec/connectors/meetstream"
	"github.com/doluz/meeting-codec/connectors/otter"
	"github.com/doluz/meeting-codec/connectors/readai"
)

// Version is sent in the User-Agent header as meeting-codec/<Version>.
// Set it at build time with -ldflags "-X github.com/doluz/meeting-codec/connectors.Version=v1.2.3".
var Version = "dev"

func init() {
	core.UserAgent = func() string { return "meeting-codec/" + Version }
}

// Shared types; see package core for field documentation.
type (
	Ref       = core.Ref
	Connector = core.Connector
	Config    = core.Config
)

// Errors that callers test with errors.Is.
var (
	ErrAuth        = core.ErrAuth        // source rejected the credentials (expired or invalid)
	ErrNotReady    = core.ErrNotReady    // transcript not ready yet; try again later
	ErrUnsupported = core.ErrUnsupported // not supported by this source
	ErrFailed      = core.ErrFailed      // the source will never produce this transcript
)

// Info describes one connector.
type Info struct {
	Name         string
	Description  string
	KeyEnv       string // env var holding the API key or token; "" when none is needed
	Experimental bool   // built from partial or beta documentation
}

type entry struct {
	Info
	build func(Config) (Connector, error)
}

var registry = []entry{
	{Info{Name: "meetstream", Description: "MeetStream meeting bots (post-call transcripts)", KeyEnv: "MEETSTREAM_API_KEY"},
		func(c Config) (Connector, error) { return meetstream.New(c) }},
	{Info{Name: "fireflies", Description: "Fireflies.ai notetaker (GraphQL API)", KeyEnv: "FIREFLIES_API_KEY"},
		func(c Config) (Connector, error) { return fireflies.New(c) }},
	{Info{Name: "fathom", Description: "Fathom notetaker (external API v1)", KeyEnv: "FATHOM_API_KEY"},
		func(c Config) (Connector, error) { return fathom.New(c) }},
	{Info{Name: "readai", Description: "Read AI meeting reports (open-beta API, OAuth access token)", KeyEnv: "READAI_ACCESS_TOKEN", Experimental: true},
		func(c Config) (Connector, error) { return readai.New(c) }},
	{Info{Name: "granola", Description: "Granola notes (public API, Business and Enterprise plans)", KeyEnv: "GRANOLA_API_KEY"},
		func(c Config) (Connector, error) { return granola.New(c) }},
	{Info{Name: "otter", Description: "Otter.ai (API is Enterprise-only: export .txt files and use --from file)"},
		func(c Config) (Connector, error) { return otter.New(c) }},
	{Info{Name: "json", Description: "any JSON feed or folder in the codec's transcript shape (Extra url or path)", KeyEnv: "MEETING_CODEC_JSON_TOKEN"},
		func(c Config) (Connector, error) { return jsonsrc.New(c) }},
	{Info{Name: "mcp", Description: "any meeting tool's own MCP server, read-only (Extra url or command, list_tool, fetch_tool)", KeyEnv: "MEETING_CODEC_MCP_TOKEN"},
		func(c Config) (Connector, error) { return mcpsrc.New(c) }},
}

// New returns the connector called name.
func New(name string, cfg Config) (Connector, error) {
	n := strings.ToLower(strings.TrimSpace(name))
	for _, e := range registry {
		if e.Name == n {
			return e.build(cfg)
		}
	}
	return nil, fmt.Errorf("unknown connector %q (known: %s)", name, strings.Join(names(), ", "))
}

// Names lists every connector with a one-line description and its key env var.
func Names() []Info {
	out := make([]Info, len(registry))
	for i, e := range registry {
		out[i] = e.Info
	}
	return out
}

// KeyFromEnv returns the key for connector name from its env var, or "".
func KeyFromEnv(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	for _, e := range registry {
		if e.Name == n && e.KeyEnv != "" {
			return strings.TrimSpace(os.Getenv(e.KeyEnv))
		}
	}
	return ""
}

func names() []string {
	out := make([]string, len(registry))
	for i, e := range registry {
		out[i] = e.Name
	}
	return out
}
