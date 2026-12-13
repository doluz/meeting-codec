//go:build ignore

// term renders the README's terminal pictures from real runs: it encodes the
// example meetings into a temporary memory, runs each command with the
// mcodec built from this checkout, and draws the output as an SVG terminal
// window, one light and one dark file each. Nothing is typed by hand, so the
// pictures change only when the output does.
//
//	go run ./docs/images/term.go
package main

import (
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

type theme struct {
	name                                       string
	bg, bar, fg, muted, line, accent, ok, data string
}

var themes = []theme{
	{name: "light", bg: "#ffffff", bar: "#f6f8fa", fg: "#1f2328", muted: "#59636e", line: "#d1d9e0", accent: "#0969da", ok: "#1a7f37", data: "#953800"},
	{name: "dark", bg: "#0d1117", bar: "#151b23", fg: "#e6edf3", muted: "#9198a1", line: "#3d444d", accent: "#4493f8", ok: "#3fb950", data: "#f0883e"},
}

type card struct {
	file, title string
	args        []string
}

// The commands shown. Dates are pinned with --at so the pictures do not
// change with the calendar.
var cards = []card{
	{"term-seek", "Ask a question within a token budget", []string{"seek", "what is the annual discount now", "--budget", "600"}},
	{"term-state", "What's true now: the keyframe your agent loads", []string{"state", "--at", "2026-11-20"}},
	{"term-verify", "Check any quote against the words that were said", []string{"show", "2026-11-18-pricing-follow-up@1:0:19-0:27", "--verify", "cb10cd199977923c"}},
}

const (
	cols     = 100 // wrap width, like a terminal of that size
	charW    = 7.8 // px per character at 13px monospace
	lineH    = 19
	padX     = 18
	barH     = 34
	fontSize = 13
	mono     = `ui-monospace, SFMono-Regular, Menlo, Consolas, monospace`
	sans     = `-apple-system, BlinkMacSystemFont, 'Segoe UI', Helvetica, Arial, sans-serif`
)

func main() {
	root, err := os.Getwd()
	must(err)
	tmp, err := os.MkdirTemp("", "mcodec-term-")
	must(err)
	defer os.RemoveAll(tmp)
	bin := filepath.Join(tmp, "mcodec")
	run(root, "", "go", "build", "-o", bin, "./cmd/mcodec")
	home := filepath.Join(tmp, "mem")
	run(root, home, bin, "encode", "--quiet", "--from", "file", "examples/meetings")
	digests, _ := filepath.Glob(filepath.Join(root, "examples/digests/*.json"))
	for _, d := range digests {
		id := strings.TrimSuffix(filepath.Base(d), ".json")
		run(root, home, bin, "encode", "--quiet", "--apply", id, "--digest", d)
	}
	for _, c := range cards {
		out := run(root, home, bin, c.args...)
		lines := wrap(strings.Split(strings.TrimRight(out, "\n"), "\n"))
		prompt := "$ mcodec " + shellJoin(c.args)
		for _, t := range themes {
			p := filepath.Join(root, "docs/images", fmt.Sprintf("%s-%s.svg", c.file, t.name))
			must(os.WriteFile(p, []byte(render(t, c.title, prompt, lines)), 0o644))
			fmt.Println("wrote", p)
		}
	}
}

func run(dir, home, name string, args ...string) string {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "NO_COLOR=1")
	if home != "" {
		cmd.Env = append(cmd.Env, "MEETING_CODEC_HOME="+home)
	}
	out, err := cmd.Output()
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %s: %v\n", name, strings.Join(args, " "), err)
		os.Exit(1)
	}
	return string(out)
}

func shellJoin(args []string) string {
	var out []string
	for _, a := range args {
		if strings.ContainsAny(a, " '\"") {
			a = `"` + a + `"`
		}
		out = append(out, a)
	}
	return strings.Join(out, " ")
}

// wrap breaks long lines at a space before cols, keeping the indent and the
// │ fence on continuation lines.
func wrap(in []string) []string {
	var out []string
	for _, l := range in {
		lead := ""
		if m := regexp.MustCompile(`^(\s*(│▸?\s?|- |\d+\. )?)`).FindString(l); m != "" {
			lead = strings.Repeat(" ", utf8.RuneCountInString(m))
			if strings.Contains(m, "│") {
				lead = strings.Replace(m, "▸", " ", 1)
			}
		}
		for utf8.RuneCountInString(l) > cols {
			r := []rune(l)
			cut := cols
			for cut > cols/2 && r[cut] != ' ' {
				cut--
			}
			if cut <= cols/2 {
				cut = cols
			}
			out = append(out, strings.TrimRight(string(r[:cut]), " "))
			l = lead + strings.TrimLeft(string(r[cut:]), " ")
		}
		out = append(out, l)
	}
	return out
}

var (
	reSpan = regexp.MustCompile(`[0-9]{4}-[0-9]{2}-[0-9]{2}-[a-z0-9-]+@\d+:[0-9:.]+-[0-9:.]+`)
	reHash = regexp.MustCompile(`#[0-9a-f]{16}`)
	reOK   = regexp.MustCompile(`matches`)
)

// colorLine returns the line as SVG tspans: headings bold, spans in the
// accent colour, hashes muted, "matches" green, and the │ fence in the data
// colour so readers see where meeting text starts.
func colorLine(t theme, l string) string {
	type mark struct {
		start, end int
		attr       string
	}
	var marks []mark
	add := func(re *regexp.Regexp, attr string) {
		for _, m := range re.FindAllStringIndex(l, -1) {
			marks = append(marks, mark{m[0], m[1], attr})
		}
	}
	add(reSpan, `fill="`+t.accent+`"`)
	add(reHash, `fill="`+t.muted+`"`)
	add(reOK, `fill="`+t.ok+`" font-weight="600"`)
	add(regexp.MustCompile(`│▸?`), `fill="`+t.data+`" font-weight="600"`)
	base := `fill="` + t.fg + `"`
	if strings.HasPrefix(l, "#") || strings.HasPrefix(l, "**") {
		base += ` font-weight="600"`
	}
	var b strings.Builder
	pos := 0
	for pos < len(l) {
		next, idx := len(l), -1
		for i, m := range marks {
			if m.start >= pos && m.start < next {
				next, idx = m.start, i
			}
		}
		if next > pos {
			fmt.Fprintf(&b, `<tspan %s>%s</tspan>`, base, html.EscapeString(l[pos:next]))
		}
		if idx < 0 {
			break
		}
		m := marks[idx]
		fmt.Fprintf(&b, `<tspan %s>%s</tspan>`, m.attr, html.EscapeString(l[m.start:m.end]))
		pos = m.end
	}
	return b.String()
}

func render(t theme, title, prompt string, lines []string) string {
	cw := float64(charW)
	w := int(float64(cols)*cw) + 2*padX
	h := barH + 16 + lineH*(len(lines)+2) + 12
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 0 %d %d" role="img" aria-label="%s">`, w, h, w, h, html.EscapeString(title+": "+prompt))
	fmt.Fprintf(&b, `<rect x="0.5" y="0.5" width="%d" height="%d" rx="10" fill="%s" stroke="%s"/>`, w-1, h-1, t.bg, t.line)
	fmt.Fprintf(&b, `<path d="M0.5 %d V10.5 A10 10 0 0 1 10.5 0.5 H%d A10 10 0 0 1 %d 10.5 V%d Z" fill="%s" stroke="%s"/>`, barH, w-11, w-1, barH, t.bar, t.line)
	for i, c := range []string{"#ff5f57", "#febc2e", "#28c840"} {
		fmt.Fprintf(&b, `<circle cx="%d" cy="%d" r="6" fill="%s"/>`, 20+i*20, barH/2, c)
	}
	fmt.Fprintf(&b, `<text x="%d" y="%d" text-anchor="middle" font-family="%s" font-size="13" fill="%s">%s</text>`, w/2, barH/2+5, sans, t.muted, html.EscapeString(title))
	y := barH + 16 + lineH - 4
	// textLength pins each line to the column grid, so the picture looks the
	// same whatever monospace font the viewer's browser picks.
	tl := func(l string) string {
		return fmt.Sprintf(` textLength="%.1f" lengthAdjust="spacingAndGlyphs"`, float64(utf8.RuneCountInString(l))*cw)
	}
	fmt.Fprintf(&b, `<text x="%d" y="%d" font-family="%s" font-size="%d" xml:space="preserve"%s><tspan fill="%s">%s</tspan></text>`, padX, y, mono, fontSize, tl(prompt), t.muted, html.EscapeString(prompt))
	y += lineH
	for _, l := range lines {
		y += lineH
		if strings.TrimSpace(l) == "" {
			continue
		}
		fmt.Fprintf(&b, `<text x="%d" y="%d" font-family="%s" font-size="%d" xml:space="preserve"%s>%s</text>`, padX, y, mono, fontSize, tl(l), colorLine(t, l))
	}
	b.WriteString(`</svg>` + "\n")
	return b.String()
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
