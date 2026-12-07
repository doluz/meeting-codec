// Mem0 platform API target.
//
// Docs (checked 2026-12-07):
//   - Add:    https://docs.mem0.ai/api-reference/memory/add-memories
//     POST /v3/memories/add/ {messages, user_id, infer, metadata}; with
//     infer=false the text is stored as-is and processing is synchronous, so
//     the answer carries results[].id (with infer=true it is queued and only
//     an event_id comes back).
//   - Update: https://docs.mem0.ai/api-reference/memory/update-memory
//     PUT /v1/memories/{memory_id}/ {text, metadata}
//   - Delete: https://docs.mem0.ai/api-reference/memory/delete-memory
//     DELETE /v1/memories/{memory_id}/
//   - Auth:   Authorization: Token <MEM0_API_KEY>
package export

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/doluz/meeting-codec/format"
)

const mem0DefaultBase = "https://api.mem0.ai"

type mem0Target struct{}

func (mem0Target) Name() string { return "mem0" }

type mem0Item struct {
	key  string
	text string
	meta map[string]string
	hash string
}

// mem0Items makes one memory per digest row. The text carries the
// citation, the metadata carries meeting, kind, id, owner, due, span, hash.
func mem0Items(in *Input) []mem0Item {
	ppl := newPeopleIndex(in)
	var out []mem0Item
	for _, d := range deltaItems(orderedMeetings(in)) {
		text := deltaLine(d, ppl) + " " + cite(d.Span, d.Hash)
		meta := map[string]string{
			"source":  "meeting-codec",
			"key":     d.Key,
			"meeting": d.Meeting.Meta.ID,
			"date":    d.Meeting.Meta.Date,
			"kind":    d.Row.Kind,
			"id":      d.Row.ID,
			"owner":   ppl.name(d.Row.Owner),
			"due":     d.Row.Due,
			"span":    d.Span,
			"hash":    d.Hash,
		}
		b, _ := json.Marshal(struct {
			Text string            `json:"text"`
			Meta map[string]string `json:"metadata"`
		}{text, meta})
		out = append(out, mem0Item{key: d.Key, text: text, meta: meta, hash: format.HashText(string(b))})
	}
	return out
}

func (t mem0Target) Export(ctx context.Context, in *Input, opt Options) (*Report, error) {
	if err := validateInput("mem0", in); err != nil {
		return nil, err
	}
	userID := targetOpt(opt, "user_id", "meeting-codec")
	c, err := newClient("mem0", "MEM0_API_KEY", mem0DefaultBase, opt, "Authorization", "Token ")
	if err != nil {
		return nil, err
	}
	if err := c.requireKey(); err != nil {
		return nil, err
	}
	r, err := startRun("mem0", in, opt, "user_id="+userID)
	if err != nil {
		return nil, err
	}
	items := mem0Items(in)
	wants := make([]want, len(items))
	for i, it := range items {
		wants[i] = want{it.key, it.hash}
	}
	steps, deletes, err := r.plan(wants, nil)
	if err != nil {
		return r.finish(err)
	}
	for _, s := range steps {
		it := items[s.idx]
		switch s.action {
		case ActionSkip:
			r.skipped(it.key, s.old.RemoteID)
		case ActionCreate:
			id, err := mem0Add(ctx, c, userID, it)
			if err != nil {
				return r.finish(err)
			}
			r.created(it.key, it.hash, id)
		case ActionUpdate:
			body := map[string]any{"text": it.text, "metadata": it.meta}
			err := c.json(ctx, http.MethodPut, "/v1/memories/"+pathID(s.old.RemoteID)+"/", body, nil)
			if isStatus(err, http.StatusNotFound) {
				// The memory is gone remotely: add it again.
				id, err := mem0Add(ctx, c, userID, it)
				if err != nil {
					return r.finish(err)
				}
				r.updated(it.key, it.hash, id)
				continue
			}
			if err != nil {
				return r.finish(err)
			}
			r.updated(it.key, it.hash, s.old.RemoteID)
		}
	}
	for _, key := range deletes {
		old, _ := r.led.get(key)
		err := c.json(ctx, http.MethodDelete, "/v1/memories/"+pathID(old.RemoteID)+"/", nil, nil)
		if err != nil && !isStatus(err, http.StatusNotFound) {
			return r.finish(err)
		}
		r.deleted(key, old.RemoteID)
	}
	return r.finish(nil)
}

type mem0Result struct {
	ID    string `json:"id"`
	Event string `json:"event"`
}

// mem0Add stores one memory as-is (infer=false) and returns its id.
func mem0Add(ctx context.Context, c *client, userID string, it mem0Item) (string, error) {
	body := map[string]any{
		"messages": []map[string]string{{"role": "user", "content": it.text}},
		"user_id":  userID,
		"infer":    false,
		"metadata": it.meta,
	}
	var raw json.RawMessage
	if err := c.json(ctx, http.MethodPost, "/v3/memories/add/", body, &raw); err != nil {
		return "", err
	}
	if c.dry {
		return "", nil
	}
	// The documented answer is {"message", "results": [...]}; older
	// deployments answer with the bare results array. Accept both.
	var results []mem0Result
	var obj struct {
		Results []mem0Result `json:"results"`
		EventID string       `json:"event_id"`
		Status  string       `json:"status"`
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &results); err != nil {
			return "", fmt.Errorf("export: mem0: decode add response: %w", err)
		}
	} else if len(trimmed) > 0 {
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return "", fmt.Errorf("export: mem0: decode add response: %w", err)
		}
		results = obj.Results
	}
	for _, res := range results {
		if res.ID != "" {
			return res.ID, nil
		}
	}
	return "", fmt.Errorf("export: mem0: add for %s returned no memory id (status %q, event %q); the server may have queued it, check for a duplicate before re-running", it.key, obj.Status, obj.EventID)
}
