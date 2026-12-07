// Package readai lists Read AI meetings and fetches their transcripts.
// EXPERIMENTAL: the Read AI API is in open beta.
//
// Docs used (December 2026):
//   - https://support.read.ai/hc/en-us/articles/49381161088659-API-Reference
//     (base https://api.read.ai; GET /v1/meetings with limit <= 10,
//     start_time_ms.gte, cursor = id of the last meeting on the previous
//     page; envelope {object, has_more, data}; newest first; GET
//     /v1/meetings/{id} with expand[]=transcript; 100 requests per minute)
//   - https://support.read.ai/hc/en-us/articles/49380809380371-API-Keys-Authentication
//     (OAuth 2.1; access tokens last 10 minutes)
//
// cfg.APIKey is an OAuth access token. This connector does not refresh it:
// on 401 it returns ErrAuth so the caller can refresh and retry.
//
// Assumed, not confirmed by the docs: the transcript under expand[]=transcript
// on GET /v1/meetings/{id} has the shape shown for the live endpoint
// ({speakers, turns: [{speaker: {name}, text, start_time_ms, end_time_ms}]});
// turn times above 1e11 are read as Unix milliseconds and made relative to
// the meeting start, smaller ones as offsets. Read AI has no updated_at
// field, so SourceRev is a hash of the listed id, title and start/end times
// (it changes when a live meeting ends). Deleted meetings drop out of the
// list. A meeting without end_time_ms is still running: Fetch returns
// ErrNotReady.
//
// Extra settings:
//   - page_size: meetings per list page (default and maximum 10)
package readai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/doluz/meeting-codec/connectors/internal/core"
	"github.com/doluz/meeting-codec/format"
)

// Name is the connector name.
const Name = "readai"

// DefaultBaseURL is the API root.
const DefaultBaseURL = "https://api.read.ai"

const maxPages = 100000

// Connector reads the meetings one Read AI user can open.
type Connector struct {
	c        *core.Client
	pageSize int
}

// New returns a Read AI connector. cfg.APIKey is an OAuth access token.
func New(cfg core.Config) (*Connector, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, fmt.Errorf("%s: OAuth access token required (set READAI_ACCESS_TOKEN)", Name)
	}
	cl := core.NewClient(Name, cfg, DefaultBaseURL)
	cl.Header.Set("Authorization", "Bearer "+strings.TrimSpace(cfg.APIKey))
	return &Connector{c: cl, pageSize: cfg.PageSize(10, 10)}, nil
}

// Name returns "readai".
func (c *Connector) Name() string { return Name }

type person struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

type meeting struct {
	ID           string      `json:"id"`
	Title        string      `json:"title"`
	StartTimeMS  core.Number `json:"start_time_ms"`
	EndTimeMS    core.Number `json:"end_time_ms"`
	ReportURL    string      `json:"report_url"`
	Participants []person    `json:"participants"`
	Owner        *person     `json:"owner"`
	Transcript   *struct {
		Turns []struct {
			Speaker     person      `json:"speaker"`
			Text        string      `json:"text"`
			StartTimeMS core.Number `json:"start_time_ms"`
			EndTimeMS   core.Number `json:"end_time_ms"`
		} `json:"turns"`
	} `json:"transcript"`
}

// rev is the part of a listed meeting that SourceRev hashes.
type rev struct {
	ID    string
	Title string
	Start float64
	End   float64
	Ended bool
}

// List pages through GET /v1/meetings (start_time_ms.gte = since).
func (c *Connector) List(ctx context.Context, since time.Time) ([]core.Ref, error) {
	var refs []core.Ref
	cursor := ""
	seen := map[string]bool{}
	for page := 0; ; page++ {
		if page >= maxPages {
			return nil, fmt.Errorf("%s: list: more than %d pages", Name, maxPages)
		}
		q := url.Values{"limit": {strconv.Itoa(c.pageSize)}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		if !since.IsZero() {
			q.Set("start_time_ms.gte", strconv.FormatInt(since.UnixMilli(), 10))
		}
		var p struct {
			HasMore bool      `json:"has_more"`
			Data    []meeting `json:"data"`
		}
		if _, err := c.c.GetJSON(ctx, "/v1/meetings", q, &p); err != nil {
			return nil, err
		}
		for _, m := range p.Data {
			if m.ID == "" || seen[m.ID] {
				continue
			}
			seen[m.ID] = true
			started := core.EpochTime(m.StartTimeMS.V)
			if !core.After(started, since) {
				continue
			}
			refs = append(refs, core.Ref{
				SourceID:  m.ID,
				Title:     m.Title,
				StartedAt: started,
				SourceRev: core.HashRev(rev{m.ID, m.Title, m.StartTimeMS.V, m.EndTimeMS.V, m.EndTimeMS.Valid}),
			})
		}
		if !p.HasMore || len(p.Data) == 0 {
			break
		}
		next := p.Data[len(p.Data)-1].ID
		if next == cursor {
			return nil, fmt.Errorf("%s: list: cursor %q repeats", Name, next)
		}
		cursor = next
	}
	core.SortNewestFirst(refs)
	return refs, nil
}

// Fetch downloads GET /v1/meetings/{id}?expand[]=transcript.
func (c *Connector) Fetch(ctx context.Context, ref core.Ref) (*format.Transcript, error) {
	if ref.SourceID == "" {
		return nil, fmt.Errorf("%s: fetch: empty meeting id", Name)
	}
	var m meeting
	resp, err := c.c.GetJSON(ctx, "/v1/meetings/"+url.PathEscape(ref.SourceID), url.Values{"expand[]": {"transcript"}}, &m)
	if err != nil {
		return nil, err
	}
	if !m.EndTimeMS.Valid {
		return nil, fmt.Errorf("%s: meeting %s: %w (meeting is still running)", Name, ref.SourceID, core.ErrNotReady)
	}
	if m.Transcript == nil {
		return nil, fmt.Errorf("%s: meeting %s: %w (no transcript in the report)", Name, ref.SourceID, core.ErrNotReady)
	}
	start := m.StartTimeMS.V
	t := &format.Transcript{
		Source:     Name,
		SourceID:   ref.SourceID,
		SourceRev:  ref.SourceRev,
		Title:      core.FirstNonEmpty(m.Title, ref.Title),
		StartedAt:  core.EpochTime(start),
		URL:        m.ReportURL,
		Utterances: make([]format.Utterance, 0, len(m.Transcript.Turns)),
		Payload:    json.RawMessage(resp.Body),
	}
	if t.StartedAt.IsZero() {
		t.StartedAt = ref.StartedAt
	}
	var ps []format.Participant
	for _, p := range m.Participants {
		ps = append(ps, format.Participant{Name: p.Name, Email: p.Email})
	}
	if m.Owner != nil {
		ps = append(ps, format.Participant{Name: m.Owner.Name, Email: m.Owner.Email})
	}
	t.Participants = core.Participants(ps)
	for _, turn := range m.Transcript.Turns {
		text := strings.TrimSpace(turn.Text)
		if text == "" {
			continue
		}
		s := offsetMS(turn.StartTimeMS.V, start)
		e := max(s, offsetMS(turn.EndTimeMS.V, start))
		t.Utterances = append(t.Utterances, format.Utterance{
			Speaker: core.FirstNonEmpty(turn.Speaker.Name, "Unknown"),
			Email:   strings.TrimSpace(turn.Speaker.Email),
			StartMS: s, EndMS: e, Text: text,
		})
	}
	core.SortUtterances(t.Utterances)
	return t, nil
}

// offsetMS makes a turn time relative to the meeting start when it is a
// Unix millisecond time.
func offsetMS(v, meetingStart float64) int64 {
	if v > 1e11 && meetingStart > 0 {
		v -= meetingStart
	}
	if v < 0 {
		v = 0
	}
	return int64(v)
}

var _ core.Connector = (*Connector)(nil)
