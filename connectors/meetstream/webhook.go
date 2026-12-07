package meetstream

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/doluz/meeting-codec/connectors/internal/core"
	"github.com/doluz/meeting-codec/format"
)

// Webhook event kinds.
const (
	KindTranscript         = "transcript"          // a live transcript chunk
	KindStatus             = "status"              // a bot lifecycle change
	KindTranscriptionReady = "transcription_ready" // the post-call transcript can be fetched
	KindOther              = "other"               // anything else (media ready, participants, failures)
)

// WebhookEvent is one MeetStream webhook POST, normalized.
type WebhookEvent struct {
	Kind       string // KindTranscript, KindStatus, KindTranscriptionReady or KindOther
	BotID      string
	Event      string // the payload's bot_event, else its event ("" for transcript chunks)
	Status     string // for status events, e.g. "Recording", "Stopped", "Done"
	Time       time.Time
	Utterances []LiveUtterance
}

// LiveUtterance is one piece of live transcript.
type LiveUtterance struct {
	ID      string // stable id for dedup: from the payload, else a hash of bot+speaker+start+text
	Speaker string
	StartMS int64 // relative to the meeting start
	EndMS   int64
	Text    string
	Final   bool // false for interim results that a later chunk replaces
	// Timed is true when StartMS and EndMS come from word timings in the
	// payload. When it is false they are 0 and WebhookEvent.Time (the
	// moment the chunk was produced) is the only clock.
	Timed bool
}

// ErrNotEvent is returned by ParseListenLine for a line that holds no event
// (for example the start-up line of "meetstream listen --json").
var ErrNotEvent = errors.New("meetstream: line holds no webhook event")

// statusByEvent maps lifecycle event names (and bot_event reasons) to the
// bot status they report, for payloads that omit bot_status.
var statusByEvent = map[string]string{
	"bot.scheduled":       "Scheduled",
	"bot.joining":         "Joining",
	"bot.in_waiting_room": "InWaitingRoom",
	"bot.inmeeting":       "InMeeting",
	"bot.recording":       "Recording",
	"bot.leaving":         "Leaving",
	"bot.stopped":         "Stopped",
	"bot.kicked":          "Stopped",
	"bot.notallowed":      "NotAllowed",
	"bot.denied":          "Denied",
	"bot.failed":          "Failed",
	"bot.error":           "Error",
	"bot.uploading":       "Uploading",
	"bot.done":            "Done",
}

// readyEvents say the post-call transcript is ready.
var readyEvents = map[string]bool{"transcription.processed": true, "bot.transcriptionready": true}

type liveWord struct {
	Word           string      `json:"word"`
	PunctuatedWord string      `json:"punctuated_word"`
	Text           string      `json:"text"`
	Speaker        any         `json:"speaker"`
	Start          core.Number `json:"start"`
	End            core.Number `json:"end"`
}

type rawEvent struct {
	Event     string `json:"event"`
	BotEvent  string `json:"bot_event"`
	BotID     string `json:"bot_id"`
	BotStatus string `json:"bot_status"`
	Timestamp string `json:"timestamp"`
	Data      *struct {
		Bot struct {
			ID string `json:"id"`
		} `json:"bot"`
	} `json:"data"`

	// live transcript chunk
	SpeakerName string          `json:"speakerName"`
	Transcript  *string         `json:"transcript"`
	Utterance   string          `json:"utterance"`
	Words       []liveWord      `json:"words"`
	IsFinal     *bool           `json:"is_final"`
	EndOfTurn   *bool           `json:"end_of_turn"`
	TurnOrder   core.Number     `json:"turn_order"`
	Mode        string          `json:"transcription_mode"`
	ID          json.RawMessage `json:"id"`
	UtteranceID json.RawMessage `json:"utterance_id"`
	SegmentID   json.RawMessage `json:"segment_id"`
}

func (r *rawEvent) isChunk() bool {
	return r.Event == "" && r.BotEvent == "" && (r.Transcript != nil || r.SpeakerName != "" || len(r.Words) > 0)
}

// ParseWebhook parses one MeetStream webhook POST body: a live transcript
// chunk (sent to live_transcription_required.webhook_url) or a lifecycle
// event (sent to callback_url).
//
// Live chunks: speakerName, transcript (else utterance, else words), and
// words[].start/end in seconds when the provider sends them. A chunk is
// final in sentence and word_level modes, and in raw mode when is_final or
// end_of_turn is true. When the payload has turn_order (sentence and raw
// modes), interim and final chunks of one turn share an ID, so the final
// chunk replaces the interim ones.
func ParseWebhook(body []byte) (WebhookEvent, error) {
	body = bytes.TrimSpace(body)
	if len(body) == 0 || body[0] != '{' {
		return WebhookEvent{}, fmt.Errorf("meetstream: webhook body is not a JSON object")
	}
	var r rawEvent
	if err := json.Unmarshal(body, &r); err != nil {
		return WebhookEvent{}, fmt.Errorf("meetstream: webhook body: %w", err)
	}
	ev := WebhookEvent{BotID: r.BotID, Time: core.ParseTime(r.Timestamp)}
	if ev.BotID == "" && r.Data != nil {
		ev.BotID = r.Data.Bot.ID // participant_events.* nest the bot id
	}
	if r.isChunk() {
		ev.Kind = KindTranscript
		if u, ok := liveUtterance(&r); ok {
			ev.Utterances = []LiveUtterance{u}
		}
		return ev, nil
	}
	ev.Event = core.FirstNonEmpty(r.BotEvent, r.Event)
	switch {
	case readyEvents[r.Event] || readyEvents[r.BotEvent]:
		ev.Kind = KindTranscriptionReady
	case strings.HasPrefix(r.Event, "bot.") || strings.HasPrefix(r.BotEvent, "bot."):
		ev.Kind = KindStatus
		ev.Status = core.FirstNonEmpty(r.BotStatus, statusByEvent[r.BotEvent], statusByEvent[r.Event])
	default:
		ev.Kind = KindOther
	}
	return ev, nil
}

func liveUtterance(r *rawEvent) (LiveUtterance, bool) {
	text := ""
	if r.Transcript != nil {
		text = strings.TrimSpace(*r.Transcript)
	}
	if text == "" {
		text = strings.TrimSpace(r.Utterance)
	}
	if text == "" {
		var parts []string
		for _, w := range r.Words {
			if t := strings.TrimSpace(core.FirstNonEmpty(w.PunctuatedWord, w.Word, w.Text)); t != "" {
				parts = append(parts, t)
			}
		}
		text = strings.Join(parts, " ")
	}
	if text == "" {
		return LiveUtterance{}, false
	}
	u := LiveUtterance{Speaker: strings.TrimSpace(r.SpeakerName), Text: text, Final: final(r)}
	if u.Speaker == "" && len(r.Words) > 0 {
		if s, ok := r.Words[0].Speaker.(string); ok {
			u.Speaker = strings.TrimSpace(s)
		}
	}
	if u.Speaker == "" {
		u.Speaker = "Unknown"
	}
	if n := len(r.Words); n > 0 && r.Words[0].Start.Valid {
		u.Timed = true
		u.StartMS = core.SecondsToMS(r.Words[0].Start.V)
		u.EndMS = u.StartMS
		if r.Words[n-1].End.Valid {
			u.EndMS = max(u.StartMS, core.SecondsToMS(r.Words[n-1].End.V))
		}
	}
	u.ID = liveID(r, u)
	return u, true
}

func final(r *rawEvent) bool {
	switch strings.ToLower(r.Mode) {
	case "sentence", "word_level":
		return true
	}
	if r.IsFinal == nil && r.EndOfTurn == nil {
		return true // no interim markers: the provider sends committed text only
	}
	return (r.IsFinal != nil && *r.IsFinal) || (r.EndOfTurn != nil && *r.EndOfTurn)
}

func liveID(r *rawEvent, u LiveUtterance) string {
	for _, raw := range []json.RawMessage{r.ID, r.UtteranceID, r.SegmentID} {
		if id := rawID(raw); id != "" {
			return r.BotID + ":" + id
		}
	}
	if r.TurnOrder.Valid && !strings.EqualFold(r.Mode, "word_level") {
		return r.BotID + ":turn:" + strconv.FormatFloat(r.TurnOrder.V, 'f', -1, 64)
	}
	key := r.BotID + "\x1f" + u.Speaker + "\x1f" + strconv.FormatInt(u.StartMS, 10) + "\x1f" + u.Text
	if !u.Timed {
		key += "\x1f" + r.Timestamp // no word timings: the chunk time separates repeats
	}
	return "h" + format.HashText(key)
}

func rawID(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String()
	}
	return ""
}

// wrapperKeys hold the webhook body when a line wraps it.
var wrapperKeys = []string{"body", "payload", "data", "event", "json"}

// ParseListenLine parses one line printed by "meetstream listen --json".
// CLI v1.1.0 prints each webhook body as is; a line that wraps the body
// under body, payload, data, event or json (as an object or a JSON string)
// is unwrapped first. Lines without an event return ErrNotEvent.
func ParseListenLine(line []byte) (WebhookEvent, error) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return WebhookEvent{}, ErrNotEvent
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(line, &m); err != nil {
		return WebhookEvent{}, fmt.Errorf("meetstream: listen line: %w", err)
	}
	if looksLikeEvent(m) {
		return ParseWebhook(line)
	}
	for _, k := range wrapperKeys {
		raw := bytes.TrimSpace(m[k])
		if len(raw) == 0 {
			continue
		}
		if raw[0] == '"' {
			var s string
			if json.Unmarshal(raw, &s) != nil {
				continue
			}
			raw = bytes.TrimSpace([]byte(s))
		}
		if len(raw) == 0 || raw[0] != '{' {
			continue
		}
		var inner map[string]json.RawMessage
		if json.Unmarshal(raw, &inner) == nil && looksLikeEvent(inner) {
			return ParseWebhook(raw)
		}
	}
	return WebhookEvent{}, ErrNotEvent
}

func looksLikeEvent(m map[string]json.RawMessage) bool {
	if v, ok := m["event"]; ok && len(v) > 0 && v[0] == '"' {
		return true
	}
	for _, k := range []string{"bot_event", "bot_id", "speakerName", "transcript"} {
		if _, ok := m[k]; ok {
			return true
		}
	}
	return false
}
