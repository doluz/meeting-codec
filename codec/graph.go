package codec

import (
	"github.com/doluz/meeting-codec/format"
)

// deltaRel names the edge from a delta item to the meeting that changed it.
var deltaRel = map[string]string{
	format.KindAction:   "opened_in",
	format.KindDone:     "done_in",
	format.KindDrop:     "dropped_in",
	format.KindDecision: "decided_in",
	format.KindReverse:  "reversed_in",
	format.KindQuestion: "asked_in",
	format.KindAnswer:   "answered_in",
	format.KindNote:     "noted_in",
}

// buildEdges derives graph/edges.tsv: who attended what, which topics each
// meeting and person discussed, and who owns which item. Every edge carries a span.
func buildEdges(ordered []string, metas map[string]*format.Meta, outlines map[string][]format.OutlineRow, deltas map[string][]format.DeltaRow, people []format.Person) []format.Edge {
	var out []format.Edge
	for _, id := range ordered {
		m := metas[id]
		whole := format.Span{Meeting: id, Rev: m.Rev, StartMS: 0, EndMS: m.DurationMS}
		personOf := map[string]string{}
		for _, p := range m.Participants {
			if p.Person == "" {
				continue
			}
			personOf[p.Short] = p.Person
			out = append(out, format.Edge{Src: p.Person, Rel: "attended", Dst: id, Meeting: id, Span: whole})
		}
		for _, o := range outlines[id] {
			topic := "topic:" + Slug(o.Topic)
			if topic == "topic:" {
				continue
			}
			out = append(out, format.Edge{Src: id, Rel: "discussed", Dst: topic, Meeting: id, Span: o.Span})
			for _, s := range o.Speakers {
				if p := personOf[s]; p != "" {
					out = append(out, format.Edge{Src: p, Rel: "talked_about", Dst: topic, Meeting: id, Span: o.Span})
				}
			}
		}
		for _, r := range deltas[id] {
			if r.ID == "" {
				continue
			}
			out = append(out, format.Edge{Src: r.ID, Rel: deltaRel[r.Kind], Dst: id, Meeting: id, Span: r.Span})
			if r.Owner == "" {
				continue
			}
			p := resolveOwner(r.Owner, m, people)
			if p == nil {
				continue
			}
			rel := "owns"
			switch r.Kind {
			case format.KindDecision, format.KindReverse:
				rel = "decided"
			case format.KindQuestion:
				rel = "asked"
			case format.KindAnswer:
				rel = "answered"
			case format.KindNote:
				rel = "noted"
			}
			out = append(out, format.Edge{Src: p.ID, Rel: rel, Dst: r.ID, Meeting: id, Span: r.Span})
		}
	}
	return out
}
