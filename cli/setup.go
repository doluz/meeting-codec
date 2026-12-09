package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	meetingcodec "github.com/doluz/meeting-codec"
	"github.com/doluz/meeting-codec/connectors"
	"github.com/doluz/meeting-codec/setup"
	"github.com/doluz/meeting-codec/store"
)

func setupCmd(g *globals) *cobra.Command {
	var (
		agents                                  []string
		remove, dryRun, noMCP, noHook, noEncode bool
		since                                   string
	)
	cmd := &cobra.Command{
		Use:   "setup",
		Short: "Install the skill into your agents and connect your sources",
		Long: `Find the coding agents on this machine (Claude Code, Codex, Gemini CLI,
Antigravity, Cursor, Copilot CLI, Hermes, OpenClaw, Muse), install the
meeting-codec skill into each, register the MCP server (mcodec serve), and add
a SessionStart hook to Claude Code so every session starts with the keyframe.
Then add every source whose key is in the environment and run a first encode.

Every change is idempotent. Edited config files are backed up once
(*.bak-meeting-codec). --remove undoes the agent changes; it keeps the memory.`,
		Example: `  mcodec setup
  mcodec setup --agent claude --agent codex
  mcodec setup --dry-run
  mcodec setup --remove`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			opt := setup.Options{
				Only: agents, Skill: meetingcodec.Skill, Remove: remove, DryRun: dryRun,
				NoMCP: noMCP, NoHook: noHook,
			}
			if def := store.DefaultRoot(); filepath.Clean(g.home) != filepath.Clean(def) {
				opt.Home = g.home
			}
			if len(agents) == 0 && len(setup.Detect(opt)) == 0 {
				g.say("No coding agent found on this machine. Use --agent <name> to install anyway (known: claude, codex, gemini, antigravity, cursor, copilot, hermes, openclaw, muse).")
			}
			acts, err := setup.Run(cmd.Context(), opt)
			if err != nil {
				return exitWith(ExitUsage, err)
			}
			var sources []string
			var reps any
			if !remove && !dryRun {
				c, err := g.open()
				if err != nil {
					return err
				}
				cfg, err := loadConfig(c)
				if err != nil {
					return err
				}
				have := map[string]bool{}
				for _, s := range cfg.Sources {
					have[s.Name] = true
				}
				for _, info := range connectors.Names() {
					if info.KeyEnv == "" || os.Getenv(info.KeyEnv) == "" {
						continue
					}
					sources = append(sources, info.Name)
					if !have[info.Name] {
						cfg.Sources = append(cfg.Sources, SourceConfig{Name: info.Name, Since: since})
					}
				}
				if len(sources) > 0 {
					if err := saveConfig(c, cfg); err != nil {
						return err
					}
				}
				if len(cfg.Sources) > 0 && !noEncode {
					g.say("First encode from %d source(s); this can take a few minutes...", len(cfg.Sources))
					r, err := encodeOnce(cmd.Context(), g, c, "", "", nil, nil, false, true)
					if err != nil {
						g.say("encode: %v (run `mcodec encode` again later)", err)
					}
					reps = r
					if !g.json {
						_ = printReports(g, r)
					}
				}
			}
			if g.json {
				return g.printJSON(map[string]any{"actions": acts, "sources": sources, "encode": reps})
			}
			printActions(g, acts, dryRun)
			if remove || dryRun {
				return nil
			}
			if len(sources) == 0 {
				fmt.Fprintln(g.stdout, "\nNo source key found in the environment. Set one (MEETSTREAM_API_KEY, FIREFLIES_API_KEY,\nFATHOM_API_KEY, READAI_ACCESS_TOKEN, GRANOLA_API_KEY) and run setup again, or encode files:\n  mcodec encode --from file ~/Downloads/*.vtt")
			} else {
				fmt.Fprintf(g.stdout, "\nSources: %s (saved in %s).\n", strings.Join(sources, ", "), filepath.Join(g.home, configFile))
			}
			fmt.Fprint(g.stdout, `
Restart your agent, then ask it:
  1. "What do I owe people from this week's meetings?"
  2. "What did we decide about pricing, and who said it?"
  3. "Catch me up on everything still open with Ben."
`)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringSliceVar(&agents, "agent", nil, "only these agents (repeat or comma-separate)")
	f.BoolVar(&remove, "remove", false, "remove the skill, MCP server and hook from your agents")
	f.BoolVar(&dryRun, "dry-run", false, "show what would change; change nothing")
	f.BoolVar(&noMCP, "no-mcp", false, "do not register the MCP server")
	f.BoolVar(&noHook, "no-hook", false, "do not add the Claude Code SessionStart hook")
	f.BoolVar(&noEncode, "no-encode", false, "do not run the first encode")
	f.StringVar(&since, "since", "90d", "how far back new sources start")
	return cmd
}

func printActions(g *globals, acts []setup.Action, dry bool) {
	if len(acts) == 0 {
		fmt.Fprintln(g.stdout, "Nothing to do.")
		return
	}
	if dry {
		fmt.Fprintln(g.stdout, "Dry run: nothing was changed.")
	}
	for _, a := range acts {
		line := fmt.Sprintf("  %-11s %-5s %-9s", a.Agent, a.What, a.Status)
		if a.Path != "" {
			line += " " + a.Path
		}
		if a.Note != "" {
			line += "  (" + a.Note + ")"
		}
		fmt.Fprintln(g.stdout, line)
	}
}
