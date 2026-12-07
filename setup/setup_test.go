package setup

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeEnv struct {
	home string
	bins map[string]bool
	ran  [][]string
	mcp  map[string]bool // agent -> registered
}

func newEnv(t *testing.T, dirs []string, bins ...string) *fakeEnv {
	t.Helper()
	e := &fakeEnv{home: t.TempDir(), bins: map[string]bool{}, mcp: map[string]bool{}}
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(e.home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, b := range bins {
		e.bins[b] = true
	}
	return e
}

func (e *fakeEnv) opts(remove bool) Options {
	return Options{
		UserHome: e.home, Bin: "/usr/local/bin/mcodec", Skill: []byte("---\nname: meeting-codec\n---\nskill body\n"), Remove: remove,
		LookPath: func(b string) (string, error) {
			if e.bins[b] {
				return "/usr/bin/" + b, nil
			}
			return "", errors.New("not found")
		},
		Run: func(_ context.Context, argv []string) ([]byte, error) {
			e.ran = append(e.ran, argv)
			agent := argv[0]
			switch {
			case argv[2] == "add" && e.mcp[agent]:
				return []byte("MCP server meeting-codec already exists"), errors.New("exit 1")
			case argv[2] == "add":
				e.mcp[agent] = true
			case argv[2] == "remove" && !e.mcp[agent]:
				return []byte("No MCP server found with name: meeting-codec"), errors.New("exit 1")
			case argv[2] == "remove":
				delete(e.mcp, agent)
			}
			return nil, nil
		},
	}
}

func status(acts []Action) map[string]string {
	m := map[string]string{}
	for _, a := range acts {
		m[a.Agent+"/"+a.What] = a.Status
	}
	return m
}

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// T23 (install part): setup installs into each detected agent, idempotently,
// keeps the user's settings, and --remove undoes it.
func TestT23InstallDetectedAgents(t *testing.T) {
	e := newEnv(t, []string{".claude", ".cursor", ".gemini", ".hermes"}, "claude", "codex")
	settings := filepath.Join(e.home, ".claude", "settings.json")
	userSettings := `{"model": "opus", "hooks": {"SessionStart": [{"hooks": [{"type": "command", "command": "echo hi"}]}]}}`
	if err := os.WriteFile(settings, []byte(userSettings), 0o600); err != nil {
		t.Fatal(err)
	}
	cursor := filepath.Join(e.home, ".cursor", "mcp.json")
	if err := os.WriteFile(cursor, []byte(`{"mcpServers": {"other": {"command": "x"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	acts, err := Run(context.Background(), e.opts(false))
	if err != nil {
		t.Fatal(err)
	}
	st := status(acts)
	for _, k := range []string{"claude/skill", "claude/mcp", "claude/hook", "codex/skill", "codex/mcp", "cursor/skill", "cursor/mcp", "gemini/mcp", "hermes/skill"} {
		if st[k] != "installed" {
			t.Errorf("%s = %q, want installed (all: %v)", k, st[k], st)
		}
	}
	if st["hermes/mcp"] != "manual" {
		t.Errorf("hermes/mcp = %q, want manual", st["hermes/mcp"])
	}
	if _, ok := st["copilot/skill"]; ok {
		t.Error("installed into an agent that is not on this machine")
	}
	for _, p := range []string{".claude/skills", ".agents/skills", ".cursor/skills", ".hermes/skills"} {
		if _, err := os.Stat(filepath.Join(e.home, p, ServerName, "SKILL.md")); err != nil {
			t.Errorf("no skill in %s: %v", p, err)
		}
	}
	want := []string{"claude", "mcp", "add", "--scope", "user", ServerName, "--", "/usr/local/bin/mcodec", "serve"}
	if len(e.ran) == 0 || strings.Join(e.ran[0], " ") != strings.Join(want, " ") {
		t.Errorf("ran %v", e.ran)
	}
	// Claude settings keep the user's own values and hooks.
	s := readJSON(t, settings)
	if s["model"] != "opus" {
		t.Error("lost the user's model setting")
	}
	groups := s["hooks"].(map[string]any)["SessionStart"].([]any)
	var cmds []string
	for _, g := range groups {
		for _, h := range g.(map[string]any)["hooks"].([]any) {
			cmds = append(cmds, h.(map[string]any)["command"].(string))
		}
	}
	if strings.Join(cmds, "|") != "echo hi|/usr/local/bin/mcodec state --hook" {
		t.Errorf("hook commands = %v", cmds)
	}
	if b, err := os.ReadFile(settings + ".bak-meeting-codec"); err != nil || string(b) != userSettings {
		t.Errorf("no backup of the user's settings: %v", err)
	}
	c := readJSON(t, cursor)["mcpServers"].(map[string]any)
	if c["other"] == nil || c[ServerName] == nil {
		t.Errorf("cursor mcp.json = %v", c)
	}

	// Idempotent: a second run changes nothing.
	snap := func() string {
		var b strings.Builder
		filepath.Walk(e.home, func(p string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() {
				data, _ := os.ReadFile(p)
				b.WriteString(p + "\n" + string(data) + "\n")
			}
			return nil
		})
		return b.String()
	}
	before := snap()
	acts, err = Run(context.Background(), e.opts(false))
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range acts {
		if a.Status != "unchanged" && a.Status != "manual" {
			t.Errorf("second run: %s/%s = %s", a.Agent, a.What, a.Status)
		}
	}
	if snap() != before {
		t.Error("second run changed files")
	}

	// Remove undoes it and keeps the user's own config.
	if _, err := Run(context.Background(), e.opts(true)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.home, ".claude/skills", ServerName, "SKILL.md")); !errors.Is(err, os.ErrNotExist) {
		t.Error("skill not removed")
	}
	s = readJSON(t, settings)
	if s["model"] != "opus" || strings.Contains(mustJSON(s), "state --hook") || !strings.Contains(mustJSON(s), "echo hi") {
		t.Errorf("settings after remove: %s", mustJSON(s))
	}
	c = readJSON(t, cursor)["mcpServers"].(map[string]any)
	if c["other"] == nil || c[ServerName] != nil {
		t.Errorf("cursor after remove: %v", c)
	}
	if len(e.mcp) != 0 {
		t.Errorf("MCP still registered: %v", e.mcp)
	}
}

// The plugin carries the hook, so setup does not add a second one.
func TestHookSkippedWithPlugin(t *testing.T) {
	e := newEnv(t, []string{".claude/plugins"}, "claude")
	os.WriteFile(filepath.Join(e.home, ".claude/plugins/installed_plugins.json"), []byte(`{"plugins":{"meeting-codec@doluz":[{}]}}`), 0o644)
	acts, err := Run(context.Background(), e.opts(false))
	if err != nil {
		t.Fatal(err)
	}
	if st := status(acts); st["claude/hook"] != "skipped" {
		t.Errorf("hook = %q, want skipped", st["claude/hook"])
	}
}

// A config file that is not valid JSON is never overwritten.
func TestBrokenConfigRefused(t *testing.T) {
	e := newEnv(t, []string{".cursor"})
	path := filepath.Join(e.home, ".cursor", "mcp.json")
	os.WriteFile(path, []byte(`{"mcpServers": {`), 0o644)
	acts, _ := Run(context.Background(), e.opts(false))
	if st := status(acts); st["cursor/mcp"] != "failed" {
		t.Errorf("cursor/mcp = %q, want failed", st["cursor/mcp"])
	}
	if b, _ := os.ReadFile(path); string(b) != `{"mcpServers": {` {
		t.Error("broken config was overwritten")
	}
}

func TestDryRunChangesNothing(t *testing.T) {
	e := newEnv(t, []string{".claude", ".cursor"}, "claude")
	o := e.opts(false)
	o.DryRun = true
	acts, err := Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if len(acts) == 0 || len(e.ran) != 0 {
		t.Errorf("acts %v ran %v", acts, e.ran)
	}
	var n int
	filepath.Walk(e.home, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			n++
		}
		return nil
	})
	if n != 0 {
		t.Errorf("dry run wrote %d files", n)
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
