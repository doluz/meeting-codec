package codec

import (
	"strings"

	"github.com/doluz/meeting-codec/format"
	"github.com/doluz/meeting-codec/seek/index"
)

const (
	windowMS    = 60_000 // a seek window covers about a minute of talk
	windowWords = 150
)

// buildDocs turns a derived meeting into seek index documents: transcript
// windows, outline rows and delta items. Ref carries the span (and the delta
// id) so a hit resolves to a citation without reading the transcript.
func buildDocs(d *derived, people []format.Person) []index.Doc {
	m := &d.meta
	nameOf := map[string]string{}
	labelsOf := map[string][]string{}
	for _, p := range m.Participants {
		if p.Short == "" {
			continue
		}
		nameOf[p.Short] = p.Name
		ls := []string{p.Name}
		for _, l := range p.Labels {
			if _, label, ok := strings.Cut(l, ":"); ok && label != "?" {
				ls = append(ls, label)
			}
		}
		labelsOf[p.Short] = uniq(ls)
	}
	var docs []index.Doc
	var cur []line
	flush := func() {
		if len(cur) == 0 {
			return
		}
		var text []string
		var ppl []string
		start, end := cur[0].U.StartMS, cur[0].U.EndMS
		for _, l := range cur {
			text = append(text, l.Compact)
			ppl = append(ppl, labelsOf[l.Short]...)
			end = max(end, l.U.EndMS)
		}
		sp := format.Span{Meeting: m.ID, Rev: m.Rev, StartMS: start, EndMS: end}
		docs = append(docs, index.Doc{
			Meeting: m.ID, Date: m.Date, Kind: index.KindWindow, StartMS: start, EndMS: end,
			People: uniq(ppl), Text: strings.Join(text, " "), Ref: "|" + sp.String(),
		})
		cur = nil
	}
	words := 0
	for _, l := range d.lines {
		if l.Compact == "" {
			continue
		}
		if len(cur) > 0 && (l.U.StartMS-cur[0].U.StartMS >= windowMS || words >= windowWords) {
			flush()
			words = 0
		}
		cur = append(cur, l)
		words += len(strings.Fields(l.Compact))
	}
	flush()

	for _, o := range d.outline {
		var ppl []string
		for _, s := range o.Speakers {
			ppl = append(ppl, labelsOf[s]...)
		}
		docs = append(docs, index.Doc{
			Meeting: m.ID, Date: m.Date, Kind: index.KindOutline, StartMS: o.Span.StartMS, EndMS: o.Span.EndMS,
			People: uniq(ppl), Text: o.Topic + " " + strings.Join(o.Keywords, " "), Ref: "|" + o.Span.String(),
		})
	}
	for _, r := range d.deltas {
		ppl := []string{}
		if r.Owner != "" {
			ppl = append(ppl, r.Owner)
			if p := resolveOwner(r.Owner, m, people); p != nil {
				ppl = append(ppl, Labels(*p)...)
			}
		}
		docs = append(docs, index.Doc{
			Meeting: m.ID, Date: m.Date, Kind: index.KindDelta, StartMS: r.Span.StartMS, EndMS: r.Span.EndMS,
			People: uniq(ppl), Text: r.Kind + " " + r.Text + " " + r.Owner, Ref: r.ID + "|" + r.Span.String(),
		})
	}
	return docs
}

// resolveOwner maps an owner as written ("Ben") to a person, preferring
// people who attended the meeting when a first name is ambiguous.
func resolveOwner(owner string, m *format.Meta, people []format.Person) *format.Person {
	cands := FindPeople(people, owner)
	if len(cands) == 1 {
		return &cands[0]
	}
	if len(cands) == 0 || m == nil {
		return nil
	}
	var in []format.Person
	for _, c := range cands {
		for _, p := range m.Participants {
			if p.Person == c.ID {
				in = append(in, c)
				break
			}
		}
	}
	if len(in) == 1 {
		return &in[0]
	}
	return nil
}
