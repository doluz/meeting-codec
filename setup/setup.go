// Package setup installs the Meeting Codec skill into the coding agents on
// this machine and connects the MCP server. Every change is idempotent, every
// edited config file is backed up once, and --remove undoes it.
package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// ServerName is the MCP server name and the skill folder name.
const ServerName = "meeting-codec"

// mcpKind says how an agent registers an MCP server.
type mcpKind int

const (
	mcpNone mcpKind = iota // print the command for the user
	mcpCLI                 // run the agent's own `mcp add` command
	mcpJSON                // merge an entry into a JSON config file
)

// Agent describes one coding agent.
type Agent struct {
	Name     string
	Title    string
	Bins     []string // detected when any is on PATH
	Dirs     []string // detected when any exists (relative to the user's home)
	SkillDir string   // skills folder, relative to home
	MCP      mcpKind
	MCPFile  string // mcpJSON: config file, relative to home
	MCPEntry func(cmd []string) map[string]any
	AddCmd   func(cmd []string) []string // mcpCLI
	RmCmd    []string                    // mcpCLI
	Hook     bool                        // supports the SessionStart hook
}

func stdioEntry(cmd []string) map[string]any {
	return map[string]any{"command": cmd[0], "args": cmd[1:]}
}

// Agents is every agent setup knows, in install order.
var Agents = []Agent{
	{
		Name: "claude", Title: "Claude Code", Bins: []string{"claude"}, Dirs: []string{".claude"},
		SkillDir: ".claude/skills", MCP: mcpCLI, Hook: true,
		AddCmd: func(cmd []string) []string {
			return append([]string{"claude", "mcp", "add", "--scope", "user", ServerName, "--"}, cmd...)
		},
		RmCmd: []string{"claude", "mcp", "remove", "--scope", "user", ServerName},
	},
	{
		Name: "codex", Title: "Codex", Bins: []string{"codex"}, Dirs: []string{".codex"},
		SkillDir: ".agents/skills", MCP: mcpCLI,
		AddCmd: func(cmd []string) []string {
			return append([]string{"codex", "mcp", "add", ServerName, "--"}, cmd...)
		},
		RmCmd: []string{"codex", "mcp", "remove", ServerName},
	},
	{
		Name: "gemini", Title: "Gemini CLI", Bins: []string{"gemini"}, Dirs: []string{".gemini"},
		SkillDir: ".agents/skills", MCP: mcpJSON, MCPFile: ".gemini/settings.json", MCPEntry: stdioEntry,
	},
	{
		Name: "antigravity", Title: "Antigravity", Bins: []string{"antigravity"}, Dirs: []string{".gemini/antigravity"},
		SkillDir: ".agents/skills", MCP: mcpJSON, MCPFile: ".gemini/antigravity/mcp_config.json", MCPEntry: stdioEntry,
	},
	{
		Name: "cursor", Title: "Cursor", Bins: []string{"cursor-agent", "cursor"}, Dirs: []string{".cursor"},
		SkillDir: ".cursor/skills", MCP: mcpJSON, MCPFile: ".cursor/mcp.json", MCPEntry: stdioEntry,
	},
	{
		Name: "copilot", Title: "GitHub Copilot CLI", Bins: []string{"copilot"}, Dirs: []string{".copilot"},
		SkillDir: ".copilot/skills", MCP: mcpJSON, MCPFile: ".copilot/mcp-config.json",
		MCPEntry: func(cmd []string) map[string]any {
			return map[string]any{"type": "local", "command": cmd[0], "args": cmd[1:], "tools": []string{"*"}}
		},
	},
	{
		Name: "hermes", Title: "Hermes", Bins: []string{"hermes"}, Dirs: []string{".hermes"},
		SkillDir: ".hermes/skills", MCP: mcpNone,
	},
	{
		Name: "openclaw", Title: "OpenClaw", Bins: []string{"openclaw"}, Dirs: []string{".openclaw"},
		SkillDir: ".openclaw/skills", MCP: mcpNone,
	},
	{
		Name: "muse", Title: "Muse", Bins: []string{"muse"}, Dirs: []string{".muse"},
		SkillDir: ".agents/skills", MCP: mcpNone,
	},
}

// Options control a setup run.
type Options struct {
	UserHome string   // default: os.UserHomeDir()
	Bin      string   // the mcodec command agents should run; default: this executable
	Home     string   // memory folder passed as --home when it is not the default
	Only     []string // agent names; empty = every detected agent
	Skill    []byte   // SKILL.md contents
	Remove   bool     // undo instead of install
	DryRun   bool     // report what would change; change nothing
	NoMCP    bool
	NoHook   bool
	LookPath func(string) (string, error)                             // default exec.LookPath
	Run      func(ctx context.Context, argv []string) ([]byte, error) // default runs the command
}

// Action is one change setup made (or would make).
type Action struct {
	Agent  string `json:"agent"`
	What   string `json:"what"` // skill, mcp, hook
	Path   string `json:"path,omitempty"`
	Status string `json:"status"` // installed, unchanged, removed, absent, manual, failed, skipped
	Note   string `json:"note,omitempty"`
}

// Detect lists the agents found on this machine.
func Detect(opt Options) []Agent {
	opt = defaults(opt)
	var found []Agent
	for _, a := range Agents {
		if detected(a, opt) {
			found = append(found, a)
		}
	}
	return found
}

func detected(a Agent, opt Options) bool {
	for _, b := range a.Bins {
		if _, err := opt.LookPath(b); err == nil {
			return true
		}
	}
	for _, d := range a.Dirs {
		if st, err := os.Stat(filepath.Join(opt.UserHome, d)); err == nil && st.IsDir() {
			return true
		}
	}
	return false
}

func defaults(opt Options) Options {
	if opt.UserHome == "" {
		opt.UserHome, _ = os.UserHomeDir()
	}
	if opt.LookPath == nil {
		opt.LookPath = exec.LookPath
	}
	if opt.Run == nil {
		opt.Run = func(ctx context.Context, argv []string) ([]byte, error) {
			return exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput()
		}
	}
	if opt.Bin == "" {
		opt.Bin = "mcodec"
		if exe, err := os.Executable(); err == nil {
			if b := filepath.Base(exe); b == "mcodec" || b == "meeting-codec" {
				if r, err := filepath.EvalSymlinks(exe); err == nil {
					exe = r
				}
				opt.Bin = exe
			}
		}
	}
	return opt
}

// Command is the argv agents run for a subcommand, with --home when needed.
func (opt Options) Command(sub ...string) []string {
	cmd := append([]string{opt.Bin}, sub...)
	if opt.Home != "" {
		cmd = append(cmd, "--home", opt.Home)
	}
	return cmd
}

// Run installs (or removes) the skill, the MCP server and the hook for each
// selected agent. Errors for one agent do not stop the others.
func Run(ctx context.Context, opt Options) ([]Action, error) {
	opt = defaults(opt)
	if opt.UserHome == "" {
		return nil, errors.New("cannot find your home folder")
	}
	var agents []Agent
	if len(opt.Only) > 0 {
		for _, n := range opt.Only {
			a, ok := find(n)
			if !ok {
				return nil, fmt.Errorf("unknown agent %q (known: %s)", n, strings.Join(names(), ", "))
			}
			agents = append(agents, a)
		}
	} else {
		agents = Detect(opt)
	}
	var acts []Action
	skillDone := map[string]bool{}
	for _, a := range agents {
		dir := filepath.Join(opt.UserHome, a.SkillDir, ServerName)
		if !skillDone[dir] {
			skillDone[dir] = true
			acts = append(acts, skill(a, dir, opt))
		} else {
			acts = append(acts, Action{Agent: a.Name, What: "skill", Path: filepath.Join(dir, "SKILL.md"), Status: "unchanged", Note: "shared folder"})
		}
		if !opt.NoMCP {
			acts = append(acts, mcpServer(ctx, a, opt))
		}
		if a.Hook && !opt.NoHook {
			acts = append(acts, hook(a, opt))
		}
	}
	return acts, nil
}

func find(name string) (Agent, bool) {
	for _, a := range Agents {
		if a.Name == strings.ToLower(strings.TrimSpace(name)) {
			return a, true
		}
	}
	return Agent{}, false
}

func names() []string {
	var n []string
	for _, a := range Agents {
		n = append(n, a.Name)
	}
	return n
}

func skill(a Agent, dir string, opt Options) Action {
	path := filepath.Join(dir, "SKILL.md")
	act := Action{Agent: a.Name, What: "skill", Path: path}
	cur, err := os.ReadFile(path)
	exists := err == nil
	if opt.Remove {
		if !exists {
			act.Status = "absent"
			return act
		}
		if !opt.DryRun {
			if err := os.Remove(path); err != nil {
				return fail(act, err)
			}
			_ = os.Remove(dir) // only when empty
		}
		act.Status = "removed"
		return act
	}
	if exists && bytes.Equal(cur, opt.Skill) {
		act.Status = "unchanged"
		return act
	}
	if !opt.DryRun {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fail(act, err)
		}
		if err := writeAtomic(path, opt.Skill, 0o644); err != nil {
			return fail(act, err)
		}
	}
	act.Status = "installed"
	if exists {
		act.Note = "updated"
	}
	return act
}

func mcpServer(ctx context.Context, a Agent, opt Options) Action {
	cmd := opt.Command("serve")
	act := Action{Agent: a.Name, What: "mcp"}
	switch a.MCP {
	case mcpCLI:
		argv := a.AddCmd(cmd)
		if opt.Remove {
			argv = a.RmCmd
		}
		act.Path = strings.Join(argv, " ")
		if _, err := opt.LookPath(argv[0]); err != nil {
			act.Status, act.Note = "manual", "run: "+shellJoin(argv)
			return act
		}
		if opt.DryRun {
			act.Status = map[bool]string{true: "removed", false: "installed"}[opt.Remove]
			return act
		}
		out, err := opt.Run(ctx, argv)
		text := strings.ToLower(string(out))
		switch {
		case err == nil:
			act.Status = map[bool]string{true: "removed", false: "installed"}[opt.Remove]
		case !opt.Remove && strings.Contains(text, "already exists"):
			act.Status = "unchanged"
		case opt.Remove && (strings.Contains(text, "not found") || strings.Contains(text, "no mcp server")):
			act.Status = "absent"
		default:
			return fail(act, fmt.Errorf("%s: %s", shellJoin(argv), firstLine(string(out), err)))
		}
		return act
	case mcpJSON:
		path := filepath.Join(opt.UserHome, a.MCPFile)
		act.Path = path
		st, err := editJSON(path, opt, func(root map[string]any) bool {
			servers, _ := root["mcpServers"].(map[string]any)
			if opt.Remove {
				if _, ok := servers[ServerName]; !ok {
					return false
				}
				delete(servers, ServerName)
				return true
			}
			if servers == nil {
				servers = map[string]any{}
				root["mcpServers"] = servers
			}
			want := a.MCPEntry(cmd)
			if same(servers[ServerName], want) {
				return false
			}
			servers[ServerName] = want
			return true
		})
		if err != nil {
			return fail(act, err)
		}
		act.Status = st
		return act
	default:
		if opt.Remove {
			act.Status = "absent"
			return act
		}
		act.Status, act.Note = "manual", "add an MCP server named "+ServerName+" that runs: "+shellJoin(cmd)
		return act
	}
}

// hook adds `mcodec state --hook` as a SessionStart hook in
// ~/.claude/settings.json, unless the Meeting Codec plugin (which carries the
// same hook) is installed.
func hook(a Agent, opt Options) Action {
	path := filepath.Join(opt.UserHome, ".claude", "settings.json")
	act := Action{Agent: a.Name, What: "hook", Path: path}
	if !opt.Remove && pluginInstalled(opt.UserHome) {
		act.Status, act.Note = "skipped", "the meeting-codec plugin already adds this hook"
		return act
	}
	command := shellJoin(opt.Command("state", "--hook"))
	st, err := editJSON(path, opt, func(root map[string]any) bool {
		hooks, _ := root["hooks"].(map[string]any)
		groups, _ := hooks["SessionStart"].([]any)
		// Drop any earlier meeting-codec hook so a changed path is replaced.
		var kept []any
		found, changed := false, false
		for _, g := range groups {
			gm, _ := g.(map[string]any)
			list, _ := gm["hooks"].([]any)
			var keep []any
			for _, h := range list {
				hm, _ := h.(map[string]any)
				c, _ := hm["command"].(string)
				if strings.Contains(c, "state --hook") && (strings.Contains(c, "mcodec") || strings.Contains(c, "meeting-codec")) {
					if c == command && !opt.Remove && !found {
						found = true
						keep = append(keep, h)
						continue
					}
					changed = true
					continue
				}
				keep = append(keep, h)
			}
			if len(keep) == 0 && len(list) > 0 {
				changed = true
				continue
			}
			if gm != nil {
				gm["hooks"] = keep
			}
			kept = append(kept, g)
		}
		if !opt.Remove && !found {
			kept = append(kept, map[string]any{"hooks": []any{map[string]any{"type": "command", "command": command, "timeout": 10}}})
			changed = true
		}
		if !changed {
			return false
		}
		if hooks == nil {
			hooks = map[string]any{}
			root["hooks"] = hooks
		}
		if len(kept) == 0 {
			delete(hooks, "SessionStart")
			if len(hooks) == 0 {
				delete(root, "hooks")
			}
		} else {
			hooks["SessionStart"] = kept
		}
		return true
	})
	if err != nil {
		return fail(act, err)
	}
	act.Status = st
	return act
}

func pluginInstalled(home string) bool {
	data, err := os.ReadFile(filepath.Join(home, ".claude", "plugins", "installed_plugins.json"))
	return err == nil && bytes.Contains(data, []byte(`"`+ServerName+`@`))
}

// editJSON loads a JSON object file (or {} when absent), lets edit change it,
// and writes it back with a one-time backup. It refuses a file it cannot parse.
func editJSON(path string, opt Options, edit func(map[string]any) bool) (string, error) {
	data, err := os.ReadFile(path)
	exists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	root := map[string]any{}
	if exists && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, &root); err != nil {
			return "", fmt.Errorf("%s is not valid JSON; edit it by hand: %w", path, err)
		}
	}
	if !edit(root) {
		if opt.Remove {
			return "absent", nil
		}
		return "unchanged", nil
	}
	status := map[bool]string{true: "removed", false: "installed"}[opt.Remove]
	if opt.DryRun {
		return status, nil
	}
	mode := os.FileMode(0o644)
	if exists {
		if st, err := os.Stat(path); err == nil {
			mode = st.Mode().Perm()
		}
		bak := path + ".bak-meeting-codec"
		if _, err := os.Stat(bak); errors.Is(err, os.ErrNotExist) {
			if err := os.WriteFile(bak, data, mode); err != nil {
				return "", err
			}
		}
	} else if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(root); err != nil {
		return "", err
	}
	return status, writeAtomic(path, buf.Bytes(), mode)
}

func writeAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-"+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func same(a any, b map[string]any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

func fail(a Action, err error) Action {
	a.Status, a.Note = "failed", err.Error()
	return a
}

func firstLine(out string, err error) string {
	s := strings.TrimSpace(out)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if s == "" && err != nil {
		s = err.Error()
	}
	return s
}

func shellJoin(argv []string) string {
	q := make([]string, len(argv))
	for i, a := range argv {
		if a == "" || strings.ContainsAny(a, " \t\n'\"\\$`;&|<>()*?[]#~") {
			q[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		} else {
			q[i] = a
		}
	}
	return strings.Join(q, " ")
}
