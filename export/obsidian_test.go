package export

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

// readTree returns every regular file under dir (slash path -> content).
func readTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = string(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func exportVault(t *testing.T, in *Input, vault string) *Report {
	t.Helper()
	tg, err := New("markdown")
	if err != nil {
		t.Fatal(err)
	}
	rep, err := tg.Export(context.Background(), in, Options{Target: map[string]string{"vault": vault}})
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestObsidianGolden(t *testing.T) {
	in := loadInput(t)
	vault := t.TempDir()
	rep := exportVault(t, in, vault)
	got := readTree(t, vault)
	if rep.Created != len(got) || rep.Updated+rep.Deleted+rep.Skipped != 0 {
		t.Fatalf("report %+v for %d files", *rep, len(got))
	}
	golden := filepath.Join("testdata", "obsidian")
	if *update {
		if err := os.RemoveAll(golden); err != nil {
			t.Fatal(err)
		}
		for rel, content := range got {
			p := filepath.Join(golden, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	want := readTree(t, golden)
	if g, w := strings.Join(sortedKeys(got), "\n"), strings.Join(sortedKeys(want), "\n"); g != w {
		t.Fatalf("vault files:\n%s\nwant:\n%s", g, w)
	}
	for rel, w := range want {
		if got[rel] != w {
			t.Errorf("%s differs from golden (run go test ./export -run TestObsidianGolden -update):\n--- got\n%s\n--- want\n%s", rel, got[rel], w)
		}
	}
	for rel := range got {
		st, err := os.Stat(filepath.Join(vault, filepath.FromSlash(rel)))
		if err != nil || runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 { // Windows has no POSIX modes
			t.Errorf("%s mode %v %v", rel, st.Mode().Perm(), err)
		}
	}
}

func TestObsidianDeterministic(t *testing.T) {
	in := loadInput(t)
	first := renderVault(in)
	for i := 0; i < 20; i++ {
		again := renderVault(in)
		for k, v := range first {
			if again[k] != v {
				t.Fatalf("render %d differs at %s", i, k)
			}
		}
		if len(again) != len(first) {
			t.Fatal("render changes the file set")
		}
	}
	a, b := t.TempDir(), t.TempDir()
	exportVault(t, in, a)
	in2 := loadInput(t)
	exportVault(t, in2, b)
	ta, tb := readTree(t, a), readTree(t, b)
	if len(ta) != len(tb) {
		t.Fatalf("%d vs %d files", len(ta), len(tb))
	}
	for k, v := range ta {
		if tb[k] != v {
			t.Errorf("%s differs between two exports", k)
		}
	}

	// A re-export with unchanged input writes nothing: no file, no ledger.
	old := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	stats := map[string]os.FileInfo{}
	ledger := ledgerPath(in.Root, "obsidian")
	paths := []string{ledger}
	for rel := range ta {
		paths = append(paths, filepath.Join(a, filepath.FromSlash(rel)))
	}
	for _, p := range paths {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
		st, _ := os.Stat(p)
		stats[p] = st
	}
	rep := exportVault(t, in, a)
	if rep.Skipped != len(ta) || rep.Created+rep.Updated+rep.Deleted != 0 {
		t.Fatalf("re-export report %+v", *rep)
	}
	for _, p := range paths {
		st, err := os.Stat(p)
		if err != nil || !os.SameFile(st, stats[p]) || !st.ModTime().Equal(old) {
			t.Errorf("%s was rewritten", p)
		}
	}
}

func TestObsidianLeavesUserFilesAlone(t *testing.T) {
	in := loadInput(t)
	vault := t.TempDir()
	mine := map[string]string{
		"Notes/mine.md":     "my own note\n",
		"Meetings/mine.md":  "my meeting notes\n",
		"Topics/Roadmap.md": "my roadmap, not the export's\n",
		"State.md.bak":      "backup\n",
	}
	for rel, c := range mine {
		p := filepath.Join(vault, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	checkMine := func() {
		t.Helper()
		got := readTree(t, vault)
		for rel, c := range mine {
			if got[rel] != c {
				t.Errorf("user file %s changed: %q", rel, got[rel])
			}
		}
	}

	rep := exportVault(t, in, vault)
	checkMine()
	conflict := false
	for _, it := range rep.Items {
		if it.Key == "file:Topics/Roadmap.md" {
			conflict = it.Action == ActionConflict
		}
	}
	if !conflict {
		t.Error("colliding user file not reported as a conflict")
	}

	// The user edits an exported page; the next export leaves it alone.
	bob := filepath.Join(vault, "People", "Bob Lee.md")
	edited := readTree(t, vault)["People/Bob Lee.md"] + "\nmy edit\n"
	if err := os.WriteFile(bob, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	mine["People/Bob Lee.md"] = edited

	// Drop the second meeting and change Bob's decision.
	in.Meetings = in.Meetings[:1]
	in.Meetings[0].Deltas[1].Text = "Use Postgres 17 for the ledger"
	rep = exportVault(t, in, vault)
	checkMine()
	got := readTree(t, vault)
	for _, gone := range []string{"Meetings/2026-01-12-weekly.md", "Transcripts/2026-01-12-weekly.md", "Topics/Export launch.md"} {
		if _, ok := got[gone]; ok {
			t.Errorf("%s not deleted", gone)
		}
	}
	if !strings.Contains(got["Meetings/2026-01-05-weekly.md"], "Postgres 17") {
		t.Error("changed meeting page not updated")
	}
	if rep.Deleted != 3 {
		t.Errorf("report %+v, want 3 deletes", *rep)
	}
	if l, _ := os.ReadFile(ledgerPath(in.Root, "obsidian")); strings.Contains(string(l), "People/Bob Lee.md") || strings.Contains(string(l), "Topics/Roadmap.md") {
		t.Errorf("ledger still owns user files:\n%s", l)
	}
}

func TestObsidianDryRunAndVaultRequired(t *testing.T) {
	in := loadInput(t)
	vault := filepath.Join(t.TempDir(), "vault")
	tg, _ := New("obsidian")
	rep, err := tg.Export(context.Background(), in, Options{DryRun: true, Target: map[string]string{"vault": vault}})
	if err != nil || rep.Created == 0 {
		t.Fatalf("dry run %+v %v", rep, err)
	}
	if _, err := os.Stat(vault); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("dry run created the vault: %v", err)
	}
	if _, err := os.Stat(ledgerPath(in.Root, "obsidian")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("dry run wrote a ledger: %v", err)
	}
	if _, err := tg.Export(context.Background(), in, Options{}); err == nil || !strings.Contains(err.Error(), "vault") {
		t.Errorf("missing vault: %v", err)
	}
	// A ledger written for one vault is not applied to another.
	exportVault(t, in, filepath.Join(t.TempDir(), "a"))
	if _, err := tg.Export(context.Background(), in, Options{Target: map[string]string{"vault": filepath.Join(t.TempDir(), "b")}}); err == nil {
		t.Error("ledger reused for a different vault")
	}
}

func TestFileName(t *testing.T) {
	for in, want := range map[string]string{"Alice Smith": "Alice Smith", "a/b\\c": "a-b-c", "../x": "-x", "  ..  ": "untitled", "Q3: [plan]#1": "Q3- -plan--1"} {
		if got := fileName(in); got != want {
			t.Errorf("fileName(%q) = %q, want %q", in, got, want)
		}
	}
}
