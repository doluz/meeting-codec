// Zep Cloud graph target (Zep API v4).
//
// Docs (checked 2026-12-07):
//   - Adding fact triplets: https://help.getzep.com/v4/adding-fact-triplets.md
//   - Add edges:    https://help.getzep.com/v4/sdk-reference/graph/edge/add.md
//     POST /api/v4/graphs/{graph_uuid}/edges {edges: [{fact, fact_name,
//     source_node, target_node, valid_at, invalid_at, metadata}], deduplicate}
//     -> 202 {edges: [{uuid, source_node_uuid, target_node_uuid}] in request
//     order, task}. 1 to 100 edges per call; fact <= 250 chars, fact_name
//     <= 50 chars SCREAMING_SNAKE_CASE; metadata <= 10 scalar keys.
//   - Update edge:  https://help.getzep.com/v4/sdk-reference/graph/edge/update.md
//     PATCH /api/v4/graphs/{graph_uuid}/edges/{edge_uuid} {fact} (only fact
//     and attributes can change, so a change of valid_at/invalid_at, nodes or
//     metadata is a delete + create).
//   - Delete edge:  https://help.getzep.com/v4/sdk-reference/graph/edge/delete.md
//     DELETE /api/v4/graphs/{graph_uuid}/edges/{edge_uuid} -> 202 {task}
//   - Auth: Authorization: Api-Key <ZEP_API_KEY>
//   - The v2 path POST /api/v2/graph/add-fact-triple (v3 SDK) stops working
//     on 2027-04-13 (https://help.getzep.com/v4/migrating-from-v3.md), so this
//     target uses the v4 edge API, which is its documented replacement.
//
// Scope: Options.Target["graph_id"] (a shared graph's UUID) or
// Options.Target["user_id"] (for a user graph, the user's v4 UUID). v4
// addresses graphs by UUID only; v3 user/graph ids are refused by Zep.
//
// Nodes: with deduplicate off (Zep's default) every node named in a request
// is a new node, except that one request shares a node between equal names.
// The export learns node UUIDs from the add answers, keeps them in the
// ledger as node:<name>, and refers to known nodes by UUID afterwards, so
// re-exports do not fork people into duplicate nodes.
// Options.Target["deduplicate"]="true" asks Zep to merge by name instead
// (an extra LLM call per edge on Zep's side).
package export

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/doluz/meeting-codec/format"
)

const (
	zepDefaultBase = "https://api.getzep.com"
	zepMaxFact     = 250
	zepMaxFactName = 50
	zepBatch       = 100
	zepNodePrefix  = "node:"
)

type zepTarget struct{}

func (zepTarget) Name() string { return "zep" }

type zepNodeRef struct {
	UUID    string `json:"uuid,omitempty"`
	Name    string `json:"name,omitempty"`
	Summary string `json:"summary,omitempty"`
}

type zepEdgeInput struct {
	Fact       string            `json:"fact"`
	FactName   string            `json:"fact_name"`
	SourceNode zepNodeRef        `json:"source_node"`
	TargetNode zepNodeRef        `json:"target_node"`
	ValidAt    string            `json:"valid_at,omitempty"`
	InvalidAt  string            `json:"invalid_at,omitempty"`
	Metadata   map[string]string `json:"metadata,omitempty"`
}

type zepFact struct {
	key   string
	input zepEdgeInput // nodes referenced by name
}

// hash is "<fact hash>.<structure hash>": a change in the fact text alone
// can be patched in place; any other change replaces the edge.
func (f zepFact) hash() string {
	return format.HashText(f.input.Fact) + "." + f.structHash()
}

func (f zepFact) structHash() string {
	s := f.input
	s.Fact = ""
	b, _ := json.Marshal(s)
	return format.HashText(string(b))
}

// zepFacts makes one fact per graph edge and per decision. A reverse row
// closes the latest standing decision with the same id: its fact gets
// invalid_at = the reversing meeting's date.
func zepFacts(in *Input) []zepFact {
	ppl := newPeopleIndex(in)
	ms := orderedMeetings(in)
	byID := map[string]*Meeting{}
	for _, m := range ms {
		byID[m.Meta.ID] = m
	}
	var out []zepFact
	seen := map[string]bool{}
	for _, e := range in.Edges {
		key := edgeKey(e)
		if seen[key] {
			continue
		}
		seen[key] = true
		mid := e.Meeting
		if mid == "" {
			mid = e.Span.Meeting
		}
		valid := ""
		if m := byID[mid]; m != nil {
			valid = meetingTime(m.Meta)
		}
		span, hash := e.Span.String(), edgeHash(e)
		src, dst := ppl.name(e.Src), ppl.name(e.Dst)
		rel := strings.ToLower(strings.Join(strings.FieldsFunc(e.Rel, func(r rune) bool { return r == '_' || r == '-' || r == ' ' }), " "))
		out = append(out, zepFact{key: key, input: zepEdgeInput{
			Fact:       fitWithSuffix(oneLine(src+" "+rel+" "+dst), " "+cite(span, hash), zepMaxFact),
			FactName:   zepFactName(e.Rel),
			SourceNode: zepNodeRef{Name: src},
			TargetNode: zepNodeRef{Name: dst},
			ValidAt:    valid,
			Metadata: map[string]string{
				"source": "meeting-codec", "key": key, "kind": "edge",
				"meeting": mid, "span": span, "hash": hash,
			},
		}})
	}
	latest := map[string]int{}
	for _, d := range deltaItems(ms) {
		switch d.Row.Kind {
		case format.KindDecision:
			src := ppl.name(d.Row.Owner)
			if src == "" {
				src = "Meeting " + d.Meeting.Meta.ID
			}
			dst := "Decision " + d.Row.ID
			if d.Row.ID == "" {
				dst = "Decision " + strings.TrimPrefix(d.Key, "delta:")
			}
			out = append(out, zepFact{key: d.Key, input: zepEdgeInput{
				Fact:       fitWithSuffix(src+" decided: "+oneLine(d.Row.Text), " "+cite(d.Span, d.Hash), zepMaxFact),
				FactName:   "DECIDED",
				SourceNode: zepNodeRef{Name: src},
				TargetNode: zepNodeRef{Name: dst},
				ValidAt:    meetingTime(d.Meeting.Meta),
				Metadata: map[string]string{
					"source": "meeting-codec", "key": d.Key, "kind": d.Row.Kind, "id": d.Row.ID,
					"meeting": d.Meeting.Meta.ID, "span": d.Span, "hash": d.Hash,
				},
			}})
			if d.Row.ID != "" {
				latest[d.Row.ID] = len(out) - 1
			}
		case format.KindReverse:
			i, ok := latest[d.Row.ID]
			if !ok || d.Row.ID == "" {
				continue
			}
			delete(latest, d.Row.ID)
			out[i].input.InvalidAt = meetingTime(d.Meeting.Meta)
			out[i].input.Metadata["reversed_by"] = d.Key
		}
	}
	return out
}

// zepFactName turns a relation into SCREAMING_SNAKE_CASE of at most 50 chars.
func zepFactName(rel string) string {
	var b strings.Builder
	under := false
	for _, r := range strings.ToUpper(rel) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			under = false
		} else if !under && b.Len() > 0 {
			b.WriteByte('_')
			under = true
		}
	}
	s := strings.Trim(b.String(), "_")
	if len(s) > zepMaxFactName {
		s = strings.Trim(s[:zepMaxFactName], "_")
	}
	if s == "" {
		return "RELATES_TO"
	}
	return s
}

type zepAddResponse struct {
	Edges []struct {
		UUID           string `json:"uuid"`
		SourceNodeUUID string `json:"source_node_uuid"`
		TargetNodeUUID string `json:"target_node_uuid"`
	} `json:"edges"`
}

func (t zepTarget) Export(ctx context.Context, in *Input, opt Options) (*Report, error) {
	if err := validateInput("zep", in); err != nil {
		return nil, err
	}
	graphID, userID := targetOpt(opt, "graph_id", ""), targetOpt(opt, "user_id", "")
	if (graphID == "") == (userID == "") {
		return nil, fmt.Errorf("export: zep: set exactly one of target graph_id or user_id (the v4 graph or user UUID)")
	}
	graph, scope := graphID, "graph_id="+graphID
	if userID != "" {
		graph, scope = userID, "user_id="+userID
	}
	dedup := targetOpt(opt, "deduplicate", "") == "true"
	c, err := newClient("zep", "ZEP_API_KEY", zepDefaultBase, opt, "Authorization", "Api-Key ")
	if err != nil {
		return nil, err
	}
	if err := c.requireKey(); err != nil {
		return nil, err
	}
	r, err := startRun("zep", in, opt, scope)
	if err != nil {
		return nil, err
	}
	base := "/api/v4/graphs/" + pathID(graph) + "/edges"
	facts := zepFacts(in)
	wants := make([]want, len(facts))
	for i, f := range facts {
		wants[i] = want{f.key, f.hash()}
	}
	steps, deletes, err := r.plan(wants, func(k string) bool { return !strings.HasPrefix(k, zepNodePrefix) })
	if err != nil {
		return r.finish(err)
	}

	var adds []int
	replacing := map[int]bool{}
	for _, s := range steps {
		f := facts[s.idx]
		switch s.action {
		case ActionSkip:
			r.skipped(f.key, s.old.RemoteID)
		case ActionCreate:
			adds = append(adds, s.idx)
		case ActionUpdate:
			_, oldStruct, _ := strings.Cut(s.old.Hash, ".")
			if oldStruct == f.structHash() && s.old.RemoteID != "" {
				err := c.json(ctx, http.MethodPatch, base+"/"+pathID(s.old.RemoteID), map[string]string{"fact": f.input.Fact}, nil)
				if err == nil {
					r.updated(f.key, f.hash(), s.old.RemoteID)
					continue
				}
				if !isStatus(err, http.StatusNotFound) {
					return r.finish(err)
				}
			} else if s.old.RemoteID != "" {
				err := c.json(ctx, http.MethodDelete, base+"/"+pathID(s.old.RemoteID), nil, nil)
				if err != nil && !isStatus(err, http.StatusNotFound) {
					return r.finish(err)
				}
			}
			r.led.drop(f.key)
			adds = append(adds, s.idx)
			replacing[s.idx] = true
		}
	}

	for start := 0; start < len(adds); start += zepBatch {
		batch := adds[start:min(start+zepBatch, len(adds))]
		inputs := make([]zepEdgeInput, len(batch))
		for i, idx := range batch {
			e := facts[idx].input
			e.SourceNode = zepResolveNode(r.led, e.SourceNode)
			e.TargetNode = zepResolveNode(r.led, e.TargetNode)
			inputs[i] = e
		}
		body := map[string]any{"edges": inputs}
		if dedup {
			body["deduplicate"] = true
		}
		var resp zepAddResponse
		if err := c.json(ctx, http.MethodPost, base, body, &resp); err != nil {
			return r.finish(err)
		}
		if !c.dry && len(resp.Edges) != len(batch) {
			return r.finish(fmt.Errorf("export: zep: add edges answered %d acknowledgements for %d edges; check the graph for duplicates before re-running", len(resp.Edges), len(batch)))
		}
		for i, idx := range batch {
			f := facts[idx]
			id := ""
			if !c.dry {
				ack := resp.Edges[i]
				id = ack.UUID
				if inputs[i].SourceNode.UUID == "" && ack.SourceNodeUUID != "" {
					r.led.put(zepNodePrefix+inputs[i].SourceNode.Name, "", ack.SourceNodeUUID)
				}
				if inputs[i].TargetNode.UUID == "" && ack.TargetNodeUUID != "" {
					r.led.put(zepNodePrefix+inputs[i].TargetNode.Name, "", ack.TargetNodeUUID)
				}
			}
			if replacing[idx] {
				r.updated(f.key, f.hash(), id)
			} else {
				r.created(f.key, f.hash(), id)
			}
		}
	}

	for _, key := range deletes {
		old, _ := r.led.get(key)
		if old.RemoteID != "" {
			err := c.json(ctx, http.MethodDelete, base+"/"+pathID(old.RemoteID), nil, nil)
			if err != nil && !isStatus(err, http.StatusNotFound) {
				return r.finish(err)
			}
		}
		r.deleted(key, old.RemoteID)
	}
	return r.finish(nil)
}

// zepResolveNode refers to a node by the UUID the ledger learned for its
// name, or by name (with summary) when the node is new.
func zepResolveNode(led *ledger, n zepNodeRef) zepNodeRef {
	if row, ok := led.get(zepNodePrefix + n.Name); ok && row.RemoteID != "" {
		return zepNodeRef{UUID: row.RemoteID}
	}
	return n
}
