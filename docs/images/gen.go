//go:build ignore

// gen writes the README figures as SVG, one light and one dark file each.
// Figure 2 reads the measured numbers from bench/results.
//
//	go run ./docs/images/gen.go
package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
)

type theme struct {
	name                          string
	bg, fg, muted, line, box, hi  string
	accent, accentBox, s1, s2, s3 string
}

var themes = []theme{
	{name: "light", bg: "#ffffff", fg: "#1f2328", muted: "#59636e", line: "#d1d9e0", box: "#f6f8fa", hi: "#ddf4ff",
		accent: "#0969da", accentBox: "#eef6ff", s1: "#257de0", s2: "#f47230", s3: "#8c959f"},
	{name: "dark", bg: "#0d1117", fg: "#e6edf3", muted: "#9198a1", line: "#3d444d", box: "#151b23", hi: "#0c2d6b",
		accent: "#4493f8", accentBox: "#0f1f33", s1: "#338ced", s2: "#e76624", s3: "#656c76"},
}

const sans = `-apple-system, BlinkMacSystemFont, 'Segoe UI', Helvetica, Arial, sans-serif`
const mono = `ui-monospace, SFMono-Regular, Menlo, Consolas, monospace`

type svg struct {
	b    strings.Builder
	t    theme
	w, h int
}

func newSVG(t theme, w, h int, title string) *svg {
	s := &svg{t: t, w: w, h: h}
	fmt.Fprintf(&s.b, `<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 0 %d %d" role="img" aria-label="%s">`+"\n", w, h, w, h, esc(title))
	fmt.Fprintf(&s.b, "<title>%s</title>\n", esc(title))
	fmt.Fprintf(&s.b, `<defs><marker id="arr" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M0,0 L10,5 L0,10 z" fill="%s"/></marker></defs>`+"\n", t.muted)
	fmt.Fprintf(&s.b, `<rect width="%d" height="%d" rx="12" fill="%s"/>`+"\n", w, h, t.bg)
	return s
}

func esc(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
}

// text draws one line. anchor is start, middle or end.
func (s *svg) text(x, y float64, size float64, color, weight, anchor, family, v string) {
	fmt.Fprintf(&s.b, `<text x="%.1f" y="%.1f" font-family="%s" font-size="%.1f" font-weight="%s" fill="%s" text-anchor="%s">%s</text>`+"\n",
		x, y, family, size, weight, color, anchor, esc(v))
}

func (s *svg) rect(x, y, w, h, r float64, fill, stroke string, dash bool) {
	d := ""
	if dash {
		d = ` stroke-dasharray="5 4"`
	}
	fmt.Fprintf(&s.b, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="%.1f" fill="%s" stroke="%s" stroke-width="1"%s/>`+"\n", x, y, w, h, r, fill, stroke, d)
}

func (s *svg) arrow(x1, y1, x2, y2 float64) {
	fmt.Fprintf(&s.b, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="%s" stroke-width="1.5" marker-end="url(#arr)"/>`+"\n", x1, y1, x2, y2, s.t.muted)
}

func (s *svg) line(x1, y1, x2, y2 float64, color string, dash bool) {
	d := ""
	if dash {
		d = ` stroke-dasharray="4 4"`
	}
	fmt.Fprintf(&s.b, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="%s" stroke-width="1"%s/>`+"\n", x1, y1, x2, y2, color, d)
}

// card is a box with a bold title and a muted second line.
func (s *svg) card(x, y, w, h float64, title, sub string, fill, stroke string) {
	s.rect(x, y, w, h, 8, fill, stroke, false)
	if sub == "" {
		s.text(x+w/2, y+h/2+5, 14, s.t.fg, "600", "middle", sans, title)
		return
	}
	s.text(x+w/2, y+h/2-3, 14, s.t.fg, "600", "middle", sans, title)
	s.text(x+w/2, y+h/2+15, 12, s.t.muted, "400", "middle", sans, sub)
}

func (s *svg) label(x, y float64, v string) {
	s.text(x, y, 11, s.t.muted, "600", "start", sans, strings.ToUpper(v))
}

func (s *svg) write(name string) {
	s.b.WriteString("</svg>\n")
	path := filepath.Join("docs", "images", name+"-"+s.t.name+".svg")
	if err := os.WriteFile(path, []byte(s.b.String()), 0o644); err != nil {
		panic(err)
	}
}

// measured holds the numbers the figures quote, read from bench/results.
var measured struct {
	paste, codec map[int]int // median tokens per question, by meeting count
	seek         map[int]int
	p99          float64 // seek p99 in ms at the largest run
	largest      int
}

func load() {
	measured.paste, measured.codec, measured.seek = map[int]int{}, map[int]int{}, map[int]int{}
	for _, n := range []int{1, 5, 40, 500} {
		data, err := os.ReadFile(filepath.Join("bench", "results", fmt.Sprintf("results-%d.json", n)))
		if err != nil {
			fmt.Fprintf(os.Stderr, "run the benchmark first: go run ./bench -meetings %d -out bench/results\n", n)
			os.Exit(1)
		}
		var r benchReport
		if err := json.Unmarshal(data, &r); err != nil {
			panic(err)
		}
		for _, w := range r.Report.Ways {
			switch w.Way {
			case "paste":
				measured.paste[n] = w.Median
			case "codec-per-session":
				measured.codec[n] = w.Median
			case "seek":
				measured.seek[n] = w.Median
				if n >= measured.largest {
					measured.largest, measured.p99 = n, w.P99
				}
			}
		}
	}
}

func main() {
	load()
	for _, t := range themes {
		fig1(t)
		fig3(t)
		fig4(t)
		fig5(t)
		fig2(t)
	}
}

// Figure 1: any source in, one encoded memory, any reader out.
func fig1(t theme) {
	s := newSVG(t, 960, 500, "Meeting Codec: sources in, one encoded memory, readers out")
	up := [][2]string{
		{"Fathom · Fireflies", "API connectors"},
		{"Granola · MeetStream", "API connectors, live stream"},
		{"Read AI", "API connector"},
		{"Otter", "export files"},
		{"Any JSON API", "one JSON adapter"},
		{"Any file", ".vtt .srt .txt .json .md"},
	}
	down := [][2]string{
		{"Your agent", "Claude Code, Codex, Cursor"},
		{"MCP clients", "mcodec serve"},
		{"Memory tools", "Mem0, Zep, Letta, Cognee"},
		{"Notes vaults", "Obsidian, Markdown"},
	}
	s.label(24, 36, "Upstream")
	for i, u := range up {
		y := 50 + float64(i)*64
		s.card(24, y, 200, 52, u[0], u[1], t.box, t.line)
		s.arrow(226, y+26, 262, y+26)
	}
	// The codec.
	cx, cw := 268.0, 424.0
	s.rect(cx, 50, cw, 370, 12, t.accentBox, t.accent, false)
	s.text(cx+cw/2, 76, 15, t.fg, "700", "middle", sans, "Meeting Codec")
	s.text(cx+cw/2, 94, 12, t.muted, "400", "middle", sans, "one Go binary, on your machine")
	s.label(cx+16, 120, "Encode")
	enc := [][2]string{{"Normalize", "spans, revisions"}, {"Resolve identity", "one person, any source"}, {"Align", "merge duplicates"}}
	for i, e := range enc {
		s.card(cx+16+float64(i)*132, 128, 124, 48, e[0], e[1], t.bg, t.line)
	}
	s.rect(cx+16, 186, cw-32, 30, 6, t.bg, t.line, false)
	s.text(cx+cw/2, 206, 12, t.fg, "400", "middle", sans, "Event log · append-only · every span hashed")
	s.label(cx+16, 240, "Build")
	build := [][2]string{
		{"Keyframe", "state now, ≤ 2k tokens"}, {"Deltas", "outline + digest"}, {"Graph", "who, what, when"},
		{"Seek index", fmt.Sprintf("ranked, p99 %s", ms(measured.p99))}, {"Source", "compact transcript"}, {"Archive", "verbatim, zstd"},
	}
	for i, b := range build {
		x := cx + 16 + float64(i%3)*132
		y := 250 + float64(i/3)*80
		s.card(x, y, 124, 64, b[0], b[1], t.bg, t.line)
	}
	s.label(724, 36, "Downstream")
	for i, d := range down {
		y := 50 + float64(i)*84
		s.arrow(694, y+30, 728, y+30)
		s.card(732, y, 204, 60, d[0], d[1], t.box, t.line)
	}
	s.text(480, 456, 13, t.fg, "400", "middle", sans, "Every item in every layer, and every export, carries its span:")
	s.text(480, 478, 13, t.accent, "400", "middle", mono, "meeting@rev:start-end #hash")
	s.write("fig1-pipeline")
}

type benchReport struct {
	Report struct {
		Meetings int `json:"meetings"`
		Ways     []struct {
			Way    string  `json:"way"`
			Median int     `json:"median_tokens"`
			P99    float64 `json:"p99_ms"`
		} `json:"ways"`
	} `json:"report"`
}

// Figure 2: tokens an agent reads per question, measured.
func fig2(t theme) {
	sizes := []int{1, 5, 40, 500}
	type point struct{ paste, codec int }
	var pts []point
	for _, n := range sizes {
		pts = append(pts, point{measured.paste[n], measured.codec[n]})
	}
	s := newSVG(t, 880, 420, "Tokens an agent reads per question: paste the transcripts versus Meeting Codec, log scale")
	s.text(32, 40, 16, t.fg, "700", "start", sans, "Tokens an agent reads to answer one question")
	s.text(32, 60, 12, t.muted, "400", "start", sans, "median, log scale · 30-minute synthetic meetings · codec = seek + keyframe once per 5-question session")
	// Legend.
	s.rect(560, 30, 12, 12, 3, t.s1, "none", false)
	s.text(578, 41, 12, t.fg, "400", "start", sans, "paste every transcript")
	s.rect(728, 30, 12, 12, 3, t.s2, "none", false)
	s.text(746, 41, 12, t.fg, "400", "start", sans, "Meeting Codec")

	x0, x1, y0, y1 := 92.0, 848.0, 352.0, 92.0 // plot box; y0 is the baseline
	lo, hi := 2.0, 7.0                         // 100 to 10M
	ty := func(v float64) float64 { return y0 - (math.Log10(v)-lo)/(hi-lo)*(y0-y1) }
	for e := lo; e <= hi; e++ {
		y := ty(math.Pow(10, e))
		s.line(x0, y, x1, y, t.line, false)
		s.text(x0-10, y+4, 11, t.muted, "400", "end", sans, short(math.Pow(10, e)))
	}
	// The context window of a large model.
	cy := ty(200_000)
	s.line(x0, cy, x1, cy, t.muted, true)
	s.text(x0+8, cy-6, 11, t.muted, "400", "start", sans, "200k context window")

	gw := (x1 - x0) / float64(len(sizes))
	bw := 44.0
	for i, n := range sizes {
		gx := x0 + gw*float64(i) + gw/2
		for j, v := range []int{pts[i].paste, pts[i].codec} {
			color := t.s1
			if j == 1 {
				color = t.s2
			}
			x := gx - bw - 1 + float64(j)*(bw+2)
			y := ty(float64(max(v, 100)))
			// Rounded top, square base.
			fmt.Fprintf(&s.b, `<path d="M%.1f,%.1f V%.1f Q%.1f,%.1f %.1f,%.1f H%.1f Q%.1f,%.1f %.1f,%.1f V%.1f Z" fill="%s"><title>%s</title></path>`+"\n",
				x, y0, y+4, x, y, x+4, y, x+bw-4, x+bw, y, x+bw, y+4, y0, color, esc(fmt.Sprintf("%s: %d tokens", []string{"paste", "codec"}[j], v)))
			s.text(x+bw/2, y-6, 12, t.fg, "600", "middle", sans, short(float64(v)))
		}
		word := "meetings"
		if n == 1 {
			word = "meeting"
		}
		s.text(gx, y0+22, 12, t.fg, "600", "middle", sans, fmt.Sprintf("%d %s", n, word))
		s.text(gx, y0+40, 11, t.muted, "400", "middle", sans, fmt.Sprintf("%s less", ratio(pts[i].paste, pts[i].codec)))
	}
	s.line(x0, y0, x1, y0, t.muted, false)
	s.write("fig2-tokens")
}

func short(v float64) string {
	switch {
	case v >= 1e6:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", v/1e6), ".0") + "M"
	case v >= 1e3:
		if v >= 1e5 {
			return fmt.Sprintf("%.0fk", v/1e3)
		}
		return strings.TrimSuffix(fmt.Sprintf("%.1f", v/1e3), ".0") + "k"
	}
	return fmt.Sprintf("%.0f", v)
}

func ratio(paste, codec int) string {
	if codec <= 0 {
		return "-"
	}
	return fmt.Sprintf("%.0f×", float64(paste)/float64(codec))
}

// Figure 3: the bitrate ladder.
func fig3(t theme) {
	s := newSVG(t, 880, 450, "The bitrate ladder: five rungs, each pointing into the one below")
	rows := []struct{ name, what, size, term string }{
		{"Keyframe", "state now: open actions, decisions, who owes what", "≤ 2k tokens, loaded at session start", "I-frame"},
		{"Deltas", "per meeting: outline (where) and digest (what changed)", "read only when a seek lands on them", "P-frames"},
		{"Seek index", "ranked words, people, topics, decisions, time", fmt.Sprintf("never read by the model · p99 %s at %d meetings", ms(measured.p99), measured.largest), "seek index"},
		{"Source", "compact transcript: every word that matters, by speaker", "a window sized to the budget", "full-quality stream"},
		{"Archive", "verbatim source, compressed: every word, every copy", "exact quotes and hash checks", "lossless master"},
	}
	s.label(40, 40, "Rung")
	s.label(640, 40, "Codec term")
	for i, r := range rows {
		y := 56 + float64(i)*72
		inset := float64(4-i) * 22
		fill, stroke := t.box, t.line
		if i == 0 {
			fill, stroke = t.accentBox, t.accent
		}
		s.rect(40+inset, y, 560-2*inset, 60, 8, fill, stroke, false)
		s.text(40+inset+16, y+25, 15, t.fg, "700", "start", sans, r.name)
		s.text(40+inset+16, y+45, 12, t.muted, "400", "start", sans, r.what)
		s.text(640, y+25, 13, t.fg, "600", "start", sans, r.term)
		s.text(640, y+45, 12, t.muted, "400", "start", sans, r.size)
		if i < len(rows)-1 {
			s.arrow(320, y+61, 320, y+71)
		}
	}
	s.text(40, 432, 12, t.muted, "400", "start", sans, "Nothing is summarized away: every rung cites spans, and every span resolves to the verbatim archive.")
	s.write("fig3-ladder")
}

// Figure 4: a keyframe per week, a delta per call.
func fig4(t theme) {
	s := newSVG(t, 880, 280, "Keyframes and deltas: state now is the last keyframe plus the deltas since")
	y := 120.0
	s.line(40, y, 820, y, t.line, false)
	frames := []string{"K", "Δ", "Δ", "Δ", "Δ", "K", "Δ", "Δ", "Δ", "Δ", "live"}
	x := 56.0
	var kx []float64
	for i, f := range frames {
		w := 44.0
		if f == "K" {
			w = 56
		}
		if f == "live" {
			w = 60
		}
		fill, stroke := t.box, t.line
		switch {
		case f == "K":
			fill, stroke = t.accentBox, t.accent
			kx = append(kx, x)
		case f == "live":
			fill = t.bg
		}
		h := 44.0
		if f == "K" {
			h = 64
		}
		fmt.Fprintf(&s.b, `<g>`)
		s.rect(x, y-h/2, w, h, 6, fill, stroke, f == "live")
		s.text(x+w/2, y+5, 14, t.fg, "700", "middle", sans, f)
		s.b.WriteString("</g>\n")
		x += w + 12
		if i == 4 {
			x += 20
		}
	}
	s.label(kx[0], 64, "Week 1")
	s.label(kx[1], 64, "Week 2")
	s.text(kx[0]+28, 176, 12, t.muted, "400", "middle", sans, "keyframe")
	s.text(kx[0]+56+12+22, 176, 12, t.muted, "400", "middle", sans, "a call")
	s.text(x-42, 176, 12, t.muted, "400", "middle", sans, "the call now")
	// Brace for "now".
	s.line(kx[1], 204, x-12, 204, t.accent, false)
	s.line(kx[1], 198, kx[1], 210, t.accent, false)
	s.line(x-12, 198, x-12, 210, t.accent, false)
	mid := (kx[1] + x - 12) / 2
	s.text(mid, 230, 13, t.fg, "600", "middle", sans, "state now = last keyframe + deltas since")
	s.text(mid, 250, 12, t.muted, "400", "middle", sans, "≤ 2k tokens + a few hundred, however long the history")
	s.text(kx[0]+120, 230, 12, t.muted, "400", "middle", sans, "older weeks: never re-read, only seeked")
	s.write("fig4-keyframes")
}

// Figure 5: seek with a budget.
func fig5(t theme) {
	s := newSVG(t, 960, 300, "Seek with a budget: the narrowing happens in a local index, not in the model")
	steps := [][2]string{
		{"Question", "--budget 1500"},
		{"Seek index", fmt.Sprintf("0 model tokens · p99 %s", ms(measured.p99))},
		{"Hits", "at the size that fits"},
		{"Exact words", "source window or verbatim"},
		{"Answer", "quote, m:ss, hash check"},
	}
	x := 24.0
	w := 168.0
	for i, st := range steps {
		fill, stroke := t.box, t.line
		if i == 1 {
			fill, stroke = t.accentBox, t.accent
		}
		s.card(x, 150, w, 60, st[0], st[1], fill, stroke)
		if i < len(steps)-1 {
			s.arrow(x+w+2, 180, x+w+20, 180)
		}
		x += w + 22
	}
	// The keyframe shortcut.
	s.card(24, 40, w, 60, "Keyframe", "already in context, ≤ 2k", t.accentBox, t.accent)
	ax := 24 + 4*(w+22) + w/2 // above the Answer card
	s.line(24+w+2, 70, ax, 70, t.muted, false)
	s.arrow(ax, 70, ax, 146)
	s.text(24+2*(w+22)+w/2, 62, 12, t.muted, "400", "middle", sans, "about what is open or decided now: often answered from the keyframe, no seek")
	s.text(480, 252, 13, t.fg, "600", "middle", sans, "The codec picks each hit's size to fit the budget, the way a video player picks a bitrate.")
	s.text(480, 274, 12, t.muted, "400", "middle", sans, fmt.Sprintf("Seek returns a median of %s tokens per question at 5 meetings and %s at %d (budget 1500).",
		comma(measured.seek[5]), comma(measured.seek[measured.largest]), measured.largest))
	s.write("fig5-seek")
}

func ms(v float64) string {
	if v < 10 {
		return fmt.Sprintf("%.1f ms", v)
	}
	return fmt.Sprintf("%.0f ms", v)
}

func comma(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
