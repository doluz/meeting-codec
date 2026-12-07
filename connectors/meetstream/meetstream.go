// Package meetstream lists MeetStream meeting bots, fetches their post-call
// transcripts, and parses MeetStream webhooks for live streaming.
//
// Docs used (December 2026):
//   - https://docs.meetstream.ai/api-reference/api-endpoints/bot-endpoints/list-bots.md
//     (GET /bots: limit <= 50, cursor = nextCursor, from = YYYY-MM-DD)
//   - https://docs.meetstream.ai/openapi.json (bot details, get_participants,
//     GET /transcript/{id}/get_transcript and GET /bots/{id}/get_transcript:
//     200 participant-keyed or segment-list array, 202 not ready, 409 none, 422 failed)
//   - https://docs.meetstream.ai/guides/transcription-recordings/live-transcription.md
//     (live transcript webhook bodies)
//
// Shapes were checked against the local mock of meetstream CLI v1.1.0
// ("meetstream mock"); the captured bodies are in testdata/. The list item
// keys are not documented (the schema is "map from string to any"), so List
// reads both the snake_case keys the mock sends and the PascalCase keys that
// GET /bots/{id}/detail uses.
//
// Extra settings:
//   - page_size: bots per list page (default and maximum 50)
//   - list_from_filter: "false" to stop sending the from=YYYY-MM-DD filter
//     (it is sent as since minus one day, because it filters by date only)
package meetstream

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/doluz/meeting-codec/connectors/internal/core"
	"github.com/doluz/meeting-codec/format"
)

// Name is the connector name.
const Name = "meetstream"

// DefaultBaseURL is the production API root.
const DefaultBaseURL = "https://api.meetstream.ai/api/v1"

// EnvBaseURL overrides the API root when Config.BaseURL is empty, for
// example http://127.0.0.1:4010 for "meetstream mock".
const EnvBaseURL = "MEETSTREAM_API_URL"

const maxPages = 100000

// Connector reads one MeetStream workspace.
type Connector struct {
	c          *core.Client
	pageSize   int
	fromFilter bool
}

// New returns a MeetStream connector. cfg.APIKey is the workspace API key.
func New(cfg core.Config) (*Connector, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, fmt.Errorf("%s: API key required (set MEETSTREAM_API_KEY)", Name)
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = os.Getenv(EnvBaseURL)
	}
	if cfg.BaseURL != "" {
		cfg.BaseURL = normalizeBase(cfg.BaseURL)
	}
	cl := core.NewClient(Name, cfg, DefaultBaseURL)
	cl.Header.Set("Authorization", "Token "+strings.TrimSpace(cfg.APIKey))
	return &Connector{
		c:          cl,
		pageSize:   cfg.PageSize(50, 50),
		fromFilter: cfg.Get("list_from_filter", "true") != "false",
	}, nil
}

// normalizeBase adds /api/v1 to a bare host URL such as http://127.0.0.1:4010.
func normalizeBase(base string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	u, err := url.Parse(base)
	if err == nil && u.Host != "" && (u.Path == "" || u.Path == "/") {
		return base + "/api/v1"
	}
	return base
}

// Name returns "meetstream".
func (c *Connector) Name() string { return Name }

type listPage struct {
	Bots        []map[string]any `json:"bots"`
	HasNextPage bool             `json:"hasNextPage"`
	NextCursor  *string          `json:"nextCursor"`
}

type detailBody struct {
	BotDetails map[string]any `json:"bot_details"`
}

// bot is what List knows about one bot.
type bot struct {
	id, status, transcriptID, transcriptStatus, title, link string
	started                                                 time.Time
	deleted                                                 bool
}

func botFrom(m map[string]any) bot {
	b := bot{
		id:               str(m, "bot_id", "BotID", "id"),
		status:           str(m, "status", "Status"),
		transcriptID:     str(m, "transcript_id", "TranscriptID", "TranscriptId"),
		transcriptStatus: str(m, "transcript_status", "TranscriptStatus"),
		title:            title(m),
		link:             str(m, "meeting_link", "MeetingLink", "meeting_url", "MeetingURL"),
		started:          core.ParseTime(str(m, "start_time", "StartTime", "started_at", "created_at", "CreatedAt")),
		deleted:          boolean(m, "deleted", "is_deleted", "Deleted", "IsDeleted"),
	}
	if strings.EqualFold(b.status, "deleted") {
		b.deleted = true
	}
	return b
}

// merge fills b from a detail record (detail wins for transcript state).
func (b *bot) merge(d bot) {
	b.transcriptID = core.FirstNonEmpty(d.transcriptID, b.transcriptID)
	b.transcriptStatus = core.FirstNonEmpty(d.transcriptStatus, b.transcriptStatus)
	b.status = core.FirstNonEmpty(d.status, b.status)
	b.title = core.FirstNonEmpty(b.title, d.title)
	b.link = core.FirstNonEmpty(b.link, d.link)
	if !d.started.IsZero() {
		b.started = d.started
	}
	b.deleted = b.deleted || d.deleted
}

func title(m map[string]any) string {
	t := str(m, "meeting_title", "MeetingTitle", "title", "Title")
	if t == "" {
		if ca, ok := m["custom_attributes"].(map[string]any); ok {
			t = str(ca, "meeting_title", "title")
		}
	}
	return core.FirstNonEmpty(t, str(m, "bot_name", "BotName", "BotUsername"))
}

// List returns bots that have (or will never get more than) a transcript.
// A bot without a transcript id is skipped until it is Done. A bot whose
// detail answers 404, or that carries a deleted flag, is returned with
// Deleted set.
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
		if c.fromFilter && !since.IsZero() {
			q.Set("from", since.UTC().AddDate(0, 0, -1).Format("2006-01-02"))
		}
		var p listPage
		if _, err := c.c.GetJSON(ctx, "/bots", q, &p); err != nil {
			return nil, err
		}
		for _, m := range p.Bots {
			ref, ok, err := c.ref(ctx, botFrom(m), since)
			if err != nil {
				return nil, err
			}
			if ok {
				refs = append(refs, ref)
			}
		}
		if !p.HasNextPage || p.NextCursor == nil || *p.NextCursor == "" {
			break
		}
		cursor = *p.NextCursor
		if seen[cursor] {
			return nil, fmt.Errorf("%s: list: cursor %q repeats", Name, cursor)
		}
		seen[cursor] = true
	}
	core.SortNewestFirst(refs)
	return refs, nil
}

func (c *Connector) ref(ctx context.Context, b bot, since time.Time) (core.Ref, bool, error) {
	if b.id == "" {
		return core.Ref{}, false, nil
	}
	if !b.deleted && b.transcriptID == "" {
		d, err := c.detail(ctx, b.id)
		switch {
		case core.HasStatus(err, http.StatusNotFound):
			b.deleted = true
		case err != nil:
			return core.Ref{}, false, err
		default:
			b.merge(d)
		}
	}
	if !core.After(b.started, since) {
		return core.Ref{}, false, nil
	}
	ref := core.Ref{SourceID: b.id, Title: b.title, StartedAt: b.started, Deleted: b.deleted}
	if b.deleted {
		return ref, true, nil
	}
	if b.transcriptID == "" && !done(b.status) {
		return core.Ref{}, false, nil // still running: no transcript yet
	}
	ref.SourceRev = b.transcriptID + "@" + phase(b.transcriptStatus, b.status)
	return ref, true, nil
}

func (c *Connector) detail(ctx context.Context, id string) (bot, error) {
	var d detailBody
	if _, err := c.c.GetJSON(ctx, "/bots/"+url.PathEscape(id)+"/detail", nil, &d); err != nil {
		return bot{}, err
	}
	if d.BotDetails == nil {
		return bot{}, fmt.Errorf("%s: bot %s: detail has no bot_details", Name, id)
	}
	return botFrom(d.BotDetails), nil
}

func done(status string) bool {
	switch strings.ToLower(status) {
	case "done", "mediaexpired":
		return true
	}
	return false
}

// phase is the transcript state part of SourceRev. It moves from
// processing to ready (or failed) once, so a finished bot keeps its rev.
func phase(transcriptStatus, botStatus string) string {
	switch strings.ToLower(transcriptStatus) {
	case "success", "completed", "complete", "done":
		return "ready"
	case "failed", "error":
		return "failed"
	case "":
	default:
		return "processing"
	}
	if done(botStatus) {
		return "ready"
	}
	return "processing"
}

// Fetch downloads the transcript named by ref.SourceRev (or the bot's first
// transcript when the rev has no transcript id). 202 is ErrNotReady; 409 and
// 422 are ErrFailed. Participants come from get_participants when it answers.
func (c *Connector) Fetch(ctx context.Context, ref core.Ref) (*format.Transcript, error) {
	if ref.SourceID == "" {
		return nil, fmt.Errorf("%s: fetch: empty bot id", Name)
	}
	tid, _, _ := strings.Cut(ref.SourceRev, "@")
	d, derr := c.detail(ctx, ref.SourceID)
	if derr != nil && ctx.Err() != nil {
		return nil, derr
	}
	if tid == "" && derr == nil {
		tid = d.transcriptID
	}
	path := "/bots/" + url.PathEscape(ref.SourceID) + "/get_transcript"
	if tid != "" {
		path = "/transcript/" + url.PathEscape(tid) + "/get_transcript"
	}
	resp, err := c.c.Do(ctx, core.Request{Path: path})
	if err != nil {
		// 422: the run failed. 409: no transcript will exist. 404 on the
		// by-bot path: the bot has no post-call transcript (streaming-only
		// or no provider).
		if core.HasStatus(err, http.StatusUnprocessableEntity) || core.HasStatus(err, http.StatusConflict) ||
			(tid == "" && core.HasStatus(err, http.StatusNotFound)) {
			return nil, fmt.Errorf("%s: bot %s: %w: %s", Name, ref.SourceID, core.ErrFailed, message(resp))
		}
		return nil, err
	}
	if resp.Status == http.StatusAccepted {
		return nil, fmt.Errorf("%s: bot %s: %w: %s", Name, ref.SourceID, core.ErrNotReady, message(resp))
	}
	us, lang, t0, err := ParseTranscript(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("%s: bot %s: %w", Name, ref.SourceID, err)
	}
	t := &format.Transcript{
		Source:     Name,
		SourceID:   ref.SourceID,
		SourceRev:  ref.SourceRev,
		Title:      ref.Title,
		StartedAt:  ref.StartedAt,
		Language:   lang,
		Utterances: us,
		Payload:    json.RawMessage(resp.Body),
	}
	if derr == nil {
		t.Title = core.FirstNonEmpty(t.Title, d.title)
		t.URL = d.link
		if t.StartedAt.IsZero() {
			t.StartedAt = d.started
		}
	}
	if t.StartedAt.IsZero() {
		t.StartedAt = t0
	}
	ps, err := c.participants(ctx, ref.SourceID)
	if err != nil && ctx.Err() != nil {
		return nil, err
	}
	t.Participants = ps // best effort: other errors leave it empty
	return t, nil
}

type participant struct {
	DisplayName string `json:"displayName"`
	FullName    string `json:"fullName"`
}

func (c *Connector) participants(ctx context.Context, id string) ([]format.Participant, error) {
	var ps []participant
	if _, err := c.c.GetJSON(ctx, "/bots/"+url.PathEscape(id)+"/get_participants", nil, &ps); err != nil {
		return nil, err
	}
	out := make([]format.Participant, 0, len(ps))
	for _, p := range ps {
		out = append(out, format.Participant{Name: core.FirstNonEmpty(p.FullName, p.DisplayName)})
	}
	return core.Participants(out), nil
}

// message returns the "message" (or "detail") field of an error body.
func message(resp *core.Response) string {
	if resp == nil {
		return ""
	}
	var m struct {
		Message string `json:"message"`
		Detail  string `json:"detail"`
		Error   string `json:"error"`
	}
	if json.Unmarshal(resp.Body, &m) == nil {
		if s := core.FirstNonEmpty(m.Message, m.Detail, m.Error); s != "" {
			return s
		}
	}
	return core.Excerpt(resp.Body, "")
}

type stamp struct {
	Relative core.Number `json:"relative"`
}

type word struct {
	Text           string      `json:"text"`
	Word           string      `json:"word"`
	PunctuatedWord string      `json:"punctuated_word"`
	StartTimestamp *stamp      `json:"start_timestamp"`
	EndTimestamp   *stamp      `json:"end_timestamp"`
	Start          core.Number `json:"start"`
	End            core.Number `json:"end"`
}

func (w word) text() string { return core.FirstNonEmpty(w.Text, w.PunctuatedWord, w.Word) }

func (w word) start() (float64, bool) {
	if w.StartTimestamp != nil && w.StartTimestamp.Relative.Valid {
		return w.StartTimestamp.Relative.V, true
	}
	return w.Start.V, w.Start.Valid
}

func (w word) end() (float64, bool) {
	if w.EndTimestamp != nil && w.EndTimestamp.Relative.Valid {
		return w.EndTimestamp.Relative.V, true
	}
	return w.End.V, w.End.Valid
}

type item struct {
	// participant-keyed form
	Participant *struct {
		Name string `json:"name"`
	} `json:"participant"`
	LanguageCode string `json:"language_code"`
	// segment-list form
	Speaker           json.RawMessage `json:"speaker"`
	Transcript        string          `json:"transcript"`
	StartTime         core.Number     `json:"start_time"`
	EndTime           core.Number     `json:"end_time"`
	AbsoluteStartTime string          `json:"absolute_start_time"`
	// both
	Words []word `json:"words"`
}

// ParseTranscript reads a get_transcript body in either documented form:
// participant-keyed ([{participant:{name}, words:[{text, start_timestamp:
// {relative}, end_timestamp:{relative}}], language_code}], where each words
// item is one utterance) or segment-list ([{speaker, transcript, start_time,
// end_time, absolute_start_time}]). Times are seconds; an utterance with no
// end time ends where the next one starts. It returns the
// utterances in time order, the first language code, and the meeting start
// implied by absolute_start_time (zero when absent).
func ParseTranscript(body []byte) ([]format.Utterance, string, time.Time, error) {
	var items []item
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, "", time.Time{}, fmt.Errorf("transcript is not a JSON array: %w", err)
	}
	var (
		us   []format.Utterance
		lang string
		t0   time.Time
	)
	for _, it := range items {
		if lang == "" {
			lang = it.LanguageCode
		}
		if it.Participant != nil {
			us = append(us, participantUtterances(it)...)
			continue
		}
		u, ok := segmentUtterance(it)
		if !ok {
			continue
		}
		if t0.IsZero() {
			if abs := core.ParseTime(it.AbsoluteStartTime); !abs.IsZero() {
				t0 = abs.Add(-time.Duration(u.StartMS) * time.Millisecond)
			}
		}
		us = append(us, u)
	}
	core.SortUtterances(us)
	// A segment without an end time ends where the next one starts.
	for i := 0; i+1 < len(us); i++ {
		if us[i].EndMS == us[i].StartMS && us[i+1].StartMS > us[i].StartMS {
			us[i].EndMS = us[i+1].StartMS
		}
	}
	if us == nil {
		us = []format.Utterance{}
	}
	return us, lang, t0, nil
}

func participantUtterances(it item) []format.Utterance {
	speaker := core.FirstNonEmpty(it.Participant.Name, "Unknown")
	ws := it.Words
	// Word-level items (single tokens) form one utterance for the entry.
	if len(ws) > 1 && allSingleTokens(ws) {
		var parts []string
		for _, w := range ws {
			if t := strings.TrimSpace(w.text()); t != "" {
				parts = append(parts, t)
			}
		}
		s, _ := ws[0].start()
		e, _ := ws[len(ws)-1].end()
		return []format.Utterance{utterance(speaker, strings.Join(parts, " "), s, e)}
	}
	var out []format.Utterance
	for _, w := range ws {
		t := strings.TrimSpace(w.text())
		if t == "" {
			continue
		}
		s, _ := w.start()
		e, ok := w.end()
		if !ok {
			e = s
		}
		out = append(out, utterance(speaker, t, s, e))
	}
	return out
}

func allSingleTokens(ws []word) bool {
	for _, w := range ws {
		if strings.ContainsAny(strings.TrimSpace(w.text()), " \t\n") {
			return false
		}
	}
	return true
}

func segmentUtterance(it item) (format.Utterance, bool) {
	text := strings.TrimSpace(it.Transcript)
	if text == "" {
		var parts []string
		for _, w := range it.Words {
			if t := strings.TrimSpace(w.text()); t != "" {
				parts = append(parts, t)
			}
		}
		text = strings.Join(parts, " ")
	}
	if text == "" {
		return format.Utterance{}, false
	}
	s := it.StartTime.V
	if !it.StartTime.Valid && len(it.Words) > 0 {
		s, _ = it.Words[0].start()
	}
	e, ok := it.EndTime.V, it.EndTime.Valid
	if !ok && len(it.Words) > 0 {
		e, ok = it.Words[len(it.Words)-1].end()
	}
	if !ok || e < s {
		e = s
	}
	return utterance(speakerName(it.Speaker), text, s, e), true
}

func utterance(speaker, text string, start, end float64) format.Utterance {
	s, e := core.SecondsToMS(start), core.SecondsToMS(end)
	if e < s {
		e = s
	}
	return format.Utterance{Speaker: speaker, StartMS: s, EndMS: e, Text: text}
}

// speakerName reads a speaker that is a name string or a numeric label.
func speakerName(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil && strings.TrimSpace(s) != "" {
		return strings.TrimSpace(s)
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil && n != "" {
		return "Speaker " + n.String()
	}
	return "Unknown"
}

// str returns the first non-empty value among keys, as a string.
func str(m map[string]any, keys ...string) string {
	for _, k := range keys {
		switch v := m[k].(type) {
		case string:
			if s := strings.TrimSpace(v); s != "" {
				return s
			}
		case float64:
			return strconv.FormatFloat(v, 'f', -1, 64)
		}
	}
	return ""
}

func boolean(m map[string]any, keys ...string) bool {
	for _, k := range keys {
		switch v := m[k].(type) {
		case bool:
			if v {
				return true
			}
		case string:
			if b, err := strconv.ParseBool(v); err == nil && b {
				return true
			}
		}
	}
	return false
}

var _ core.Connector = (*Connector)(nil)
