// Obsidian / Markdown vault target. No remote API: it writes plain Markdown
// files that Obsidian (or any Markdown tool) can open. Format reference for
// properties, wikilinks and embeds: https://help.obsidian.md/properties,
// https://help.obsidian.md/links, https://help.obsidian.md/embeds.
//
// Layout under Options.Target["vault"] (required):
//
//	Meetings/<meeting id>.md     frontmatter + digest by kind + outline table + transcript embed
//	Transcripts/<meeting id>.md  copy of the compact transcript
//	People/<name>.md             open actions, decisions made, meetings attended
//	Topics/<topic>.md            where each outline topic was discussed
//	State.md                     the keyframe
//
// The output is deterministic. The ledger lists every file the export
// wrote; the export never writes or deletes a file it does not own, and a
// file the user edited after an export becomes the user's (left alone,
// reported as a conflict).
package export

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/doluz/meeting-codec/format"
)

type obsidianTarget struct{}

func (obsidianTarget) Name() string { return "obsidian" }

const obsidianFilePrefix = "file:"

func (t obsidianTarget) Export(ctx context.Context, in *Input, opt Options) (*Report, error) {
	if err := validateInput("obsidian", in); err != nil {
		return nil, err
	}
	vault := targetOpt(opt, "vault", "")
	if vault == "" {
		return nil, fmt.Errorf("export: obsidian: target vault (folder path) is required")
	}
	abs, err := filepath.Abs(vault)
	if err != nil {
		return nil, fmt.Errorf("export: obsidian: vault %q: %w", vault, err)
	}
	r, err := startRun("obsidian", in, opt, "vault="+abs)
	if err != nil {
		return nil, err
	}
	files := renderVault(in)
	rels := make([]string, 0, len(files))
	for rel := range files {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	wants := make([]want, len(rels))
	for i, rel := range rels {
		wants[i] = want{obsidianFilePrefix + rel, format.HashText(files[rel])}
	}
	steps, deletes, err := r.plan(wants, func(k string) bool { return strings.HasPrefix(k, obsidianFilePrefix) })
	if err != nil {
		return r.finish(err)
	}
	for _, s := range steps {
		if err := ctx.Err(); err != nil {
			return r.finish(err)
		}
		rel, w := rels[s.idx], wants[s.idx]
		path := filepath.Join(abs, filepath.FromSlash(rel))
		disk, err := os.ReadFile(path)
		exists := err == nil
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return r.finish(fmt.Errorf("export: obsidian: %w", err))
		}
		owned := s.action != ActionCreate
		switch {
		case !exists:
			if err := r.writeVaultFile(path, files[rel]); err != nil {
				return r.finish(err)
			}
			r.created(w.key, w.hash, rel)
		case format.HashText(string(disk)) == w.hash:
			// Already there, byte for byte: nothing to write.
			r.led.put(w.key, w.hash, rel)
			r.skipped(w.key, rel)
		case owned && format.HashText(string(disk)) == s.old.Hash:
			if err := r.writeVaultFile(path, files[rel]); err != nil {
				return r.finish(err)
			}
			r.updated(w.key, w.hash, rel)
		default:
			// Not written by the export, or edited since: the user's file.
			r.led.drop(w.key)
			r.record(w.key, ActionConflict, rel)
		}
	}
	for _, key := range deletes {
		old, _ := r.led.get(key)
		rel := strings.TrimPrefix(key, obsidianFilePrefix)
		local := filepath.FromSlash(rel)
		if !filepath.IsLocal(local) {
			r.led.drop(key) // never reach outside the vault
			continue
		}
		path := filepath.Join(abs, local)
		disk, err := os.ReadFile(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			r.deleted(key, rel)
		case err != nil:
			return r.finish(fmt.Errorf("export: obsidian: %w", err))
		case format.HashText(string(disk)) != old.Hash:
			r.led.drop(key)
			r.record(key, ActionConflict, rel)
		default:
			if !r.opt.DryRun {
				if err := os.Remove(path); err != nil {
					return r.finish(fmt.Errorf("export: obsidian: %w", err))
				}
			}
			r.deleted(key, rel)
		}
	}
	return r.finish(nil)
}

func (r *run) writeVaultFile(path, content string) error {
	if r.opt.DryRun {
		return nil
	}
	if err := writeFileAtomic(path, []byte(content)); err != nil {
		return fmt.Errorf("export: obsidian: %w", err)
	}
	return nil
}

// kindTitles names the digest sections in format.DeltaKinds order.
var kindTitles = map[string]string{
	format.KindAction:   "Actions",
	format.KindDone:     "Done",
	format.KindDrop:     "Dropped",
	format.KindDecision: "Decisions",
	format.KindReverse:  "Reversed",
	format.KindQuestion: "Questions",
	format.KindAnswer:   "Answers",
	format.KindNote:     "Notes",
}

type vaultPerson struct {
	name      string
	id        string
	meetings  []*Meeting
	open      []deltaItem
	decisions []deltaItem
}

type vaultTopic struct {
	title string
	rows  []topicRow
}

type topicRow struct {
	m *Meeting
	o format.OutlineRow
}

// renderVault returns every vault file (slash path -> content).
func renderVault(in *Input) map[string]string {
	ppl := newPeopleIndex(in)
	ms := orderedMeetings(in)
	deltas := deltaItems(ms)
	files := map[string]string{}

	people := map[string]*vaultPerson{} // by file name
	person := func(name string) *vaultPerson {
		if name == "" {
			return nil
		}
		f := fileName(name)
		p := people[f]
		if p == nil {
			p = &vaultPerson{name: name}
			people[f] = p
		}
		return p
	}
	for _, ps := range in.People {
		name := strings.TrimSpace(ps.Name)
		if name == "" {
			name = strings.TrimSpace(ps.ID)
		}
		if p := person(name); p != nil && p.id == "" {
			p.id = ps.ID
		}
	}
	for _, m := range ms {
		for _, n := range participantNames(m, ppl) {
			p := person(n)
			p.meetings = append(p.meetings, m)
		}
	}

	// Walk the digest in meeting order: actions open and close, decisions
	// stand until a reverse row with the same id.
	open := map[string]deltaItem{}
	var openOrder []string
	reversedBy := map[string]deltaItem{} // decision key -> reverse row
	standing := map[string]string{}      // decision id -> decision key
	byMeeting := map[*Meeting][]deltaItem{}
	for _, d := range deltas {
		byMeeting[d.Meeting] = append(byMeeting[d.Meeting], d)
		id := d.Row.ID
		if id == "" {
			id = d.Key
		}
		switch d.Row.Kind {
		case format.KindAction:
			if _, ok := open[id]; !ok {
				openOrder = append(openOrder, id)
			}
			open[id] = d
		case format.KindDone, format.KindDrop:
			delete(open, id)
		case format.KindDecision:
			standing[id] = d.Key
			if p := person(ppl.name(d.Row.Owner)); p != nil {
				p.decisions = append(p.decisions, d)
			}
		case format.KindReverse:
			if k, ok := standing[id]; ok {
				reversedBy[k] = d
				delete(standing, id)
			}
		}
	}
	seenOpen := map[string]bool{}
	for _, id := range openOrder {
		d, ok := open[id]
		if !ok || seenOpen[id] {
			continue
		}
		seenOpen[id] = true
		if p := person(ppl.name(d.Row.Owner)); p != nil {
			p.open = append(p.open, d)
		}
	}

	topics := map[string]*vaultTopic{}
	for _, m := range ms {
		for _, o := range m.Outline {
			t := strings.TrimSpace(o.Topic)
			if t == "" {
				continue
			}
			f := fileName(t)
			if topics[f] == nil {
				topics[f] = &vaultTopic{title: oneLine(t)}
			}
			topics[f].rows = append(topics[f].rows, topicRow{m, o})
		}
	}

	for _, m := range ms {
		files["Meetings/"+fileName(m.Meta.ID)+".md"] = renderMeeting(m, byMeeting[m], ppl)
		files["Transcripts/"+fileName(m.Meta.ID)+".md"] = renderTranscript(m)
	}
	for f, p := range people {
		files["People/"+f+".md"] = renderPerson(p, reversedBy)
	}
	for f, t := range topics {
		files["Topics/"+f+".md"] = renderTopic(t)
	}
	if strings.TrimSpace(in.Keyframe) != "" {
		var b strings.Builder
		b.WriteString("---\nsource: meeting-codec\n")
		fmt.Fprintf(&b, "hash: %s\n", yamlStr(format.HashText(in.Keyframe)))
		b.WriteString("---\n\n")
		b.WriteString(withNewline(in.Keyframe))
		files["State.md"] = b.String()
	}
	return files
}

func renderMeeting(m *Meeting, ds []deltaItem, ppl *peopleIndex) string {
	id := m.Meta.ID
	title := meetingTitle(m)
	var spans []string
	seen := map[string]bool{}
	addSpan := func(s string) {
		if s != "" && !seen[s] {
			seen[s] = true
			spans = append(spans, s)
		}
	}
	for _, d := range ds {
		addSpan(d.Span)
	}
	for _, o := range m.Outline {
		addSpan(o.Span.String())
	}
	var sources []string
	seenSrc := map[string]bool{}
	for _, s := range m.Meta.Sources {
		if s.Source != "" && !seenSrc[s.Source] {
			seenSrc[s.Source] = true
			sources = append(sources, s.Source)
		}
	}
	var people []string
	for _, n := range participantNames(m, ppl) {
		people = append(people, "[[People/"+fileName(n)+"]]")
	}

	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "title: %s\n", yamlStr(title))
	fmt.Fprintf(&b, "date: %s\n", yamlDate(m.Meta.Date))
	fmt.Fprintf(&b, "meeting: %s\n", yamlStr(id))
	fmt.Fprintf(&b, "rev: %d\n", m.Meta.Rev)
	yamlList(&b, "people", people)
	yamlList(&b, "sources", sources)
	yamlList(&b, "spans", spans)
	b.WriteString("source: meeting-codec\n")
	b.WriteString("---\n\n")

	fmt.Fprintf(&b, "# %s\n\n", oneLine(title))
	fmt.Fprintf(&b, "Date: %s · Rev: %d · Span: `%s` · Transcript: [[Transcripts/%s|transcript]]\n\n", m.Meta.Date, m.Meta.Rev, meetingSpan(m).String(), fileName(id))

	b.WriteString("## Digest\n\n")
	if len(ds) == 0 {
		b.WriteString("_None._\n\n")
	}
	groups := map[string][]deltaItem{}
	for _, d := range ds {
		groups[d.Row.Kind] = append(groups[d.Row.Kind], d)
	}
	kinds := append([]string(nil), format.DeltaKinds...)
	var extra []string
	for k := range groups {
		if _, ok := kindTitles[k]; !ok {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	for _, k := range append(kinds, extra...) {
		g := groups[k]
		if len(g) == 0 {
			continue
		}
		t := kindTitles[k]
		if t == "" {
			t = k
		}
		fmt.Fprintf(&b, "### %s\n\n", t)
		for _, d := range g {
			b.WriteString("- ")
			if d.Row.ID != "" {
				fmt.Fprintf(&b, "**%s** ", d.Row.ID)
			}
			b.WriteString(oneLine(d.Row.Text))
			if o := ppl.name(d.Row.Owner); o != "" {
				fmt.Fprintf(&b, " · owner %s", personLink(o, false))
			}
			if d.Row.Due != "" {
				fmt.Fprintf(&b, " · due %s", d.Row.Due)
			}
			b.WriteString(citeMD(d.Span, d.Hash))
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}

	b.WriteString("## Outline\n\n")
	if len(m.Outline) == 0 {
		b.WriteString("_None._\n\n")
	} else {
		names := speakerNames(m, ppl)
		b.WriteString("| Span | Topic | Speakers | Keywords | Hash |\n")
		b.WriteString("| --- | --- | --- | --- | --- |\n")
		for _, o := range m.Outline {
			var who []string
			for _, s := range o.Speakers {
				if n := names[s]; n != "" {
					who = append(who, personLink(n, true))
				} else {
					who = append(who, cell(s))
				}
			}
			topic := cell(o.Topic)
			if t := strings.TrimSpace(o.Topic); t != "" {
				topic = wikiLink("Topics", fileName(t), oneLine(t), true)
			}
			fmt.Fprintf(&b, "| `%s` | %s | %s | %s | `%s` |\n", o.Span.String(), topic, strings.Join(who, ", "), cell(strings.Join(o.Keywords, ", ")), outlineHash(o))
		}
		b.WriteString("\n")
	}

	b.WriteString("## Transcript\n\n")
	fmt.Fprintf(&b, "![[Transcripts/%s]]\n", fileName(id))
	return b.String()
}

func renderTranscript(m *Meeting) string {
	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "meeting: %s\n", yamlStr("[[Meetings/"+fileName(m.Meta.ID)+"]]"))
	fmt.Fprintf(&b, "title: %s\n", yamlStr(meetingTitle(m)))
	fmt.Fprintf(&b, "date: %s\n", yamlDate(m.Meta.Date))
	fmt.Fprintf(&b, "rev: %d\n", m.Meta.Rev)
	fmt.Fprintf(&b, "span: %s\n", yamlStr(meetingSpan(m).String()))
	fmt.Fprintf(&b, "hash: %s\n", yamlStr(format.HashText(m.Transcript)))
	b.WriteString("source: meeting-codec\n")
	b.WriteString("---\n\n")
	b.WriteString(withNewline(m.Transcript))
	return b.String()
}

func renderPerson(p *vaultPerson, reversedBy map[string]deltaItem) string {
	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "name: %s\n", yamlStr(p.name))
	if p.id != "" {
		fmt.Fprintf(&b, "id: %s\n", yamlStr(p.id))
	}
	b.WriteString("source: meeting-codec\n")
	b.WriteString("---\n\n")
	fmt.Fprintf(&b, "# %s\n\n", oneLine(p.name))

	b.WriteString("## Open actions\n\n")
	if len(p.open) == 0 {
		b.WriteString("_None._\n")
	}
	for _, d := range p.open {
		b.WriteString("- ")
		if d.Row.ID != "" {
			fmt.Fprintf(&b, "**%s** ", d.Row.ID)
		}
		b.WriteString(oneLine(d.Row.Text))
		if d.Row.Due != "" {
			fmt.Fprintf(&b, " · due %s", d.Row.Due)
		}
		fmt.Fprintf(&b, " · %s%s\n", meetingLink(d.Meeting), citeMD(d.Span, d.Hash))
	}
	b.WriteString("\n## Decisions\n\n")
	if len(p.decisions) == 0 {
		b.WriteString("_None._\n")
	}
	for _, d := range p.decisions {
		b.WriteString("- ")
		if d.Row.ID != "" {
			fmt.Fprintf(&b, "**%s** ", d.Row.ID)
		}
		fmt.Fprintf(&b, "%s · %s%s", oneLine(d.Row.Text), meetingLink(d.Meeting), citeMD(d.Span, d.Hash))
		if rv, ok := reversedBy[d.Key]; ok {
			fmt.Fprintf(&b, " · reversed in %s%s", meetingLink(rv.Meeting), citeMD(rv.Span, rv.Hash))
		}
		b.WriteString("\n")
	}
	b.WriteString("\n## Meetings\n\n")
	if len(p.meetings) == 0 {
		b.WriteString("_None._\n")
	}
	for _, m := range p.meetings {
		fmt.Fprintf(&b, "- %s\n", meetingLink(m))
	}
	return b.String()
}

func renderTopic(t *vaultTopic) string {
	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "topic: %s\n", yamlStr(t.title))
	b.WriteString("source: meeting-codec\n")
	b.WriteString("---\n\n")
	fmt.Fprintf(&b, "# %s\n\n", t.title)
	for _, r := range t.rows {
		fmt.Fprintf(&b, "- %s%s", meetingLink(r.m), citeMD(r.o.Span.String(), outlineHash(r.o)))
		if len(r.o.Keywords) > 0 {
			fmt.Fprintf(&b, " · keywords: %s", strings.Join(r.o.Keywords, ", "))
		}
		b.WriteString("\n")
	}
	return b.String()
}

func meetingTitle(m *Meeting) string {
	if t := strings.TrimSpace(m.Meta.Title); t != "" {
		return t
	}
	return m.Meta.ID
}

// meetingLink is [[Meetings/<id>|<title> (<date>)]].
func meetingLink(m *Meeting) string {
	display := oneLine(meetingTitle(m))
	if m.Meta.Date != "" {
		display += " (" + m.Meta.Date + ")"
	}
	return wikiLink("Meetings", fileName(m.Meta.ID), display, false)
}

func personLink(name string, inTable bool) string {
	return wikiLink("People", fileName(name), name, inTable)
}

// wikiLink renders [[folder/file|display]] (or [[folder/file]] without a
// display text); inside a table the alias bar is escaped.
func wikiLink(folder, file, display string, inTable bool) string {
	display = strings.NewReplacer("[", "(", "]", ")", "|", "/").Replace(oneLine(display))
	if display == "" {
		return "[[" + folder + "/" + file + "]]"
	}
	bar := "|"
	if inTable {
		bar = `\|`
	}
	return "[[" + folder + "/" + file + bar + display + "]]"
}

// citeMD renders " · `span` · `hash`".
func citeMD(span, hash string) string {
	s := ""
	if span != "" {
		s += " · `" + span + "`"
	}
	if hash != "" {
		s += " · `" + hash + "`"
	}
	return s
}

// cell makes text safe for one Markdown table cell.
func cell(s string) string { return strings.ReplaceAll(oneLine(s), "|", `\|`) }

// fileName makes a name safe as a file name and as a wikilink target.
func fileName(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		switch {
		case r < 0x20 || r == 0x7f:
			b.WriteByte(' ')
		case strings.ContainsRune(`/\:*?"<>|#^[]`, r):
			b.WriteByte('-')
		default:
			b.WriteRune(r)
		}
	}
	out := strings.Trim(strings.Join(strings.Fields(b.String()), " "), ". ")
	out = strings.TrimRight(cutBytes(out, 120), ". ")
	if out == "" {
		return "untitled"
	}
	return out
}

// yamlStr quotes a YAML scalar. Go-quoted strings are valid YAML
// double-quoted scalars.
func yamlStr(s string) string { return strconv.Quote(s) }

var dateRE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// yamlDate leaves an ISO date bare (Obsidian reads it as a date) and quotes
// anything else.
func yamlDate(s string) string {
	if dateRE.MatchString(s) {
		return s
	}
	return yamlStr(s)
}

func yamlList(b *strings.Builder, key string, vals []string) {
	if len(vals) == 0 {
		fmt.Fprintf(b, "%s: []\n", key)
		return
	}
	fmt.Fprintf(b, "%s:\n", key)
	for _, v := range vals {
		fmt.Fprintf(b, "  - %s\n", yamlStr(v))
	}
}

func withNewline(s string) string {
	if s == "" || strings.HasSuffix(s, "\n") {
		return s
	}
	return s + "\n"
}
