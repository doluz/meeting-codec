// Letta API target.
//
// Docs (checked 2026-12-07):
//   - Agent blocks: https://docs.letta.com/api/resources/agents/subresources/blocks
//     GET|PATCH /v1/agents/{agent_id}/core-memory/blocks/{block_label}
//     (PATCH body BlockUpdate: value, limit, ...);
//     PATCH /v1/agents/{agent_id}/core-memory/blocks/attach/{block_id};
//     PATCH /v1/agents/{agent_id}/core-memory/blocks/detach/{block_id}
//   - Create block: https://docs.letta.com/api/resources/blocks/methods/create/index.md
//     POST /v1/blocks/ {label, value, limit, description} -> {id, ...}
//   - Passages:     https://docs.letta.com/api/resources/agents/subresources/passages/index.md
//     POST /v1/agents/{agent_id}/archival-memory {text, tags, created_at}
//     -> array of passages {id, text, ...};
//     DELETE /v1/agents/{agent_id}/archival-memory/{memory_id}.
//     No passage update is documented, so a changed passage is delete + create.
//   - Auth: Authorization: Bearer <LETTA_API_KEY>
//
// Assumed (not stated in the docs): a PATCH of a block label the agent does
// not have answers 404; the export then creates the block and attaches it.
//
// Options.Target: agent_id (required), block_label (default meeting_state),
// window_chars (transcript window size, default 2000).
package export

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/doluz/meeting-codec/format"
)

const (
	lettaDefaultBase  = "https://api.letta.com"
	lettaDefaultLabel = "meeting_state"
	lettaKeyframeKey  = "keyframe"
	// lettaDefaultLimit is the block size below which the export leaves the
	// block's character limit alone.
	lettaDefaultLimit = 5000
)

type lettaTarget struct{}

func (lettaTarget) Name() string { return "letta" }

type lettaPassage struct {
	key       string
	text      string
	tags      []string
	createdAt string
}

func (p lettaPassage) hash() string {
	return format.HashText(p.text + "\x00" + strings.Join(p.tags, ",") + "\x00" + p.createdAt)
}

// lettaBlockValue is the keyframe with a citation header.
func lettaBlockValue(in *Input) string {
	ms := orderedMeetings(in)
	asOf := ""
	if len(ms) > 0 {
		last := ms[len(ms)-1].Meta
		asOf = fmt.Sprintf(" as of %s@%d", last.ID, last.Rev)
	}
	return fmt.Sprintf("[meeting-codec keyframe #%s%s]\n%s", format.HashText(in.Keyframe), asOf, in.Keyframe)
}

// lettaPassages makes one passage per digest row and per transcript window,
// each starting with its span and hash.
func lettaPassages(in *Input, winChars int) []lettaPassage {
	ppl := newPeopleIndex(in)
	ms := orderedMeetings(in)
	var out []lettaPassage
	for _, d := range deltaItems(ms) {
		out = append(out, lettaPassage{
			key:       d.Key,
			text:      cite(d.Span, d.Hash) + " " + deltaLine(d, ppl) + " (meeting " + d.Meeting.Meta.ID + ", " + d.Meeting.Meta.Date + ")",
			tags:      []string{"meeting-codec", "meeting:" + d.Meeting.Meta.ID, "kind:" + d.Row.Kind},
			createdAt: meetingTime(d.Meeting.Meta),
		})
	}
	for _, m := range ms {
		for _, w := range transcriptWindows(m, winChars) {
			out = append(out, lettaPassage{
				key:       w.Key,
				text:      fmt.Sprintf("%s transcript %s part %d/%d\n%s", cite(w.Span.String(), w.Hash), m.Meta.ID, w.N, w.Of, w.Text),
				tags:      []string{"meeting-codec", "meeting:" + m.Meta.ID, "transcript"},
				createdAt: meetingTime(m.Meta),
			})
		}
	}
	return out
}

func (t lettaTarget) Export(ctx context.Context, in *Input, opt Options) (*Report, error) {
	if err := validateInput("letta", in); err != nil {
		return nil, err
	}
	agent := targetOpt(opt, "agent_id", "")
	if agent == "" {
		return nil, fmt.Errorf("export: letta: target agent_id is required")
	}
	label := targetOpt(opt, "block_label", lettaDefaultLabel)
	winChars, err := windowChars(opt)
	if err != nil {
		return nil, err
	}
	c, err := newClient("letta", "LETTA_API_KEY", lettaDefaultBase, opt, "Authorization", "Bearer ")
	if err != nil {
		return nil, err
	}
	if err := c.requireKey(); err != nil {
		return nil, err
	}
	r, err := startRun("letta", in, opt, "agent_id="+agent+",block_label="+label)
	if err != nil {
		return nil, err
	}
	agentPath := "/v1/agents/" + pathID(agent)

	passages := lettaPassages(in, winChars)
	var wants []want
	value := ""
	if strings.TrimSpace(in.Keyframe) != "" {
		value = lettaBlockValue(in)
		wants = append(wants, want{lettaKeyframeKey, format.HashText(label + "\x00" + value)})
	}
	for _, p := range passages {
		wants = append(wants, want{p.key, p.hash()})
	}
	steps, deletes, err := r.plan(wants, nil)
	if err != nil {
		return r.finish(err)
	}

	for _, s := range steps {
		w := wants[s.idx]
		if s.action == ActionSkip {
			r.skipped(w.key, s.old.RemoteID)
			continue
		}
		if w.key == lettaKeyframeKey {
			id, created, err := lettaPutBlock(ctx, c, agentPath, label, value)
			if err != nil {
				return r.finish(err)
			}
			if created || s.action == ActionCreate {
				r.created(w.key, w.hash, id)
			} else {
				r.updated(w.key, w.hash, id)
			}
			continue
		}
		p := passages[s.idx-(len(wants)-len(passages))]
		if s.action == ActionUpdate {
			if err := lettaDeletePassages(ctx, c, agentPath, s.old.RemoteID); err != nil {
				return r.finish(err)
			}
			r.led.drop(w.key)
		}
		id, err := lettaAddPassage(ctx, c, agentPath, p)
		if err != nil {
			return r.finish(err)
		}
		if s.action == ActionUpdate {
			r.updated(w.key, w.hash, id)
		} else {
			r.created(w.key, w.hash, id)
		}
	}

	for _, key := range deletes {
		old, _ := r.led.get(key)
		var err error
		if key == lettaKeyframeKey {
			// The keyframe is gone: detach the block, keep it in Letta.
			if old.RemoteID != "" {
				err = c.json(ctx, http.MethodPatch, agentPath+"/core-memory/blocks/detach/"+pathID(old.RemoteID), nil, nil)
			}
		} else {
			err = lettaDeletePassages(ctx, c, agentPath, old.RemoteID)
		}
		if err != nil && !isStatus(err, http.StatusNotFound) {
			return r.finish(err)
		}
		r.deleted(key, old.RemoteID)
	}
	return r.finish(nil)
}

type lettaBlock struct {
	ID string `json:"id"`
}

// lettaPutBlock updates the agent's block in place, or creates and
// attaches it when the agent has no block with that label.
func lettaPutBlock(ctx context.Context, c *client, agentPath, label, value string) (id string, created bool, err error) {
	update := map[string]any{"value": value}
	if n := utf8.RuneCountInString(value); n > lettaDefaultLimit {
		update["limit"] = n
	}
	var blk lettaBlock
	err = c.json(ctx, http.MethodPatch, agentPath+"/core-memory/blocks/"+pathID(label), update, &blk)
	if err == nil {
		return blk.ID, false, nil
	}
	if !isStatus(err, http.StatusNotFound) {
		return "", false, err
	}
	create := map[string]any{"label": label, "value": value, "description": "Current meeting state from Meeting Codec (KEYFRAME.md). Overwritten on each export."}
	if l, ok := update["limit"]; ok {
		create["limit"] = l
	}
	if err := c.json(ctx, http.MethodPost, "/v1/blocks/", create, &blk); err != nil {
		return "", false, err
	}
	if blk.ID == "" {
		return "", false, fmt.Errorf("export: letta: create block answered no id")
	}
	if err := c.json(ctx, http.MethodPatch, agentPath+"/core-memory/blocks/attach/"+pathID(blk.ID), nil, nil); err != nil {
		return "", false, err
	}
	return blk.ID, true, nil
}

// lettaAddPassage inserts one passage. Letta may split a long text into
// several passages; the remote id is then their ids joined by commas.
func lettaAddPassage(ctx context.Context, c *client, agentPath string, p lettaPassage) (string, error) {
	body := map[string]any{"text": p.text, "tags": p.tags}
	if p.createdAt != "" {
		body["created_at"] = p.createdAt
	}
	var resp []struct {
		ID string `json:"id"`
	}
	if err := c.json(ctx, http.MethodPost, agentPath+"/archival-memory", body, &resp); err != nil {
		return "", err
	}
	if c.dry {
		return "", nil
	}
	var ids []string
	for _, x := range resp {
		if x.ID != "" {
			ids = append(ids, x.ID)
		}
	}
	if len(ids) == 0 {
		return "", fmt.Errorf("export: letta: archival insert for %s answered no passage id", p.key)
	}
	return strings.Join(ids, ","), nil
}

// lettaDeletePassages deletes every passage id in a comma-joined remote id.
// A passage that is already gone is not an error.
func lettaDeletePassages(ctx context.Context, c *client, agentPath, remote string) error {
	for _, id := range strings.Split(remote, ",") {
		if id = strings.TrimSpace(id); id == "" {
			continue
		}
		err := c.json(ctx, http.MethodDelete, agentPath+"/archival-memory/"+pathID(id), nil, nil)
		if err != nil && !isStatus(err, http.StatusNotFound) {
			return err
		}
	}
	return nil
}
