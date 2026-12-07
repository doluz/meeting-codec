// Package format defines the Meeting Codec container types: transcripts,
// spans, outline rows, delta rows, people and graph edges, and their
// tab-separated encodings. It is the contract between every other package.
package format

import (
	"encoding/json"
	"time"
)

// Schema is the container schema version written into meta.json and archives.
const Schema = 1

// Utterance is one turn of speech as the source gave it (verbatim text).
type Utterance struct {
	Speaker string `json:"speaker"`
	Email   string `json:"email,omitempty"`
	StartMS int64  `json:"start_ms"`
	EndMS   int64  `json:"end_ms"`
	Text    string `json:"text"`
}

// Participant is a person the source lists for a meeting, spoken or not.
type Participant struct {
	Name  string `json:"name"`
	Email string `json:"email,omitempty"`
}

// Transcript is one copy of one meeting from one source, normalized into
// utterances. Payload keeps the verbatim source bytes for the archive.
type Transcript struct {
	Source       string          `json:"source"`
	SourceID     string          `json:"source_id"`
	SourceRev    string          `json:"source_rev,omitempty"`
	Title        string          `json:"title,omitempty"`
	StartedAt    time.Time       `json:"started_at,omitzero"`
	URL          string          `json:"url,omitempty"`
	Language     string          `json:"language,omitempty"`
	Participants []Participant   `json:"participants,omitempty"`
	Utterances   []Utterance     `json:"utterances"`
	Payload      json.RawMessage `json:"payload,omitempty"`
}

// DurationMS is the end of the last utterance.
func (t *Transcript) DurationMS() int64 {
	var end int64
	for _, u := range t.Utterances {
		if u.EndMS > end {
			end = u.EndMS
		}
		if u.StartMS > end {
			end = u.StartMS
		}
	}
	return end
}

// SpanRow is one row of spans.tsv: one utterance of the current revision.
type SpanRow struct {
	Span    Span
	Speaker string // short speaker id (A, B, ...)
	Hash    string
}

// OutlineRow is one row of outline.tsv: where in the meeting a topic was.
type OutlineRow struct {
	Span     Span
	Speakers []string // short speaker ids
	Topic    string
	Keywords []string
	Hash     string
}

// Delta kinds. A delta row changes the state: it opens, closes, decides or
// reverses something. Note rows are kept in the digest but not in the state.
const (
	KindAction   = "action"   // open an action item (or update its text/owner/due)
	KindDone     = "done"     // close an action item as done
	KindDrop     = "drop"     // close an action item as dropped
	KindDecision = "decision" // record a standing decision
	KindReverse  = "reverse"  // reverse a standing decision
	KindQuestion = "question" // open a question
	KindAnswer   = "answer"   // answer (close) a question
	KindNote     = "note"     // a notable fact; not part of the state
)

// DeltaKinds lists every valid delta kind, in display order.
var DeltaKinds = []string{KindAction, KindDone, KindDrop, KindDecision, KindReverse, KindQuestion, KindAnswer, KindNote}

// ValidKind reports whether k is a known delta kind.
func ValidKind(k string) bool {
	for _, v := range DeltaKinds {
		if v == k {
			return true
		}
	}
	return false
}

// DeltaRow is one row of delta.tsv: one change a meeting made.
type DeltaRow struct {
	Kind  string
	ID    string
	Text  string
	Owner string
	Due   string
	Span  Span
	Hash  string
}

// Person is one row of people.tsv: one human, with every alias.
type Person struct {
	ID      string
	Name    string
	Emails  []string
	Aliases []string // source:label
}

// Edge is one row of graph/edges.tsv.
type Edge struct {
	Src     string
	Rel     string
	Dst     string
	Meeting string
	Span    Span
}

// IndexRow is one row of INDEX.tsv: one meeting.
type IndexRow struct {
	ID         string
	Date       string
	Title      string
	Rev        int
	DurationMS int64
	People     []string // person ids
	Sources    []string // source names
	Digest     string   // "", "ok", "stale"
}
