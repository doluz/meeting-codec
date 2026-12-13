// Package cli is the meeting-codec command line (alias mcodec).
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/doluz/meeting-codec/codec"
	"github.com/doluz/meeting-codec/store"
)

// Exit codes.
const (
	ExitOK       = 0
	ExitError    = 1
	ExitUsage    = 2
	ExitNotFound = 3  // seek found nothing / unknown meeting
	ExitMismatch = 4  // show --verify: the hash does not match
	ExitLocked   = 75 // another encode holds the lock (EX_TEMPFAIL)
)

// exitError carries an exit code.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string {
	if e.err == nil {
		return ""
	}
	return e.err.Error()
}
func (e *exitError) Unwrap() error { return e.err }

func exitWith(code int, err error) error { return &exitError{code: code, err: err} }

type globals struct {
	home    string
	json    bool
	noInput bool
	quiet   bool
	stdout  io.Writer
	stderr  io.Writer
}

func (g *globals) open() (*codec.Codec, error) {
	c, err := codec.Open(g.home)
	if err != nil {
		return nil, err
	}
	if !g.quiet && !g.json {
		c.Progress = g.stderr
	}
	return c, nil
}

func (g *globals) printJSON(v any) error {
	enc := json.NewEncoder(g.stdout)
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

func (g *globals) say(format string, args ...any) {
	if !g.quiet {
		fmt.Fprintf(g.stderr, format+"\n", args...)
	}
}

// New builds the root command.
func New(stdout, stderr io.Writer) *cobra.Command {
	g := &globals{stdout: stdout, stderr: stderr}
	name := filepath.Base(os.Args[0])
	if name != "mcodec" {
		name = "meeting-codec"
	}
	root := &cobra.Command{
		Use:   name,
		Short: "Encode meeting transcripts into a memory your agent can seek in milliseconds",
		Long: `Meeting Codec encodes meeting transcripts into a local memory: a keyframe of
what is true now, a delta per meeting, a ranked seek index and the verbatim
archive. Your agent reads only what answers the question, within a token budget.

Commands:
  encode   bring meetings in from a source (idempotent); apply agent digests
  seek     find the exact moments, ranked, within a token budget
  state    what is true now: open actions, standing decisions, who owes what
  stream   encode a call while it is happening
  export   hand the memory to another tool (mem0, zep, letta, cognee, obsidian)
  show     print a span's words and check its hash
  setup    install the skill into your agents and connect sources
  login    sign in to a meeting tool's MCP server (OAuth in your browser)
  logout   delete a saved MCP sign-in
  serve    MCP server over stdio (seek, state, show, pending, apply_digest)
  purge    delete the whole memory folder`,
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       codec.Version,
	}
	root.SetOut(stdout)
	root.SetErr(stderr)
	pf := root.PersistentFlags()
	pf.StringVar(&g.home, "home", "", "memory folder (default $MEETING_CODEC_HOME or ~/.meeting-codec)")
	pf.BoolVar(&g.json, "json", false, "machine-readable JSON on stdout")
	pf.BoolVar(&g.noInput, "no-input", false, "never prompt; fail instead (for scripts and agents)")
	pf.BoolVarP(&g.quiet, "quiet", "q", false, "no progress messages on stderr")
	root.PersistentPreRun = func(cmd *cobra.Command, args []string) {
		if g.home == "" {
			g.home = store.DefaultRoot()
		}
	}
	root.AddCommand(
		encodeCmd(g), seekCmd(g), stateCmd(g), streamCmd(g), exportCmd(g),
		showCmd(g), setupCmd(g), serveCmd(g), purgeCmd(g), loginCmd(g), logoutCmd(g),
	)
	return root
}

// Main runs the CLI and returns the process exit code.
func Main() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	root := New(os.Stdout, os.Stderr)
	err := root.ExecuteContext(ctx)
	if err == nil {
		return ExitOK
	}
	code := ExitError
	var ee *exitError
	if errors.As(err, &ee) {
		code = ee.code
	} else if errors.Is(err, store.ErrLocked) {
		code = ExitLocked
	}
	if ee == nil || ee.err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
	}
	return code
}
