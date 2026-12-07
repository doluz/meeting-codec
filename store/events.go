package store

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"time"
)

// Event types in log/events.jsonl.
const (
	EvCopy   = "copy"   // a transcript copy from a source was archived into a meeting
	EvDelete = "delete" // the source deleted its copy
	EvDigest = "digest" // the agent applied an outline and delta to meeting@rev
	EvMerge  = "merge"  // explicit identity merge: two people are one
	EvSplit  = "split"  // undo an explicit merge
	EvUtter  = "utter"  // one live utterance (stream)
	EvEnd    = "end"    // a live meeting ended
)

// Event is one line of the append-only log. EID deduplicates: an event whose
// EID is already in the log is not appended again.
type Event struct {
	EID      string          `json:"eid"`
	Type     string          `json:"type"`
	At       time.Time       `json:"at,omitzero"`
	Meeting  string          `json:"meeting,omitempty"`
	Source   string          `json:"source,omitempty"`
	SourceID string          `json:"source_id,omitempty"`
	Hash     string          `json:"hash,omitempty"`
	Data     json.RawMessage `json:"data,omitempty"`
}

// Events reads every event in log order. A torn last line (from a crash in
// the middle of an append) is ignored.
func (s *Store) Events() ([]Event, error) {
	f, err := os.Open(s.Path(EventsFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Event
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 && line[len(line)-1] == '\n' {
			var ev Event
			if json.Unmarshal(bytes.TrimSpace(line), &ev) == nil && ev.EID != "" {
				out = append(out, ev)
			}
		}
		if err != nil {
			break
		}
	}
	return out, nil
}

// EventLog is an open handle for appending with deduplication.
type EventLog struct {
	s    *Store
	seen map[string]bool
}

// OpenLog loads the event ids already in the log.
func (s *Store) OpenLog() (*EventLog, []Event, error) {
	evs, err := s.Events()
	if err != nil {
		return nil, nil, err
	}
	seen := make(map[string]bool, len(evs))
	for _, e := range evs {
		seen[e.EID] = true
	}
	return &EventLog{s: s, seen: seen}, evs, nil
}

// Seen reports whether an event id is already logged.
func (l *EventLog) Seen(eid string) bool { return l.seen[eid] }

// Append writes the events whose ids are new, in one write, then fsyncs.
// It returns the events that were actually appended.
func (l *EventLog) Append(evs ...Event) ([]Event, error) {
	var buf bytes.Buffer
	var added []Event
	for _, e := range evs {
		if e.EID == "" || l.seen[e.EID] {
			continue
		}
		b, err := json.Marshal(e)
		if err != nil {
			return nil, err
		}
		buf.Write(b)
		buf.WriteByte('\n')
		added = append(added, e)
	}
	if len(added) == 0 {
		return nil, nil
	}
	if err := l.s.tick(); err != nil {
		return nil, err
	}
	path := l.s.Path(EventsFile)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, FileMode)
	if err != nil {
		return nil, err
	}
	// Repair a torn last line so the next record starts on its own line.
	if st, err := f.Stat(); err == nil && st.Size() > 0 {
		if last := lastByte(path); last != '\n' {
			if _, err := f.Write([]byte{'\n'}); err != nil {
				f.Close()
				return nil, err
			}
		}
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	for _, e := range added {
		l.seen[e.EID] = true
	}
	return added, nil
}

func lastByte(path string) byte {
	f, err := os.Open(path)
	if err != nil {
		return '\n'
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() == 0 {
		return '\n'
	}
	b := make([]byte, 1)
	if _, err := f.ReadAt(b, st.Size()-1); err != nil {
		return '\n'
	}
	return b[0]
}
