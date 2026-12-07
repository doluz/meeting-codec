package tokens

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"testing"
)

// calibration.tsv holds real token counts (tiktoken cl100k_base and
// o200k_base) for seek and state outputs, transcripts, JSON, code, hashes,
// spans and text in seven languages. Estimate must never count fewer tokens
// than either tokenizer, so a --budget N output never runs over N.
func TestEstimateNeverUndercounts(t *testing.T) {
	f, err := os.Open("testdata/calibration.tsv")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	sc.Scan() // header
	var n, real, est int
	minRatio := 100.0
	minText := ""
	for sc.Scan() {
		cols := strings.SplitN(sc.Text(), "\t", 3)
		if len(cols) != 3 {
			t.Fatalf("bad row %q", sc.Text())
		}
		a, _ := strconv.Atoi(cols[0])
		b, _ := strconv.Atoi(cols[1])
		text := unescape(cols[2])
		want := max(a, b)
		got := Estimate(text)
		if got < want {
			t.Errorf("Estimate = %d < %d (cl100k %d, o200k %d) for %q", got, want, a, b, clip(text))
		}
		if want >= 20 && got*100 < want*115 {
			t.Errorf("Estimate = %d is less than 15%% over %d for %q", got, want, clip(text))
		}
		if r := float64(got) / float64(want); r < minRatio {
			minRatio, minText = r, text
		}
		n++
		real += want
		est += got
	}
	if n < 300 {
		t.Fatalf("only %d samples", n)
	}
	t.Logf("%d samples: estimate %d vs real %d tokens (×%.2f overall, ×%.2f at the tightest: %q)", n, est, real, float64(est)/float64(real), minRatio, clip(minText))
}

func unescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			switch s[i] {
			case 't':
				b.WriteByte('\t')
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			default:
				b.WriteByte(s[i])
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func clip(s string) string {
	if len(s) > 80 {
		return s[:80] + "…"
	}
	return s
}

func TestFits(t *testing.T) {
	if !Fits("", 0) || Fits("hello world", 1) || !Fits("hello", 100) {
		t.Error("Fits")
	}
}
