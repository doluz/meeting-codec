package compact

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGolden(t *testing.T) {
	f, err := os.Open(filepath.Join("testdata", "golden.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows := 0
	sc := bufio.NewScanner(f)
	for line := 1; sc.Scan(); line++ {
		text := sc.Text()
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		in, want, ok := strings.Cut(text, "\t")
		if !ok {
			t.Fatalf("golden.tsv:%d: no tab", line)
		}
		rows++
		if got := Text(in); got != want {
			t.Errorf("golden.tsv:%d: Text(%q)\n got  %q\n want %q", line, in, got, want)
		}
		// Compaction is idempotent: a second pass changes nothing.
		if got := Text(want); got != want {
			t.Errorf("golden.tsv:%d: Text(%q) = %q, want it unchanged", line, want, got)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if rows < 40 {
		t.Errorf("golden.tsv has %d rows, want at least 40", rows)
	}
}

func TestEmpty(t *testing.T) {
	for _, in := range []string{"", "   ", "\n\t", ", .", "—"} {
		if got := Text(in); got != "" {
			t.Errorf("Text(%q) = %q, want empty", in, got)
		}
	}
}

func FuzzText(f *testing.F) {
	for _, s := range []string{"Um, so we, uh, we need to, you know, ship it.", "I- I think", "we—we", "No, not Q1. Q2.", "日本語", "Uh... um..."} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got := Text(s)
		if got != strings.TrimSpace(got) {
			t.Fatalf("Text(%q) = %q has outer spaces", s, got)
		}
	})
}
