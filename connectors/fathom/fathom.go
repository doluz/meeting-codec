// Package fathom lists Fathom meetings and fetches their transcripts.
//
// Docs used (December 2026):
//   - https://developers.fathom.ai/api-overview (base
//     https://api.fathom.ai/external/v1, X-Api-Key header, 60 calls per
//     minute, 429 with Retry-After)
//   - https://developers.fathom.ai/api-reference/openapi.yaml (GET /meetings:
//     cursor, created_after, include_transcript; envelope {items, next_cursor,
//     limit}; GET /recordings/{recording_id}/transcript -> {transcript: [...]})
//
// List calls GET /meetings without transcripts (pages of 10, newest first).
// Fetch calls GET /recordings/{recording_id}/transcript. That endpoint has
// only the transcript, so Fetch takes the title and start time from the
// Ref and builds participants from the transcript's speakers (display name
// and matched calendar invitee email); calendar invitees who did not speak
// are not included.
//
// Fathom has no updated_at field, so SourceRev is a hash of the listed
// meeting (title, times, invitees and their matched speaker names).
// Deleted meetings drop out of the list. Transcript timestamps are
// "HH:MM:SS"; an utterance ends where the next one starts.
package fathom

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
const Name = "fathom"

// DefaultBaseURL is the external API root.
const DefaultBaseURL = "https://api.fathom.ai/external/v1"

const maxPages = 100000

// Connector reads one Fathom account.
type Connector struct{ c *core.Client }

// New returns a Fathom connector. cfg.APIKey is the Fathom API key.
func New(cfg core.Config) (*Connector, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, fmt.Errorf("%s: API key required (set FATHOM_API_KEY)", Name)
	}
	cl := core.NewClient(Name, cfg, DefaultBaseURL)
	cl.Header.Set("X-Api-Key", strings.TrimSpace(cfg.APIKey))
	return &Connector{c: cl}, nil
}

// Name returns "fathom".
func (c *Connector) Name() string { return Name }

type invitee struct {
	Name                      string `json:"name"`
	Email                     string `json:"email"`
	MatchedSpeakerDisplayName string `json:"matched_speaker_display_name"`
}

type meeting struct {
	Title              string    `json:"title"`
	MeetingTitle       string    `json:"meeting_title"`
	RecordingID        int64     `json:"recording_id"`
	URL                string    `json:"url"`
	ShareURL           string    `json:"share_url"`
	CreatedAt          string    `json:"created_at"`
	ScheduledStartTime string    `json:"scheduled_start_time"`
	RecordingStartTime string    `json:"recording_start_time"`
	RecordingEndTime   string    `json:"recording_end_time"`
	TranscriptLanguage string    `json:"transcript_language"`
	CalendarInvitees   []invitee `json:"calendar_invitees"`
}

func (m meeting) started() time.Time {
	for _, s := range []string{m.RecordingStartTime, m.ScheduledStartTime, m.CreatedAt} {
		if t := core.ParseTime(s); !t.IsZero() {
			return t
		}
	}
	return time.Time{}
}

// List follows next_cursor through GET /meetings, filtered by created_after.
func (c *Connector) List(ctx context.Context, since time.Time) ([]core.Ref, error) {
	var refs []core.Ref
	cursor := ""
	seenCursor := map[string]bool{}
	for page := 0; ; page++ {
		if page >= maxPages {
			return nil, fmt.Errorf("%s: list: more than %d pages", Name, maxPages)
		}
		q := url.Values{}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		if !since.IsZero() {
			q.Set("created_after", since.UTC().Format(time.RFC3339))
		}
		var p struct {
			Items      []meeting `json:"items"`
			NextCursor *string   `json:"next_cursor"`
		}
		if _, err := c.c.GetJSON(ctx, "/meetings", q, &p); err != nil {
			return nil, err
		}
		for _, m := range p.Items {
			if m.RecordingID == 0 {
				continue
			}
			started := m.started()
			if !core.After(started, since) {
				continue
			}
			refs = append(refs, core.Ref{
				SourceID:  strconv.FormatInt(m.RecordingID, 10),
				Title:     core.FirstNonEmpty(m.Title, m.MeetingTitle),
				StartedAt: started,
				SourceRev: core.HashRev(m),
			})
		}
		if p.NextCursor == nil || *p.NextCursor == "" {
			break
		}
		cursor = *p.NextCursor
		if seenCursor[cursor] {
			return nil, fmt.Errorf("%s: list: cursor %q repeats", Name, cursor)
		}
		seenCursor[cursor] = true
	}
	core.SortNewestFirst(refs)
	return refs, nil
}

type item struct {
	Speaker struct {
		DisplayName                 string `json:"display_name"`
		MatchedCalendarInviteeEmail string `json:"matched_calendar_invitee_email"`
	} `json:"speaker"`
	Text      string `json:"text"`
	Timestamp string `json:"timestamp"`
}

// Fetch downloads GET /recordings/{recording_id}/transcript.
func (c *Connector) Fetch(ctx context.Context, ref core.Ref) (*format.Transcript, error) {
	if _, err := strconv.ParseInt(ref.SourceID, 10, 64); err != nil {
		return nil, fmt.Errorf("%s: fetch: recording id %q is not a number", Name, ref.SourceID)
	}
	var body struct {
		Transcript []item `json:"transcript"`
	}
	resp, err := c.c.GetJSON(ctx, "/recordings/"+ref.SourceID+"/transcript", nil, &body)
	if err != nil {
		return nil, err
	}
	t := &format.Transcript{
		Source:     Name,
		SourceID:   ref.SourceID,
		SourceRev:  ref.SourceRev,
		Title:      ref.Title,
		StartedAt:  ref.StartedAt,
		Utterances: make([]format.Utterance, 0, len(body.Transcript)),
		Payload:    json.RawMessage(resp.Body),
	}
	var ps []format.Participant
	for _, it := range body.Transcript {
		text := strings.TrimSpace(it.Text)
		if text == "" {
			continue
		}
		start, err := format.ParseClock(it.Timestamp)
		if err != nil {
			return nil, fmt.Errorf("%s: recording %s: timestamp %q: %w", Name, ref.SourceID, it.Timestamp, err)
		}
		speaker := core.FirstNonEmpty(it.Speaker.DisplayName, it.Speaker.MatchedCalendarInviteeEmail, "Unknown")
		email := strings.TrimSpace(it.Speaker.MatchedCalendarInviteeEmail)
		t.Utterances = append(t.Utterances, format.Utterance{Speaker: speaker, Email: email, StartMS: start, EndMS: start, Text: text})
		if it.Speaker.DisplayName != "" || email != "" {
			ps = append(ps, format.Participant{Name: strings.TrimSpace(it.Speaker.DisplayName), Email: email})
		}
	}
	core.SortUtterances(t.Utterances)
	for i := range t.Utterances {
		if i+1 < len(t.Utterances) && t.Utterances[i+1].StartMS > t.Utterances[i].StartMS {
			t.Utterances[i].EndMS = t.Utterances[i+1].StartMS
		}
	}
	t.Participants = core.Participants(ps)
	return t, nil
}

var _ core.Connector = (*Connector)(nil)
