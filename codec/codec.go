// Package codec is the Meeting Codec engine: it encodes transcripts into the
// container (archive, compact transcript, spans, outline, delta, keyframe,
// graph, seek index) and answers seek, state and show over it.
package codec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"time"

	"github.com/doluz/meeting-codec/format"
	"github.com/doluz/meeting-codec/store"
)

// Version is the engine version, set by the build.
var Version = "dev"

// Codec is an open memory folder.
type Codec struct {
	Store *store.Store
	// Now returns the current time (tests replace it).
	Now func() time.Time
	// Progress receives one-line progress messages (nil = silent).
	Progress io.Writer
}

// Open opens (creating if needed) the memory folder at root ("" = default).
func Open(root string) (*Codec, error) {
	s, err := store.Open(root)
	if err != nil {
		return nil, err
	}
	return &Codec{Store: s, Now: time.Now}, nil
}

func (c *Codec) logf(format string, args ...any) {
	if c.Progress != nil {
		fmt.Fprintf(c.Progress, format+"\n", args...)
	}
}

// journal lists meetings whose derived files may be out of date after a
// crash. It is written before any change and removed after the run finishes.
type journal struct {
	Meetings []string `json:"meetings"`
	Global   bool     `json:"global"`
}

func (c *Codec) readJournal() (*journal, error) {
	data, err := c.Store.ReadFile(store.JournalFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var j journal
	if err := json.Unmarshal(data, &j); err != nil {
		// A torn journal means a crash while writing it: rebuild everything.
		return &journal{Global: true}, nil
	}
	return &j, nil
}

func (c *Codec) writeJournal(set map[string]bool, global bool) error {
	j := journal{Global: global}
	for m := range set {
		j.Meetings = append(j.Meetings, m)
	}
	sort.Strings(j.Meetings)
	data, _ := json.Marshal(j)
	return c.Store.WriteFile(store.JournalFile, data)
}

// session is one locked run of changes.
type session struct {
	c        *Codec
	log      *store.EventLog
	events   []store.Event
	dirty    map[string]bool // meetings whose derived files must be rewritten
	removed  map[string]bool // meetings deleted in this run
	global   bool            // rewrite every derived file (rebuild)
	sourceOf map[string]string
	unlock   func()
}

// begin takes the lock and completes any run a crash interrupted.
func (c *Codec) begin(ctx context.Context, wait bool) (*session, error) {
	unlock, err := c.Store.Lock(ctx, wait)
	if err != nil {
		return nil, err
	}
	s := &session{c: c, dirty: map[string]bool{}, removed: map[string]bool{}, unlock: unlock}
	lg, evs, err := c.Store.OpenLog()
	if err != nil {
		unlock()
		return nil, err
	}
	s.log, s.events = lg, evs
	s.sourceOf = sourceMap(evs)
	j, err := c.readJournal()
	if err != nil {
		unlock()
		return nil, err
	}
	if j != nil {
		c.logf("completing an interrupted run (%d meetings)", len(j.Meetings))
		for _, m := range j.Meetings {
			s.dirty[m] = true
		}
		s.global = s.global || j.Global
	}
	return s, nil
}

// sourceMap maps source:source_id to the meeting that holds it.
func sourceMap(evs []store.Event) map[string]string {
	m := map[string]string{}
	for _, e := range evs {
		k := e.Source + ":" + e.SourceID
		switch e.Type {
		case store.EvCopy:
			m[k] = e.Meeting
		case store.EvDelete:
			delete(m, k)
		}
	}
	return m
}

// touch marks a meeting dirty and records it in the journal before any write.
func (s *session) touch(meeting string) error {
	if s.dirty[meeting] {
		return nil
	}
	s.dirty[meeting] = true
	return s.c.writeJournal(s.dirty, s.global)
}

// appendEvents adds events to the log and to the in-memory view.
func (s *session) appendEvents(evs ...store.Event) error {
	now := s.c.Now().UTC().Truncate(time.Second)
	for i := range evs {
		if evs[i].At.IsZero() {
			evs[i].At = now
		}
	}
	added, err := s.log.Append(evs...)
	if err != nil {
		return err
	}
	s.events = append(s.events, added...)
	for _, e := range added {
		k := e.Source + ":" + e.SourceID
		switch e.Type {
		case store.EvCopy:
			s.sourceOf[k] = e.Meeting
		case store.EvDelete:
			delete(s.sourceOf, k)
		}
	}
	return nil
}

// finish rewrites derived files for dirty meetings and the global files,
// then removes the journal and releases the lock.
func (s *session) finish() error {
	defer s.unlock()
	if err := s.c.writeJournal(s.dirty, s.global); err != nil {
		return err
	}
	if err := s.c.rederive(s); err != nil {
		return err
	}
	return s.c.Store.Remove(store.JournalFile)
}

// abort releases the lock without finishing (the journal stays for the next run).
func (s *session) abort() { s.unlock() }

// metaOf reads a meeting's meta.json.
func (c *Codec) metaOf(meeting string) (*format.Meta, error) {
	data, err := c.Store.ReadFile(meeting + "/" + store.MetaFile)
	if err != nil {
		return nil, err
	}
	var m format.Meta
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("%s/meta.json: %w", meeting, err)
	}
	return &m, nil
}
