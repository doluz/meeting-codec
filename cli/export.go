package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/doluz/meeting-codec/codec"
	"github.com/doluz/meeting-codec/export"
	"github.com/doluz/meeting-codec/format"
	"github.com/doluz/meeting-codec/store"
)

func exportCmd(g *globals) *cobra.Command {
	var (
		opt                                      export.Options
		target                                   = map[string]string{}
		vault, userID, agentID, graphID, dataset string
	)
	var help strings.Builder
	for _, t := range export.Names() {
		fmt.Fprintf(&help, "  %-9s %s", t.Name, t.Description)
		if t.EnvVar != "" {
			fmt.Fprintf(&help, " (key: %s)", t.EnvVar)
		}
		help.WriteString("\n")
	}
	cmd := &cobra.Command{
		Use:   "export <target>",
		Short: "Hand the encoded memory to another tool",
		Long: "Export the memory one way and repeatably: the codec stays the source of\n" +
			"truth, every exported item keeps its span and hash, and a re-export sends\n" +
			"only what changed (a ledger in exports/<target>.tsv tracks it).\n\nTargets:\n" + help.String(),
		Example: `  mcodec export obsidian --vault ~/Notes/Meetings
  mcodec export mem0 --user-id me --dry-run
  mcodec export letta --agent-id agent-123`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			t, err := export.New(args[0])
			if err != nil {
				return exitWith(ExitUsage, err)
			}
			c, err := g.open()
			if err != nil {
				return err
			}
			in, err := exportInput(c)
			if err != nil {
				return err
			}
			for k, v := range map[string]string{"vault": vault, "user_id": userID, "agent_id": agentID, "graph_id": graphID, "dataset": dataset} {
				if v != "" {
					target[k] = v
				}
			}
			opt.Target = target
			for _, info := range export.Names() {
				if info.Name == t.Name() && info.EnvVar != "" && opt.APIKey == "" {
					opt.APIKey = os.Getenv(info.EnvVar)
				}
			}
			rep, err := t.Export(cmd.Context(), in, opt)
			if err != nil {
				return err
			}
			if g.json {
				return g.printJSON(rep)
			}
			verb := "exported"
			if opt.DryRun {
				verb = "would export (dry run)"
			}
			fmt.Fprintf(g.stdout, "%s %s: %d created, %d updated, %d unchanged, %d deleted\n", rep.Target, verb, rep.Created, rep.Updated, rep.Skipped, rep.Deleted)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&vault, "vault", "", "obsidian/markdown: the vault folder to write")
	f.StringVar(&userID, "user-id", "", "mem0/zep: user id to scope the memory")
	f.StringVar(&agentID, "agent-id", "", "letta: the agent id")
	f.StringVar(&graphID, "graph-id", "", "zep: graph id instead of a user")
	f.StringVar(&dataset, "dataset", "", "cognee: dataset name")
	f.StringVar(&opt.Endpoint, "endpoint", "", "API base URL (self-hosted)")
	f.BoolVar(&opt.DryRun, "dry-run", false, "build and count requests; send nothing")
	return cmd
}

// exportInput reads the whole memory folder into an export.Input.
func exportInput(c *codec.Codec) (*export.Input, error) {
	s := c.Store
	in := &export.Input{Root: s.Root}
	if data, err := s.ReadFile(store.KeyframeFile); err == nil {
		in.Keyframe = string(data)
	}
	if data, err := s.ReadFile(store.PeopleFile); err == nil {
		in.People, _ = format.DecodePeople(data)
	}
	if data, err := s.ReadFile(store.EdgesFile); err == nil {
		in.Edges, _ = format.DecodeEdges(data)
	}
	data, err := s.ReadFile(store.IndexFile)
	if err != nil {
		return nil, fmt.Errorf("no memory yet: run `mcodec encode` first")
	}
	rows, err := format.DecodeIndex(data)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		var m export.Meeting
		raw, err := s.ReadFile(r.ID + "/" + store.MetaFile)
		if err != nil {
			continue
		}
		if err := json.Unmarshal(raw, &m.Meta); err != nil {
			return nil, err
		}
		if d, err := s.ReadFile(r.ID + "/" + store.OutlineFile); err == nil {
			m.Outline, _ = format.DecodeOutline(d)
		}
		if d, err := s.ReadFile(r.ID + "/" + store.DeltaFile); err == nil {
			m.Deltas, _ = format.DecodeDelta(d)
		}
		if d, err := s.ReadFile(r.ID + "/" + store.TranscriptFile); err == nil {
			m.Transcript = string(d)
		}
		in.Meetings = append(in.Meetings, m)
	}
	return in, nil
}
