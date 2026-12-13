package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/doluz/meeting-codec/codec"
	"github.com/doluz/meeting-codec/connectors"
	"github.com/doluz/meeting-codec/format"
	"github.com/doluz/meeting-codec/ingest"
	"github.com/doluz/meeting-codec/store"
)

// Config is config.json in the memory folder: the sources to encode when
// `encode` runs without --from. Keys are never stored here; they come from
// the environment.
type Config struct {
	Sources []SourceConfig `json:"sources"`
}

// SourceConfig is one configured source.
type SourceConfig struct {
	Name  string   `json:"name"`
	Since string   `json:"since,omitempty"`
	Paths []string `json:"paths,omitempty"` // for file
	URL   string   `json:"url,omitempty"`   // for json
	// Options are connector settings (Config.Extra), e.g. for mcp: label,
	// url or command, list_tool, fetch_tool, id_arg. token_env names the
	// environment variable that holds this source's token. Never a key.
	Options map[string]string `json:"options,omitempty"`
}

const configFile = "config.json"

func loadConfig(c *codec.Codec) (*Config, error) {
	data, err := c.Store.ReadFile(configFile)
	if errors.Is(err, os.ErrNotExist) {
		return &Config{}, nil
	}
	if err != nil {
		return nil, err
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("%s: %w", configFile, err)
	}
	return &cfg, nil
}

func saveConfig(c *codec.Codec, cfg *Config) error {
	data, _ := json.MarshalIndent(cfg, "", "  ")
	return c.Store.WriteFile(configFile, append(data, '\n'))
}

func encodeCmd(g *globals) *cobra.Command {
	var (
		from, since, every, apply, deltaFile, outlineFile, digestFile, merge, split string
		pending, rebuild, prune, noWait                                             bool
		opts                                                                        []string
	)
	cmd := &cobra.Command{
		Use:   "encode [paths...]",
		Short: "Bring meetings in from a source, once or on a schedule; idempotent",
		Long: `Bring meetings in from a source. Running it twice changes nothing; an
unchanged meeting is skipped without a download; a meeting deleted at the
source is removed here on the next run.

Sources: file (paths to .vtt .srt .txt .json .md files or folders), fathom,
fireflies, granola, meetstream, otter, readai, json, and mcp (any meeting tool's
own MCP server, read-only; settings with --opt). Keys come from the environment
(FATHOM_API_KEY, FIREFLIES_API_KEY, GRANOLA_API_KEY, MEETSTREAM_API_KEY,
READAI_ACCESS_TOKEN, MEETING_CODEC_MCP_TOKEN). With no --from, every source in
config.json is encoded; a source there can carry the same settings as
"options".

Digests (written by your agent through the skill):
  mcodec encode --pending                 meetings that need a digest
  mcodec encode --apply <meeting> --delta d.tsv [--outline o.tsv]
  mcodec encode --apply <meeting> --digest digest.json
Delta TSV columns: kind id text owner due span (span like 14:12-14:40).
Kinds: action done drop decision reverse question answer note.`,
		Example: `  mcodec encode --from file ~/Downloads/standup.vtt
  mcodec encode --from fireflies --since 90d
  mcodec encode --from meetstream --every 15m
  mcodec encode --from mcp --opt label=notes --opt url=https://mcp.example.com/mcp \
      --opt list_tool=list_meetings --opt fetch_tool=get_transcript --opt id_arg=meeting_id
  mcodec encode --pending --json
  mcodec encode --apply 2026-11-04-pricing-review --digest digest.json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := g.open()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			switch {
			case pending:
				items, err := c.PendingItems()
				if err != nil {
					return err
				}
				if g.json {
					return g.printJSON(map[string]any{"pending": items})
				}
				if len(items) == 0 {
					fmt.Fprintln(g.stdout, "No meetings need a digest.")
					return nil
				}
				fmt.Fprintf(g.stdout, "%d meetings need a digest (oldest first):\n", len(items))
				for _, it := range items {
					fmt.Fprintf(g.stdout, "  %s  %s · rev %d · %s\n", it.Meeting, it.Title, it.Rev, it.Reason)
				}
				fmt.Fprintln(g.stdout, "\nRead each transcript.md, then: mcodec encode --apply <meeting> --digest digest.json")
				return nil
			case apply != "":
				return runApply(ctx, g, c, apply, deltaFile, outlineFile, digestFile)
			case merge != "" || split != "":
				return runMerge(ctx, g, c, merge, split)
			case rebuild:
				if err := c.Rebuild(ctx); err != nil {
					return err
				}
				g.say("Rebuilt every derived file from the archives and the log.")
				if g.json {
					return g.printJSON(map[string]any{"rebuilt": true})
				}
				return nil
			}
			run := func() error {
				options, err := parseOpts(opts)
				if err != nil {
					return err
				}
				reps, err := encodeOnce(ctx, g, c, from, since, args, options, prune, !noWait)
				if err != nil {
					return err
				}
				return printReports(g, reps)
			}
			if every == "" {
				return run()
			}
			d, err := time.ParseDuration(every)
			if err != nil || d < time.Minute {
				return exitWith(ExitUsage, fmt.Errorf("--every %q: use a duration of 1m or more, e.g. 15m", every))
			}
			for {
				if err := run(); err != nil {
					g.say("encode failed: %v (retrying in %s)", err, d)
				}
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(d):
				}
			}
		},
	}
	f := cmd.Flags()
	f.StringVar(&from, "from", "", "source: file, fathom, fireflies, granola, meetstream, otter, readai, json, mcp")
	f.StringArrayVar(&opts, "opt", nil, "connector setting key=value, repeatable (see the mcp source)")
	f.StringVar(&since, "since", "", "only meetings since: 30d, 8w, 6m, 1y or YYYY-MM-DD (connectors)")
	f.StringVar(&every, "every", "", "repeat on a schedule, e.g. 15m (runs until stopped)")
	f.BoolVar(&pending, "pending", false, "list meetings that need an agent digest")
	f.StringVar(&apply, "apply", "", "apply an agent digest to this meeting")
	f.StringVar(&deltaFile, "delta", "", "delta TSV file for --apply (- = stdin)")
	f.StringVar(&outlineFile, "outline", "", "outline TSV file for --apply")
	f.StringVar(&digestFile, "digest", "", "digest JSON file for --apply (- = stdin)")
	f.StringVar(&merge, "merge", "", "merge two people: a=b (ids, names or source:label)")
	f.StringVar(&split, "split", "", "undo a merge for an alias (source:label)")
	f.BoolVar(&rebuild, "rebuild", false, "rewrite every derived file from the archives and the log")
	f.BoolVar(&prune, "prune", false, "allow deletions when a source lists no meetings at all")
	f.BoolVar(&noWait, "no-wait", false, "exit at once if another encode is running")
	return cmd
}

func readInput(path string) ([]byte, error) {
	if path == "" {
		return nil, nil
	}
	if path == "-" {
		return io.ReadAll(os.Stdin)
	}
	return os.ReadFile(path)
}

func runApply(ctx context.Context, g *globals, c *codec.Codec, meeting, deltaFile, outlineFile, digestFile string) error {
	var in *codec.DigestInput
	if digestFile != "" {
		data, err := readInput(digestFile)
		if err != nil {
			return err
		}
		in, err = codec.ParseDigest(data, nil)
		if err != nil {
			return exitWith(ExitUsage, err)
		}
	} else {
		d, err := readInput(deltaFile)
		if err != nil {
			return err
		}
		o, err := readInput(outlineFile)
		if err != nil {
			return err
		}
		if in, err = codec.ParseDigest(d, o); err != nil {
			return exitWith(ExitUsage, err)
		}
	}
	in.Meeting = meeting
	rep, err := c.Apply(ctx, in)
	if err != nil {
		return err
	}
	if g.json {
		return g.printJSON(rep)
	}
	fmt.Fprintf(g.stdout, "Applied to %s (rev %d): %d delta rows, %d outline rows.\n", rep.Meeting, rep.Rev, len(rep.Delta), rep.Outline)
	for _, r := range rep.Delta {
		fmt.Fprintf(g.stdout, "  %s %s · %s #%s\n", r.Kind, r.ID, r.Span, r.Hash)
	}
	for _, w := range rep.Warnings {
		fmt.Fprintln(g.stdout, "  warning:", w)
	}
	return nil
}

func runMerge(ctx context.Context, g *globals, c *codec.Codec, merge, split string) error {
	var a, b string
	if merge != "" {
		var ok bool
		a, b, ok = strings.Cut(merge, "=")
		if !ok || strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
			return exitWith(ExitUsage, fmt.Errorf("--merge %q: use a=b", merge))
		}
	}
	if err := c.MergePeople(ctx, strings.TrimSpace(a), strings.TrimSpace(b), strings.TrimSpace(split)); err != nil {
		return err
	}
	if g.json {
		return g.printJSON(map[string]any{"ok": true})
	}
	fmt.Fprintln(g.stdout, "People updated. See people.tsv.")
	return nil
}

// encodeOnce encodes one source, or every configured source when from is empty.
func encodeOnce(ctx context.Context, g *globals, c *codec.Codec, from, since string, paths []string, options map[string]string, prune, wait bool) ([]*codec.EncodeReport, error) {
	var srcs []SourceConfig
	if from != "" {
		srcs = []SourceConfig{{Name: from, Since: since, Paths: paths, Options: options}}
	} else if len(paths) > 0 {
		srcs = []SourceConfig{{Name: "file", Paths: paths}}
	} else {
		cfg, err := loadConfig(c)
		if err != nil {
			return nil, err
		}
		if len(cfg.Sources) == 0 {
			return nil, exitWith(ExitUsage, fmt.Errorf("no source: pass --from (or paths), or run `mcodec setup` to configure sources"))
		}
		srcs = cfg.Sources
	}
	var reps []*codec.EncodeReport
	for _, sc := range srcs {
		rep, err := encodeSource(ctx, c, sc, prune, wait)
		if err != nil {
			if errors.Is(err, store.ErrLocked) {
				return nil, exitWith(ExitLocked, err)
			}
			return reps, fmt.Errorf("%s: %w", sc.Name, err)
		}
		reps = append(reps, rep)
	}
	return reps, nil
}

func encodeSource(ctx context.Context, c *codec.Codec, sc SourceConfig, prune, wait bool) (*codec.EncodeReport, error) {
	since := time.Time{}
	if sc.Since != "" {
		d, err := codec.ParseSince(sc.Since, c.Now())
		if err != nil {
			return nil, exitWith(ExitUsage, err)
		}
		since, _ = time.ParseInLocation("2006-01-02", d, time.Local)
	}
	if sc.Name == "file" || sc.Name == "files" {
		if len(sc.Paths) == 0 {
			return nil, exitWith(ExitUsage, fmt.Errorf("--from file needs paths"))
		}
		ts, scopes, err := parseFiles(sc.Paths)
		if err != nil {
			return nil, err
		}
		opt := codec.EncodeOptions{Transcripts: ts, Wait: wait}
		rep := &codec.EncodeReport{Source: "file"}
		if len(scopes) == 0 {
			r, err := c.Encode(ctx, opt)
			if r != nil {
				r.Source = "file"
			}
			return r, err
		}
		// One encode per scope keeps deletion checks per folder.
		for i, sc := range scopes {
			if i > 0 {
				opt.Transcripts = nil
			}
			sc := sc
			opt.Scope = &sc
			r, err := c.Encode(ctx, opt)
			if err != nil {
				return nil, err
			}
			merge(rep, r)
		}
		return rep, nil
	}
	cfg := connectors.Config{APIKey: connectors.KeyFromEnv(sc.Name), Extra: map[string]string{}}
	for k, v := range sc.Options {
		cfg.Extra[k] = v
	}
	if env := sc.Options["token_env"]; env != "" {
		cfg.APIKey = strings.TrimSpace(os.Getenv(env))
	}
	if sc.URL != "" {
		cfg.Extra["url"] = sc.URL
	}
	if sc.Name == "json" && len(sc.Paths) > 0 {
		cfg.Extra["path"] = sc.Paths[0]
	}
	conn, err := connectors.New(sc.Name, cfg)
	if err != nil {
		return nil, exitWith(ExitUsage, err)
	}
	if cl, ok := conn.(io.Closer); ok { // stops a local MCP server
		defer cl.Close()
	}
	r, err := c.Encode(ctx, codec.EncodeOptions{Source: conn, Since: since, Prune: prune, Wait: wait})
	return r, err
}

// parseOpts reads repeated --opt key=value flags.
func parseOpts(opts []string) (map[string]string, error) {
	if len(opts) == 0 {
		return nil, nil
	}
	out := map[string]string{}
	for _, o := range opts {
		k, v, ok := strings.Cut(o, "=")
		if k = strings.TrimSpace(k); !ok || k == "" {
			return nil, exitWith(ExitUsage, fmt.Errorf("--opt %q: use key=value", o))
		}
		out[k] = strings.TrimSpace(v)
	}
	return out, nil
}

func merge(into, r *codec.EncodeReport) {
	into.Listed += r.Listed
	into.Added += r.Added
	into.Updated += r.Updated
	into.Unchanged += r.Unchanged
	into.Aligned += r.Aligned
	into.Deleted += r.Deleted
	into.Failed += r.Failed
	into.Redacted += r.Redacted
	into.Meetings = append(into.Meetings, r.Meetings...)
	into.Pending = r.Pending
	into.Errors = append(into.Errors, r.Errors...)
}

// parseFiles parses files and folders. Each folder becomes a deletion scope.
func parseFiles(paths []string) ([]*format.Transcript, []codec.DeleteScope, error) {
	var out []*format.Transcript
	var scopes []codec.DeleteScope
	exts := map[string]bool{}
	for _, e := range ingest.Formats {
		exts[e] = true
	}
	for _, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			return nil, nil, err
		}
		st, err := os.Stat(abs)
		if err != nil {
			return nil, nil, err
		}
		if !st.IsDir() {
			t, err := ingest.ParseFile(abs)
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", p, err)
			}
			out = append(out, t)
			continue
		}
		sc := codec.DeleteScope{Source: "file", Prefix: abs + string(filepath.Separator), Present: map[string]bool{}}
		var files []string
		err = filepath.WalkDir(abs, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && strings.HasPrefix(d.Name(), ".") && path != abs {
				return filepath.SkipDir
			}
			if !d.IsDir() && exts[strings.ToLower(filepath.Ext(path))] {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
		sort.Strings(files)
		for _, f := range files {
			t, err := ingest.ParseFile(f)
			if err != nil {
				fmt.Fprintf(os.Stderr, "skipped %s: %v\n", f, err)
				continue
			}
			sc.Present[t.SourceID] = true
			out = append(out, t)
		}
		scopes = append(scopes, sc)
	}
	return out, scopes, nil
}

func printReports(g *globals, reps []*codec.EncodeReport) error {
	if g.json {
		return g.printJSON(map[string]any{"reports": reps})
	}
	for _, r := range reps {
		fmt.Fprintf(g.stdout, "%s: %d added, %d updated, %d unchanged, %d deleted", r.Source, r.Added, r.Updated, r.Unchanged, r.Deleted)
		if r.Aligned > 0 {
			fmt.Fprintf(g.stdout, ", %d merged with another source's copy", r.Aligned)
		}
		if r.Redacted > 0 {
			fmt.Fprintf(g.stdout, ", %d secrets redacted", r.Redacted)
		}
		if r.Failed > 0 {
			fmt.Fprintf(g.stdout, ", %d failed", r.Failed)
		}
		fmt.Fprintln(g.stdout)
		for _, e := range r.Errors {
			fmt.Fprintf(g.stdout, "  ! %s\n", e)
		}
	}
	if n := len(reps); n > 0 && len(reps[n-1].Pending) > 0 {
		fmt.Fprintf(g.stdout, "%d meetings need a digest: run `mcodec encode --pending`.\n", len(reps[n-1].Pending))
	}
	return nil
}
