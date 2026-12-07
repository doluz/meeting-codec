package codec

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/doluz/meeting-codec/format"
	"github.com/doluz/meeting-codec/redact"
	"github.com/doluz/meeting-codec/store"
)

// LiveEvent is one event of a live call. A stream is a "start" event, then
// "utterance" events (in any order, duplicates allowed), then "end".
type LiveEvent struct {
	Type      string    `json:"type"` // start, utterance, end
	Source    string    `json:"source,omitempty"`
	SourceID  string    `json:"source_id,omitempty"`
	Title     string    `json:"title,omitempty"`
	StartedAt time.Time `json:"started_at,omitzero"`
	URL       string    `json:"url,omitempty"`
	ID        string    `json:"id,omitempty"` // utterance id; a later event with the same id replaces it
	Speaker   string    `json:"speaker,omitempty"`
	StartMS   int64     `json:"start_ms,omitempty"`
	EndMS     int64     `json:"end_ms,omitempty"`
	Text      string    `json:"text,omitempty"`
	Partial   bool      `json:"partial,omitempty"` // an interim result that a final one replaces
}

func (e LiveEvent) eid() string {
	switch e.Type {
	case "utterance":
		p := "f"
		if e.Partial {
			p = "p"
		}
		return "u:" + e.ID + ":" + p + ":" + format.HashText(fmt.Sprintf("%s\t%d\t%d\t%s", e.Speaker, e.StartMS, e.EndMS, e.Text))
	default:
		return e.Type
	}
}

const liveDir = "log/live"

// Stream encodes one live call as it happens. Every event is appended to the
// call's live log first; Flush rebuilds the meeting from the whole live log,
// so a live run and a batch replay of the same events give the same files (T9).
type Stream struct {
	c       *Codec
	start   LiveEvent
	key     string
	path    string
	meeting string
	seen    map[string]bool
	events  []LiveEvent
	ended   bool
}

func liveFile(key string) string {
	return filepath.Join(liveDir, Slug(strings.ReplaceAll(key, ":", "-"))+".jsonl")
}

// OpenStream starts (or resumes) the live encoding of one call.
func (c *Codec) OpenStream(ctx context.Context, start LiveEvent) (*Stream, error) {
	if start.Source == "" || start.SourceID == "" {
		return nil, fmt.Errorf("stream: start event needs source and source_id")
	}
	start.Type = "start"
	start.Title, _ = redact.Text(start.Title)
	st := &Stream{c: c, start: start, key: start.Source + ":" + start.SourceID, seen: map[string]bool{}}
	st.path = c.Store.Path(liveFile(st.key))
	// Resume: load events already logged for this call.
	if data, err := os.ReadFile(st.path); err == nil {
		sc := bufio.NewScanner(bytes.NewReader(data))
		sc.Buffer(make([]byte, 1<<16), 1<<24)
		for sc.Scan() {
			var e LiveEvent
			if json.Unmarshal(sc.Bytes(), &e) == nil {
				st.seen[e.eid()] = true
				switch e.Type {
				case "start":
					st.start = e
				case "utterance":
					st.events = append(st.events, e)
				}
			}
		}
	}
	if err := st.append([]LiveEvent{start}); err != nil {
		return nil, err
	}
	return st, nil
}

// Meeting returns the meeting id once the first flush assigned it.
func (st *Stream) Meeting() string { return st.meeting }

func (st *Stream) append(evs []LiveEvent) error {
	var buf bytes.Buffer
	for _, e := range evs {
		id := e.eid()
		if st.seen[id] {
			continue
		}
		st.seen[id] = true
		b, _ := json.Marshal(e)
		buf.Write(b)
		buf.WriteByte('\n')
		if e.Type == "utterance" {
			st.events = append(st.events, e)
		}
	}
	if buf.Len() == 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(st.path), store.DirMode); err != nil {
		return err
	}
	f, err := os.OpenFile(st.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, store.FileMode)
	if err != nil {
		return err
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Add logs utterance events (duplicates are dropped). Secrets are redacted
// before the event reaches the disk.
func (st *Stream) Add(evs ...LiveEvent) error {
	for i := range evs {
		evs[i].Type = "utterance"
		if evs[i].ID == "" {
			evs[i].ID = format.HashText(fmt.Sprintf("%s\t%d\t%s", evs[i].Speaker, evs[i].StartMS, evs[i].Text))
		}
		evs[i].Text, _ = redact.Text(evs[i].Text)
		evs[i].Title, _ = redact.Text(evs[i].Title)
	}
	return st.append(evs)
}

// reduce turns the logged events into utterances, deterministically: per id
// a final result beats a partial one, then the longer text, then the
// greater text; utterances sort by start time, then id.
func reduceLive(evs []LiveEvent) []format.Utterance {
	best := map[string]LiveEvent{}
	for _, e := range evs {
		b, ok := best[e.ID]
		if !ok || better2(e, b) {
			best[e.ID] = e
		}
	}
	ids := make([]string, 0, len(best))
	for id := range best {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := best[ids[i]], best[ids[j]]
		if a.StartMS != b.StartMS {
			return a.StartMS < b.StartMS
		}
		return ids[i] < ids[j]
	})
	var out []format.Utterance
	for _, id := range ids {
		e := best[id]
		out = append(out, format.Utterance{Speaker: e.Speaker, StartMS: e.StartMS, EndMS: e.EndMS, Text: e.Text})
	}
	return out
}

func better2(a, b LiveEvent) bool {
	if a.Partial != b.Partial {
		return !a.Partial
	}
	if len(a.Text) != len(b.Text) {
		return len(a.Text) > len(b.Text)
	}
	if a.Text != b.Text {
		return a.Text > b.Text
	}
	if a.EndMS != b.EndMS {
		return a.EndMS > b.EndMS
	}
	return a.Speaker > b.Speaker
}

// Flush rebuilds the live meeting from every event so far and makes it
// seekable. It is cheap enough to call every second.
func (st *Stream) Flush(ctx context.Context) error {
	t := &format.Transcript{
		Source: st.start.Source, SourceID: st.start.SourceID, SourceRev: "live",
		Title: st.start.Title, StartedAt: st.start.StartedAt, URL: st.start.URL,
		Utterances: reduceLive(st.events),
	}
	if len(t.Utterances) == 0 {
		return nil
	}
	s, err := st.c.begin(ctx, true)
	if err != nil {
		return err
	}
	m, err := st.c.ingestLive(s, t)
	if err != nil {
		s.abort()
		return err
	}
	st.meeting = m
	return s.finish()
}

// End marks the call finished and writes the final files.
func (st *Stream) End(ctx context.Context) error {
	if err := st.append([]LiveEvent{{Type: "end"}}); err != nil {
		return err
	}
	// A finished call's live log moves out of the active folder, so the
	// meeting is no longer marked live.
	done := st.c.Store.Path(liveDir, "done", filepath.Base(st.path))
	if err := os.MkdirAll(filepath.Dir(done), store.DirMode); err != nil {
		return err
	}
	if err := os.Rename(st.path, done); err != nil {
		return err
	}
	st.ended = true
	return st.Flush(ctx)
}

// ingestLive stores the live copy of a call, replacing the previous live copy
// in place so a call in progress stays one revision.
func (c *Codec) ingestLive(s *session, t *format.Transcript) (string, error) {
	prepare(t)
	hash := format.HashUtterances(t.Utterances)
	key := t.Source + ":" + t.SourceID
	meeting := s.sourceOf[key]
	var a *format.Archive
	if meeting != "" {
		a, _ = c.Store.ReadArchive(meeting)
	} else {
		meeting = c.newMeetingID(s, t)
	}
	if a == nil {
		a = &format.Archive{Schema: format.Schema, Meeting: meeting}
	}
	if err := s.touch(meeting); err != nil {
		return "", err
	}
	if err := s.appendEvents(store.Event{EID: "copy:" + key + ":live", Type: store.EvCopy, Meeting: meeting, Source: t.Source, SourceID: t.SourceID, Hash: "live"}); err != nil {
		return "", err
	}
	cp := latestCopy(a, key)
	if cp != nil && cp.Transcript.SourceRev == "live" {
		if cp.Hash == hash {
			return meeting, nil
		}
		cp.Transcript, cp.Hash = *t, hash
		for i := range a.Revisions {
			if a.Revisions[i].Copy == cp.Seq {
				a.Revisions[i].Hash = hash
			}
		}
		choosePrimary(a)
	} else {
		addCopy(a, *t, hash)
	}
	return meeting, c.Store.WriteArchive(a)
}

// liveNow lists meetings being streamed now (live log present, not ended).
func (c *Codec) liveNow(sourceOf map[string]string) map[string]bool {
	out := map[string]bool{}
	entries, err := os.ReadDir(c.Store.Path(liveDir))
	if err != nil {
		return out
	}
	active := map[string]bool{}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
			active[filepath.Join(liveDir, e.Name())] = true
		}
	}
	for key, meeting := range sourceOf {
		if active[liveFile(key)] {
			out[meeting] = true
		}
	}
	return out
}
