// Package fireflies lists Fireflies.ai transcripts and fetches them through
// the GraphQL API.
//
// Docs used (December 2026):
//   - https://docs.fireflies.ai/fundamentals/authorization (POST
//     https://api.fireflies.ai/graphql, Authorization: Bearer <key>)
//   - https://docs.fireflies.ai/graphql-api/query/transcripts (fromDate
//     DateTime, limit <= 50, skip)
//   - https://docs.fireflies.ai/graphql-api/query/transcript,
//     https://docs.fireflies.ai/schema/transcript, /schema/sentence,
//     /schema/meeting-attendee
//   - https://docs.fireflies.ai/fundamentals/errors and
//     https://docs.fireflies.ai/miscellaneous/error-codes (error codes)
//   - https://docs.fireflies.ai/fundamentals/limits (429 + Retry-After)
//
// Fireflies has no updated_at field, so SourceRev is a hash of the listed
// fields (title, date, duration, is_live). It changes when a live meeting
// finishes or is reprocessed to a new length; text edits made later in the
// Fireflies app do not change it. Deleted transcripts drop out of the list.
// Sentence start_time/end_time are typed String in the schema; they are read
// as seconds whether they arrive as numbers or strings.
//
// Extra settings:
//   - page_size: transcripts per list page (default and maximum 50)
//   - text_field: "raw_text" to keep the unedited ASR text instead of
//     "text" (the default, which includes edits made in Fireflies)
package fireflies

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/doluz/meeting-codec/connectors/internal/core"
	"github.com/doluz/meeting-codec/format"
)

// Name is the connector name.
const Name = "fireflies"

// DefaultBaseURL is the GraphQL endpoint.
const DefaultBaseURL = "https://api.fireflies.ai/graphql"

const maxPages = 100000

// Connector reads one Fireflies account.
type Connector struct {
	c         *core.Client
	pageSize  int
	textField string
}

// New returns a Fireflies connector. cfg.APIKey is the Fireflies API key.
func New(cfg core.Config) (*Connector, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, fmt.Errorf("%s: API key required (set FIREFLIES_API_KEY)", Name)
	}
	cl := core.NewClient(Name, cfg, DefaultBaseURL)
	cl.Header.Set("Authorization", "Bearer "+strings.TrimSpace(cfg.APIKey))
	return &Connector{c: cl, pageSize: cfg.PageSize(50, 50), textField: cfg.Get("text_field", "text")}, nil
}

// Name returns "fireflies".
func (c *Connector) Name() string { return Name }

const listQuery = `query Transcripts($fromDate: DateTime, $limit: Int, $skip: Int) {
  transcripts(fromDate: $fromDate, limit: $limit, skip: $skip) {
    id title date duration is_live
  }
}`

const fetchQuery = `query Transcript($id: String!) {
  transcript(id: $id) {
    id title date dateString duration is_live meeting_link transcript_url organizer_email participants
    meeting_attendees { displayName email name }
    sentences { index speaker_name speaker_id raw_text text start_time end_time }
  }
}`

type gqlError struct {
	Message    string `json:"message"`
	Code       string `json:"code"`
	Extensions struct {
		Code   string `json:"code"`
		Status int    `json:"status"`
	} `json:"extensions"`
}

func (e gqlError) code() string {
	return strings.ToLower(core.FirstNonEmpty(e.Extensions.Code, e.Code))
}

// authCodes are GraphQL error codes that mean the key is bad or lacks access.
var authCodes = map[string]bool{
	"auth_failed": true, "unauthenticated": true, "unauthorized": true, "forbidden": true,
	"invalid_api_key": true, "invalid_token": true, "account_cancelled": true,
}

type listItem struct {
	ID       string      `json:"id"`
	Title    string      `json:"title"`
	Date     core.Number `json:"date"`
	Duration core.Number `json:"duration"`
	IsLive   bool        `json:"is_live"`
}

// query posts one GraphQL request and decodes data into out. It returns the
// raw response body.
func (c *Connector) query(ctx context.Context, q string, vars map[string]any, out any) ([]byte, error) {
	resp, err := c.c.Do(ctx, core.Request{Method: "POST", Body: map[string]any{"query": q, "variables": vars}})
	if err != nil {
		if resp != nil {
			if gerr := graphQLError(resp.Body); gerr != nil && authCodes[gerr.code()] {
				return nil, fmt.Errorf("%s: %w: %s (%s)", Name, core.ErrAuth, gerr.Message, gerr.code())
			}
		}
		return nil, err
	}
	if gerr := graphQLError(resp.Body); gerr != nil {
		if authCodes[gerr.code()] {
			return nil, fmt.Errorf("%s: %w: %s (%s)", Name, core.ErrAuth, gerr.Message, gerr.code())
		}
		return nil, fmt.Errorf("%s: GraphQL error %s: %s", Name, gerr.code(), gerr.Message)
	}
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(resp.Body, &env); err != nil {
		return nil, fmt.Errorf("%s: decode response: %w", Name, err)
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return nil, fmt.Errorf("%s: decode data: %w", Name, err)
	}
	return resp.Body, nil
}

func graphQLError(body []byte) *gqlError {
	var env struct {
		Errors []gqlError `json:"errors"`
	}
	if json.Unmarshal(body, &env) != nil || len(env.Errors) == 0 {
		return nil
	}
	return &env.Errors[0]
}

// List pages through transcripts(fromDate, limit, skip) until a short page.
func (c *Connector) List(ctx context.Context, since time.Time) ([]core.Ref, error) {
	var refs []core.Ref
	seen := map[string]bool{}
	for page, skip := 0, 0; ; page++ {
		if page >= maxPages {
			return nil, fmt.Errorf("%s: list: more than %d pages", Name, maxPages)
		}
		vars := map[string]any{"limit": c.pageSize, "skip": skip}
		if !since.IsZero() {
			vars["fromDate"] = since.UTC().Format("2006-01-02T15:04:05.000Z")
		}
		var data struct {
			Transcripts []listItem `json:"transcripts"`
		}
		if _, err := c.query(ctx, listQuery, vars, &data); err != nil {
			return nil, err
		}
		for _, it := range data.Transcripts {
			if it.ID == "" || seen[it.ID] {
				continue
			}
			seen[it.ID] = true
			started := core.EpochTime(it.Date.V)
			if !core.After(started, since) {
				continue
			}
			refs = append(refs, core.Ref{SourceID: it.ID, Title: it.Title, StartedAt: started, SourceRev: core.HashRev(it)})
		}
		if len(data.Transcripts) < c.pageSize {
			break
		}
		skip += len(data.Transcripts)
	}
	core.SortNewestFirst(refs)
	return refs, nil
}

type sentence struct {
	Index       int         `json:"index"`
	SpeakerName string      `json:"speaker_name"`
	SpeakerID   any         `json:"speaker_id"`
	RawText     string      `json:"raw_text"`
	Text        string      `json:"text"`
	StartTime   core.Number `json:"start_time"`
	EndTime     core.Number `json:"end_time"`
}

type transcript struct {
	ID               string      `json:"id"`
	Title            string      `json:"title"`
	Date             core.Number `json:"date"`
	DateString       string      `json:"dateString"`
	IsLive           bool        `json:"is_live"`
	MeetingLink      string      `json:"meeting_link"`
	TranscriptURL    string      `json:"transcript_url"`
	Participants     []string    `json:"participants"`
	MeetingAttendees []struct {
		DisplayName string `json:"displayName"`
		Email       string `json:"email"`
		Name        string `json:"name"`
	} `json:"meeting_attendees"`
	Sentences []sentence `json:"sentences"`
}

// Fetch downloads transcript(id). A live meeting is ErrNotReady (its
// sentences are captions in progress); a missing one is an error.
func (c *Connector) Fetch(ctx context.Context, ref core.Ref) (*format.Transcript, error) {
	var data struct {
		Transcript *transcript `json:"transcript"`
	}
	body, err := c.query(ctx, fetchQuery, map[string]any{"id": ref.SourceID}, &data)
	if err != nil {
		return nil, err
	}
	tr := data.Transcript
	if tr == nil {
		return nil, fmt.Errorf("%s: transcript %s not found", Name, ref.SourceID)
	}
	if tr.IsLive {
		return nil, fmt.Errorf("%s: transcript %s: %w (meeting is live)", Name, ref.SourceID, core.ErrNotReady)
	}
	t := &format.Transcript{
		Source:    Name,
		SourceID:  ref.SourceID,
		SourceRev: ref.SourceRev,
		Title:     core.FirstNonEmpty(tr.Title, ref.Title),
		StartedAt: core.EpochTime(tr.Date.V),
		URL:       core.FirstNonEmpty(tr.MeetingLink, tr.TranscriptURL),
		Payload:   json.RawMessage(body),
	}
	if t.StartedAt.IsZero() {
		t.StartedAt = core.ParseTime(tr.DateString)
	}
	if t.StartedAt.IsZero() {
		t.StartedAt = ref.StartedAt
	}
	var ps []format.Participant
	for _, a := range tr.MeetingAttendees {
		ps = append(ps, format.Participant{Name: core.FirstNonEmpty(a.DisplayName, a.Name), Email: a.Email})
	}
	if len(ps) == 0 {
		for _, e := range tr.Participants {
			ps = append(ps, format.Participant{Email: e})
		}
	}
	t.Participants = core.Participants(ps)
	t.Utterances = make([]format.Utterance, 0, len(tr.Sentences))
	for _, s := range tr.Sentences {
		text := s.Text
		if c.textField == "raw_text" || strings.TrimSpace(text) == "" {
			text = core.FirstNonEmpty(s.RawText, s.Text)
		}
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		speaker := strings.TrimSpace(s.SpeakerName)
		if speaker == "" {
			speaker = "Speaker " + speakerID(s.SpeakerID)
		}
		start := core.SecondsToMS(s.StartTime.V)
		end := max(start, core.SecondsToMS(s.EndTime.V))
		t.Utterances = append(t.Utterances, format.Utterance{Speaker: speaker, StartMS: start, EndMS: end, Text: text})
	}
	core.SortUtterances(t.Utterances)
	return t, nil
}

func speakerID(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	return "?"
}

var _ core.Connector = (*Connector)(nil)
