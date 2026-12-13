package codec

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/doluz/meeting-codec/compact"
	"github.com/doluz/meeting-codec/format"
	"github.com/doluz/meeting-codec/store"
	"github.com/doluz/meeting-codec/tokens"
)

// ShowOptions selects what to show.
type ShowOptions struct {
	Target   string // a span (meeting@rev:start-end) or a meeting id
	Verbatim bool   // the exact words from the archive instead of the compact text
	Context  int64  // ms of talk to add before and after the span
	Verify   string // a hash to check the span against
	Budget   int    // 0 = no limit
	JSON     bool
}

// ShowResult is a resolved span with its recomputed hash.
type ShowResult struct {
	Span     string   `json:"span,omitempty"`
	Meeting  string   `json:"meeting"`
	Title    string   `json:"title"`
	Date     string   `json:"date"`
	Hash     string   `json:"hash,omitempty"`
	Cited    []string `json:"cited,omitempty"` // rows that cite this span: "delta D3 #hash ok"
	Verified *bool    `json:"verified,omitempty"`
	Lines    []string `json:"lines"`
	Note     string   `json:"note"`
}

// Show resolves a span to its words, recomputes its hash from the verbatim
// archive and checks it against any hash given or recorded (T4).
func (c *Codec) Show(opt ShowOptions) (*ShowResult, string, error) {
	t := strings.TrimSpace(opt.Target)
	if !strings.Contains(t, "@") {
		return c.showMeeting(t, opt)
	}
	sp, err := format.ParseSpan(t)
	if err != nil {
		return nil, "", err
	}
	a, err := c.Store.ReadArchive(sp.Meeting)
	if err != nil {
		return nil, "", fmt.Errorf("meeting %s not found", sp.Meeting)
	}
	cp, err := store.CopyFor(a, sp.Rev)
	if err != nil {
		return nil, "", fmt.Errorf("%v (deleted at the source, or a wrong revision)", err)
	}
	us := cp.Transcript.Utterances
	sel := SelectSpan(us, sp.StartMS, sp.EndMS)
	res := &ShowResult{Span: sp.String(), Meeting: sp.Meeting, Title: cp.Transcript.Title, Date: sp.Meeting[:min(10, len(sp.Meeting))], Hash: SpanHash(sel), Note: DataNote}
	meta, _ := c.metaOf(sp.Meeting)
	names := map[string]string{}
	if meta != nil {
		res.Title = meta.Title
		for _, p := range meta.Participants {
			for _, l := range p.Labels {
				if _, label, ok := strings.Cut(l, ":"); ok {
					names[label] = p.Name
				}
			}
		}
	}
	if opt.Verify != "" {
		ok := strings.TrimPrefix(opt.Verify, "#") == res.Hash
		res.Verified = &ok
	}
	// Rows in this meeting that cite exactly this span.
	if data, err := c.Store.ReadFile(sp.Meeting + "/" + store.DeltaFile); err == nil {
		rows, _ := format.DecodeDelta(data)
		for _, r := range rows {
			if r.Span == sp {
				res.Cited = append(res.Cited, fmt.Sprintf("delta %s %s #%s %s", r.Kind, r.ID, r.Hash, okWord(r.Hash == res.Hash)))
			}
		}
	}
	if data, err := c.Store.ReadFile(sp.Meeting + "/" + store.OutlineFile); err == nil {
		rows, _ := format.DecodeOutline(data)
		for _, r := range rows {
			if r.Span == sp {
				res.Cited = append(res.Cited, fmt.Sprintf("outline %q #%s %s", r.Topic, r.Hash, okWord(r.Hash == res.Hash)))
			}
		}
	}
	for _, u := range us {
		in := u.StartMS >= sp.StartMS && u.StartMS <= sp.EndMS
		if !in && (u.StartMS < sp.StartMS-opt.Context || u.StartMS > sp.EndMS+opt.Context) {
			continue
		}
		text := u.Text
		if !opt.Verbatim {
			text = compact.Text(text)
			if text == "" {
				continue
			}
		}
		mark := " "
		if in {
			mark = "▸"
		}
		who := firstNonEmpty(names[u.Speaker], u.Speaker, "?")
		res.Lines = append(res.Lines, fmt.Sprintf("%s %s %s: %s", mark, format.FormatClock(u.StartMS), who, oneLine(text)))
	}
	return res, c.renderShow(res, opt), nil
}

func okWord(ok bool) string {
	if ok {
		return "matches"
	}
	return "DOES NOT MATCH"
}

func (c *Codec) renderShow(res *ShowResult, opt ShowOptions) string {
	if opt.JSON {
		b, _ := json.Marshal(res)
		return string(b)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s · %s %s\n", res.Span, res.Date, fence(res.Title))
	fmt.Fprintf(&b, "hash #%s (recomputed from the verbatim archive)", res.Hash)
	if res.Verified != nil {
		fmt.Fprintf(&b, " · given hash %s", okWord(*res.Verified))
	}
	b.WriteString("\n")
	for _, c := range res.Cited {
		fmt.Fprintf(&b, "cited by %s\n", c)
	}
	fmt.Fprintf(&b, "%s; ▸ marks the span\n", res.Note)
	out := b.String()
	for _, l := range res.Lines {
		next := "│" + l + "\n"
		if opt.Budget > 0 && tokens.Estimate(out+next) > opt.Budget {
			out += "│ … (cut to the budget)\n"
			break
		}
		out += next
	}
	return out
}

// showMeeting prints one meeting's header, outline and digest.
func (c *Codec) showMeeting(id string, opt ShowOptions) (*ShowResult, string, error) {
	m, err := c.metaOf(id)
	if err != nil {
		return nil, "", fmt.Errorf("meeting %q not found (see INDEX.tsv)", id)
	}
	res := &ShowResult{Meeting: id, Title: m.Title, Date: m.Date, Note: DataNote}
	var b strings.Builder
	fmt.Fprintf(&b, "# Meeting %s · %s\n%s\n%s · rev %d · %s · ", id, DataNote, fence(m.Title), m.Date, m.Rev, format.FormatClock(m.DurationMS/1000*1000))
	var who []string
	for _, p := range m.Participants {
		if p.Short != "" {
			who = append(who, p.Short+"="+p.Name)
		}
	}
	b.WriteString(strings.Join(who, " · ") + "\n")
	if m.Digest == nil {
		b.WriteString("digest: none yet (see `mcodec encode --pending`)\n")
	} else if m.Digest.Stale {
		fmt.Fprintf(&b, "digest: from rev %d (stale: the transcript was revised)\n", m.Digest.Rev)
	}
	if data, err := c.Store.ReadFile(id + "/" + store.DeltaFile); err == nil {
		rows, _ := format.DecodeDelta(data)
		if len(rows) > 0 {
			b.WriteString("\n## Delta\n")
		}
		for _, r := range rows {
			extra := ""
			if r.Owner != "" {
				extra += " · " + r.Owner
			}
			if r.Due != "" {
				extra += " · due " + r.Due
			}
			fmt.Fprintf(&b, "- %s %s%s · %s %s\n", r.Kind, r.ID, extra, r.Span.Range(), fence(r.Text))
			res.Lines = append(res.Lines, fmt.Sprintf("%s %s: %s", r.Kind, r.ID, r.Text))
		}
	}
	if data, err := c.Store.ReadFile(id + "/" + store.OutlineFile); err == nil {
		rows, _ := format.DecodeOutline(data)
		if len(rows) > 0 {
			b.WriteString("\n## Outline\n")
		}
		for _, r := range rows {
			fmt.Fprintf(&b, "- %s · %s %s\n", r.Span.Range(), strings.Join(r.Speakers, ","), fence(r.Topic))
		}
	}
	fmt.Fprintf(&b, "\ntranscript: %s\n", c.Store.MeetingPath(id, store.TranscriptFile))
	if opt.JSON {
		data, _ := json.Marshal(res)
		return res, string(data), nil
	}
	return res, b.String(), nil
}
