// Package granola lists Granola notes and fetches their transcripts through
// the Granola public API (Business and Enterprise plans). It never reads
// Granola's local cache.
//
// Docs used (December 2026):
//   - https://docs.granola.ai/introduction.md (base
//     https://public-api.granola.ai/v1, Authorization: Bearer grn_...)
//   - https://docs.granola.ai/api-reference/list-notes.md (GET /notes:
//     created_after, page_size <= 30, cursor; envelope {notes, hasMore,
//     cursor}; items carry updated_at and deleted_at)
//   - https://docs.granola.ai/api-reference/get-note.md (GET /notes/{id}
//     ?include=transcript; 413 TRANSCRIPT_TOO_LARGE)
//   - https://docs.granola.ai/api-reference/get-transcript.md (GET
//     /notes/{id}/transcript, page_size <= 100, cursor)
//   - https://docs.granola.ai/api-reference/openapi.json (error codes, 429 RATE_LIMITED)
//
// SourceRev is the note's updated_at. A note with deleted_at is returned
// with Deleted set. The list has no calendar fields, so Ref.StartedAt is the
// note's created_at; Fetch uses the calendar event's scheduled start when
// the note has one. Transcript times are ISO 8601 date-times; they are made
// relative to the earliest transcript item. Items from the microphone are
// the note owner; items from system audio without a name are "Others".
//
// Extra settings:
//   - page_size: notes per list page (default and maximum 30)
package granola

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/doluz/meeting-codec/connectors/internal/core"
	"github.com/doluz/meeting-codec/format"
)

// Name is the connector name.
const Name = "granola"

// DefaultBaseURL is the public API root.
const DefaultBaseURL = "https://public-api.granola.ai/v1"

const maxPages = 100000

// Connector reads the notes one Granola API key can see.
type Connector struct {
	c        *core.Client
	pageSize int
}

// New returns a Granola connector. cfg.APIKey is a Granola API key.
func New(cfg core.Config) (*Connector, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, fmt.Errorf("%s: API key required (set GRANOLA_API_KEY)", Name)
	}
	cl := core.NewClient(Name, cfg, DefaultBaseURL)
	cl.Header.Set("Authorization", "Bearer "+strings.TrimSpace(cfg.APIKey))
	return &Connector{c: cl, pageSize: cfg.PageSize(30, 30)}, nil
}

// Name returns "granola".
func (c *Connector) Name() string { return Name }

type person struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

type listNote struct {
	ID        string  `json:"id"`
	Title     string  `json:"title"`
	Owner     *person `json:"owner"`
	CreatedAt string  `json:"created_at"`
	UpdatedAt string  `json:"updated_at"`
	DeletedAt *string `json:"deleted_at"`
}

// List follows the cursor through GET /notes, filtered by created_after.
func (c *Connector) List(ctx context.Context, since time.Time) ([]core.Ref, error) {
	var refs []core.Ref
	cursor := ""
	seen := map[string]bool{}
	for page := 0; ; page++ {
		if page >= maxPages {
			return nil, fmt.Errorf("%s: list: more than %d pages", Name, maxPages)
		}
		q := url.Values{"page_size": {strconv.Itoa(c.pageSize)}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		if !since.IsZero() {
			q.Set("created_after", since.UTC().Format(time.RFC3339))
		}
		var p struct {
			Notes   []listNote `json:"notes"`
			HasMore bool       `json:"hasMore"`
			Cursor  *string    `json:"cursor"`
		}
		if _, err := c.c.GetJSON(ctx, "/notes", q, &p); err != nil {
			return nil, err
		}
		for _, n := range p.Notes {
			if n.ID == "" {
				continue
			}
			started := core.ParseTime(n.CreatedAt)
			if !core.After(started, since) {
				continue
			}
			ref := core.Ref{SourceID: n.ID, Title: n.Title, StartedAt: started, SourceRev: n.UpdatedAt}
			if n.DeletedAt != nil && *n.DeletedAt != "" {
				ref.Deleted = true
			}
			refs = append(refs, ref)
		}
		if !p.HasMore || p.Cursor == nil || *p.Cursor == "" {
			break
		}
		cursor = *p.Cursor
		if seen[cursor] {
			return nil, fmt.Errorf("%s: list: cursor %q repeats", Name, cursor)
		}
		seen[cursor] = true
	}
	core.SortNewestFirst(refs)
	return refs, nil
}

type item struct {
	Speaker struct {
		Source           string `json:"source"`
		Attribution      string `json:"attribution"`
		DiarizationLabel string `json:"diarization_label"`
		Name             string `json:"name"`
	} `json:"speaker"`
	Text      string `json:"text"`
	StartTime string `json:"start_time"`
	EndTime   string `json:"end_time"`
}

type note struct {
	ID            string   `json:"id"`
	Title         string   `json:"title"`
	Owner         *person  `json:"owner"`
	CreatedAt     string   `json:"created_at"`
	WebURL        string   `json:"web_url"`
	Attendees     []person `json:"attendees"`
	CalendarEvent *struct {
		EventTitle         string `json:"event_title"`
		ScheduledStartTime string `json:"scheduled_start_time"`
		Invitees           []struct {
			Email string `json:"email"`
		} `json:"invitees"`
	} `json:"calendar_event"`
	Transcript []item `json:"transcript"`
}

// Fetch downloads GET /notes/{id}?include=transcript. When the transcript
// is too large to inline (413), it reads the note without it and pages
// through GET /notes/{id}/transcript; Payload is then
// {"note": <note>, "transcript_pages": [<page>, ...]}.
func (c *Connector) Fetch(ctx context.Context, ref core.Ref) (*format.Transcript, error) {
	if ref.SourceID == "" {
		return nil, fmt.Errorf("%s: fetch: empty note id", Name)
	}
	path := "/notes/" + url.PathEscape(ref.SourceID)
	var n note
	resp, err := c.c.GetJSON(ctx, path, url.Values{"include": {"transcript"}}, &n)
	var payload []byte
	switch {
	case core.HasStatus(err, http.StatusRequestEntityTooLarge):
		if payload, err = c.fetchPaged(ctx, path, &n); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	default:
		payload = resp.Body
	}
	t := &format.Transcript{
		Source:    Name,
		SourceID:  ref.SourceID,
		SourceRev: ref.SourceRev,
		Title:     ref.Title,
		StartedAt: ref.StartedAt,
		URL:       n.WebURL,
		Payload:   json.RawMessage(payload),
	}
	if n.CalendarEvent != nil {
		t.Title = core.FirstNonEmpty(n.Title, n.CalendarEvent.EventTitle, t.Title)
		if s := core.ParseTime(n.CalendarEvent.ScheduledStartTime); !s.IsZero() {
			t.StartedAt = s
		}
	} else {
		t.Title = core.FirstNonEmpty(n.Title, t.Title)
	}
	if t.StartedAt.IsZero() {
		t.StartedAt = core.ParseTime(n.CreatedAt)
	}
	var ps []format.Participant
	for _, a := range n.Attendees {
		ps = append(ps, format.Participant{Name: a.Name, Email: a.Email})
	}
	if n.Owner != nil {
		ps = append(ps, format.Participant{Name: n.Owner.Name, Email: n.Owner.Email})
	}
	t.Participants = core.Participants(ps)
	t.Utterances = utterances(n.Transcript, n.Owner)
	return t, nil
}

func (c *Connector) fetchPaged(ctx context.Context, path string, n *note) ([]byte, error) {
	resp, err := c.c.GetJSON(ctx, path, nil, n)
	if err != nil {
		return nil, err
	}
	out := struct {
		Note  json.RawMessage   `json:"note"`
		Pages []json.RawMessage `json:"transcript_pages"`
	}{Note: resp.Body}
	n.Transcript = nil
	cursor := ""
	for page := 0; ; page++ {
		if page >= maxPages {
			return nil, fmt.Errorf("%s: transcript: more than %d pages", Name, maxPages)
		}
		q := url.Values{"page_size": {"100"}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var p struct {
			Transcript []item  `json:"transcript"`
			HasMore    bool    `json:"hasMore"`
			Cursor     *string `json:"cursor"`
		}
		r, err := c.c.GetJSON(ctx, path+"/transcript", q, &p)
		if err != nil {
			return nil, err
		}
		out.Pages = append(out.Pages, r.Body)
		n.Transcript = append(n.Transcript, p.Transcript...)
		if !p.HasMore || p.Cursor == nil || *p.Cursor == "" || *p.Cursor == cursor {
			break
		}
		cursor = *p.Cursor
	}
	return json.Marshal(out)
}

func utterances(items []item, owner *person) []format.Utterance {
	var base time.Time
	for _, it := range items {
		if s := core.ParseTime(it.StartTime); !s.IsZero() && (base.IsZero() || s.Before(base)) {
			base = s
		}
	}
	out := make([]format.Utterance, 0, len(items))
	for _, it := range items {
		text := strings.TrimSpace(it.Text)
		if text == "" {
			continue
		}
		u := format.Utterance{Text: text, Speaker: strings.TrimSpace(it.Speaker.Name)}
		mic := it.Speaker.Source == "microphone" || it.Speaker.Attribution == "me"
		if mic && owner != nil {
			u.Email = strings.TrimSpace(owner.Email)
			u.Speaker = core.FirstNonEmpty(u.Speaker, owner.Name, owner.Email)
		}
		if u.Speaker == "" {
			u.Speaker = core.FirstNonEmpty(it.Speaker.DiarizationLabel, "Others")
		}
		if s := core.ParseTime(it.StartTime); !s.IsZero() && !base.IsZero() {
			u.StartMS = s.Sub(base).Milliseconds()
		}
		u.EndMS = u.StartMS
		if e := core.ParseTime(it.EndTime); !e.IsZero() && !base.IsZero() {
			u.EndMS = max(u.StartMS, e.Sub(base).Milliseconds())
		}
		out = append(out, u)
	}
	core.SortUtterances(out)
	return out
}

var _ core.Connector = (*Connector)(nil)
