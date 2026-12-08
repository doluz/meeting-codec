//go:build ignore

// brand writes the README hero banner and the "works with" strip as SVG,
// one light and one dark file each.
//
//	go run ./docs/images/brand.go
//
// The strip lists sources and readers by name. Vendor logos go in only for
// shipped connectors, from each vendor's own press kit and under its brand
// rules; put them in docs/images/logos/<slug>.svg and they are used instead
// of the name.
package main

import (
	"fmt"
	"html"
	"os"
	"path/filepath"
	"strings"
)

type theme struct {
	name                                   string
	bg, panel, fg, muted, line, accent, on string
}

var themes = []theme{
	{name: "light", bg: "#ffffff", panel: "#f6f8fa", fg: "#1f2328", muted: "#59636e", line: "#d1d9e0", accent: "#0969da", on: "#ffffff"},
	{name: "dark", bg: "#0d1117", panel: "#151b23", fg: "#e6edf3", muted: "#9198a1", line: "#3d444d", accent: "#4493f8", on: "#0d1117"},
}

const sans = `-apple-system, BlinkMacSystemFont, 'Segoe UI', Helvetica, Arial, sans-serif`
const mono = `ui-monospace, SFMono-Regular, Menlo, Consolas, monospace`

type item struct{ slug, name, note string }

var sources = []item{
	{"meetstream", "MeetStream", "live"},
	{"fireflies", "Fireflies", "API"},
	{"fathom", "Fathom", "API"},
	{"readai", "Read AI", "API"},
	{"granola", "Granola", "API"},
	{"otter", "Otter", "export"},
	{"platforms", "Zoom · Meet · Teams", "transcripts"},
	{"files", ".vtt .srt .txt .json", "any file"},
}

var readers = []item{
	{"claude-code", "Claude Code", "skill + plugin"},
	{"codex", "Codex", "skill"},
	{"gemini-cli", "Gemini CLI", "skill"},
	{"cursor", "Cursor", "skill"},
	{"copilot-cli", "GitHub Copilot CLI", "skill"},
	{"mcp", "Any MCP client", "mcodec serve"},
	{"memory", "Memory tools", "Mem0 · Zep · Letta · Cognee"},
	{"obsidian", "Obsidian", "export"},
}

func main() {
	root, err := os.Getwd()
	must(err)
	for _, t := range themes {
		write(root, "hero-"+t.name+".svg", hero(t))
		write(root, "works-with-"+t.name+".svg", worksWith(root, t))
	}
}

func write(root, name, s string) {
	p := filepath.Join(root, "docs/images", name)
	must(os.WriteFile(p, []byte(s), 0o644))
	fmt.Println("wrote", p)
}

func hero(t theme) string {
	const w, h = 880, 230
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 0 %d %d" role="img" aria-label="Meeting Codec: your meetings as a memory any agent can read. A folder you own, any source in, any agent out, every fact cites the words.">`, w, h, w, h)
	fmt.Fprintf(&b, `<rect x="0.5" y="0.5" width="%d" height="%d" rx="14" fill="%s" stroke="%s"/>`, w-1, h-1, t.panel, t.line)
	// A small mark: a transcript (lines) turning into a keyframe (block).
	x0, y0 := 44, 52
	for i, lw := range []int{56, 44, 62, 38, 50} {
		fmt.Fprintf(&b, `<rect x="%d" y="%d" width="%d" height="6" rx="3" fill="%s"/>`, x0, y0+i*14, lw, t.muted)
	}
	fmt.Fprintf(&b, `<path d="M%d %d h18" stroke="%s" stroke-width="2.5" stroke-linecap="round"/><path d="M%d %d l6 6 l-6 6" fill="none" stroke="%s" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round"/>`, x0+72, y0+31, t.accent, x0+86, y0+25, t.accent)
	fmt.Fprintf(&b, `<rect x="%d" y="%d" width="30" height="62" rx="5" fill="%s"/>`, x0+104, y0, t.accent)
	fmt.Fprintf(&b, `<text x="%d" y="%d" font-family="%s" font-size="15" font-weight="700" fill="%s">K</text>`, x0+114, y0+36, sans, t.on)

	fmt.Fprintf(&b, `<text x="200" y="78" font-family="%s" font-size="40" font-weight="700" fill="%s" letter-spacing="-0.5">Meeting Codec</text>`, sans, t.fg)
	fmt.Fprintf(&b, `<text x="200" y="112" font-family="%s" font-size="19" fill="%s">Your meetings, as a memory any agent can read.</text>`, sans, t.fg)
	fmt.Fprintf(&b, `<text x="200" y="138" font-family="%s" font-size="15" fill="%s">The memory grows with every call. The cost of a question doesn't.</text>`, sans, t.muted)

	chips := []string{"A folder you own", "Any source in, any agent out", "Every fact cites the words"}
	x := 200
	for _, c := range chips {
		cw := int(float64(len(c))*7.4) + 28
		fmt.Fprintf(&b, `<rect x="%d" y="160" width="%d" height="32" rx="16" fill="%s" stroke="%s"/>`, x, cw, t.bg, t.line)
		fmt.Fprintf(&b, `<circle cx="%d" cy="176" r="4" fill="%s"/>`, x+14, t.accent)
		fmt.Fprintf(&b, `<text x="%d" y="181" font-family="%s" font-size="13.5" fill="%s">%s</text>`, x+24, sans, t.fg, html.EscapeString(c))
		x += cw + 10
	}
	fmt.Fprintf(&b, `<text x="%d" y="%d" text-anchor="end" font-family="%s" font-size="12" fill="%s">open source · one Go binary · runs on your machine</text>`, w-24, h-16, mono, t.muted)
	b.WriteString("</svg>\n")
	return b.String()
}

func worksWith(root string, t theme) string {
	const w = 880
	const tileW, tileH, gap, cols = 211, 58, 12, 4
	rows := func(n int) int { return (n + cols - 1) / cols }
	h := 40 + rows(len(sources))*(tileH+gap) + 44 + rows(len(readers))*(tileH+gap) + 8
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 0 %d %d" role="img" aria-label="Works with. Meetings in: %s. Read by: %s.">`, w, h, w, h, html.EscapeString(names(sources)), html.EscapeString(names(readers)))
	y := 22
	section := func(title string, items []item) {
		fmt.Fprintf(&b, `<text x="0" y="%d" font-family="%s" font-size="12" font-weight="700" letter-spacing="1" fill="%s">%s</text>`, y, sans, t.muted, title)
		y += 14
		for i, it := range items {
			cx := (i % cols) * (tileW + gap)
			cy := y + (i/cols)*(tileH+gap)
			stroke := t.line
			if it.slug == "meetstream" {
				stroke = t.accent
			}
			fmt.Fprintf(&b, `<rect x="%d.5" y="%d.5" width="%d" height="%d" rx="10" fill="%s" stroke="%s"/>`, cx, cy, tileW-1, tileH-1, t.panel, stroke)
			if logo := readLogo(root, it.slug); logo != "" {
				fmt.Fprintf(&b, `<svg x="%d" y="%d" width="%d" height="26" viewBox="%s" preserveAspectRatio="xMidYMid meet">%s</svg>`, cx+16, cy+9, tileW-32, logoViewBox(logo), logoBody(logo))
			} else {
				fmt.Fprintf(&b, `<text x="%d" y="%d" text-anchor="middle" font-family="%s" font-size="15" font-weight="600" fill="%s">%s</text>`, cx+tileW/2, cy+27, sans, t.fg, html.EscapeString(it.name))
			}
			fmt.Fprintf(&b, `<text x="%d" y="%d" text-anchor="middle" font-family="%s" font-size="12" fill="%s">%s</text>`, cx+tileW/2, cy+46, sans, t.muted, html.EscapeString(it.note))
		}
		y += rows(len(items))*(tileH+gap) + 30
	}
	section("MEETINGS IN", sources)
	section("READ BY", readers)
	b.WriteString("</svg>\n")
	return b.String()
}

func names(items []item) string {
	var n []string
	for _, it := range items {
		n = append(n, it.name)
	}
	return strings.Join(n, ", ")
}

// readLogo returns docs/images/logos/<slug>.svg if it exists.
func readLogo(root, slug string) string {
	data, err := os.ReadFile(filepath.Join(root, "docs/images/logos", slug+".svg"))
	if err != nil {
		return ""
	}
	return string(data)
}

func logoViewBox(s string) string {
	if i := strings.Index(s, `viewBox="`); i >= 0 {
		rest := s[i+9:]
		return rest[:strings.Index(rest, `"`)]
	}
	return "0 0 24 24"
}

func logoBody(s string) string {
	start := strings.Index(s, ">")
	end := strings.LastIndex(s, "</svg>")
	if start < 0 || end < 0 {
		return ""
	}
	return s[start+1 : end]
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
