// Package export hands the Meeting Codec memory to other tools, one way and
// repeatably. The codec stays the source of truth: every exported item keeps
// its span and hash, and a ledger in Root/exports/<target>.tsv records what
// was sent, so a re-export sends only what changed and never duplicates.
package export

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/doluz/meeting-codec/format"
)

// Input is the memory to export.
type Input struct {
	Root     string // container folder; the ledger lives in Root/exports/<target>.tsv
	Keyframe string // KEYFRAME.md text (current state)
	People   []format.Person
	Meetings []Meeting // sorted by date then id
	Edges    []format.Edge
}

// Meeting is one meeting of the memory.
type Meeting struct {
	Meta       format.Meta
	Outline    []format.OutlineRow
	Deltas     []format.DeltaRow
	Transcript string // transcript.md text (compact transcript)
}

// Options configures one export run.
type Options struct {
	Endpoint string            // base URL override (tests, self-hosted)
	APIKey   string            // never logged or printed
	Target   map[string]string // target-specific: user_id, agent_id, graph_id, dataset, vault path, ...
	DryRun   bool              // build requests and report, send nothing, write no ledger
	HTTP     *http.Client
}

// Item actions in a Report.
const (
	ActionCreate   = "create"
	ActionUpdate   = "update"
	ActionSkip     = "skip"
	ActionDelete   = "delete"
	ActionConflict = "conflict" // obsidian: a file the export does not own is in the way; left alone
	ActionCognify  = "cognify"  // cognee: the dataset was (or would be) cognified
)

// ItemResult is what happened to one exported item.
type ItemResult struct {
	Key      string
	Action   string
	RemoteID string
}

// Report counts what one export did (or, in a dry run, would do).
type Report struct {
	Target                             string
	Created, Updated, Skipped, Deleted int
	Items                              []ItemResult
}

// Target is one export destination.
type Target interface {
	Name() string
	Export(ctx context.Context, in *Input, opt Options) (*Report, error)
}

// Info describes one target for help text.
type Info struct {
	Name        string
	Aliases     []string
	Description string
	EnvVar      string // environment variable that holds the API key; "" when none
}

type registration struct {
	info Info
	make func() Target
}

var registry = []registration{
	{Info{Name: "mem0", Description: "Mem0 platform: one memory per digest item (stored as-is), scoped by user_id", EnvVar: "MEM0_API_KEY"}, func() Target { return mem0Target{} }},
	{Info{Name: "zep", Description: "Zep graph: graph edges and decisions as time-stamped facts; reversals close the old fact", EnvVar: "ZEP_API_KEY"}, func() Target { return zepTarget{} }},
	{Info{Name: "letta", Description: "Letta agent: keyframe as a core memory block, digest and transcript windows as archival passages", EnvVar: "LETTA_API_KEY"}, func() Target { return lettaTarget{} }},
	{Info{Name: "cognee", Description: "Cognee dataset: outline, digest and transcript documents, then one cognify", EnvVar: "COGNEE_API_KEY"}, func() Target { return cogneeTarget{} }},
	{Info{Name: "obsidian", Aliases: []string{"markdown"}, Description: "Markdown vault (Obsidian-compatible): meetings, people, topics, transcripts and State.md"}, func() Target { return obsidianTarget{} }},
}

// New returns the target with the given name or alias.
func New(name string) (Target, error) {
	n := strings.ToLower(strings.TrimSpace(name))
	for _, r := range registry {
		if r.info.Name == n {
			return r.make(), nil
		}
		for _, a := range r.info.Aliases {
			if a == n {
				return r.make(), nil
			}
		}
	}
	return nil, fmt.Errorf("export: unknown target %q (known: %s)", name, strings.Join(names(), ", "))
}

// Names lists every target in display order.
func Names() []Info {
	out := make([]Info, len(registry))
	for i, r := range registry {
		out[i] = r.info
		out[i].Aliases = append([]string(nil), r.info.Aliases...)
	}
	return out
}

func names() []string {
	var out []string
	for _, r := range registry {
		out = append(out, r.info.Name)
		out = append(out, r.info.Aliases...)
	}
	return out
}
