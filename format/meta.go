package format

import "time"

// Meta is meta.json: one meeting's sources, revision and participants.
// It holds no encode-time clock values, so a rebuild writes the same bytes.
type Meta struct {
	Schema       int           `json:"schema"`
	ID           string        `json:"id"`
	Title        string        `json:"title"`
	Date         string        `json:"date"`
	StartedAt    time.Time     `json:"started_at,omitzero"`
	DurationMS   int64         `json:"duration_ms"`
	Rev          int           `json:"rev"`
	Language     string        `json:"language,omitempty"`
	Compact      int           `json:"compact_rules"`
	Live         bool          `json:"live,omitempty"`
	Sources      []MetaSource  `json:"sources"`
	Participants []MetaSpeaker `json:"participants"`
	Digest       *MetaDigest   `json:"digest,omitempty"`
}

// MetaSource is one source copy of the meeting.
type MetaSource struct {
	Source    string `json:"source"`
	SourceID  string `json:"source_id"`
	SourceRev string `json:"source_rev,omitempty"`
	Hash      string `json:"hash"`
	Primary   bool   `json:"primary,omitempty"`
}

// MetaSpeaker maps a short speaker id to a person and the source labels.
type MetaSpeaker struct {
	Short   string   `json:"short,omitempty"` // A, B, ... (empty for listed-but-silent participants)
	Person  string   `json:"person"`          // person id
	Name    string   `json:"name"`
	Labels  []string `json:"labels"` // source:label as the source wrote it
	Email   string   `json:"email,omitempty"`
	Unnamed bool     `json:"unnamed,omitempty"` // "Speaker 2" and similar: a meeting-local label
}

// MetaDigest records the agent-written outline and delta for the meeting.
type MetaDigest struct {
	Rev     int    `json:"rev"`
	Stale   bool   `json:"stale,omitempty"`
	Outline string `json:"outline"` // "agent" or "auto"
	Deltas  int    `json:"deltas"`
}

// Archive is raw.json.zst: every verbatim copy of the meeting from every
// source, and which copy each meeting revision used. It is the lossless master.
type Archive struct {
	Schema    int           `json:"schema"`
	Meeting   string        `json:"meeting"`
	Copies    []ArchiveCopy `json:"copies"`
	Revisions []ArchiveRev  `json:"revisions"`
}

// ArchiveCopy is one verbatim copy from one source at one source revision.
type ArchiveCopy struct {
	Seq        int        `json:"seq"`
	Hash       string     `json:"hash"`
	Transcript Transcript `json:"transcript"`
}

// ArchiveRev is one meeting revision: the copy it used.
type ArchiveRev struct {
	Rev  int    `json:"rev"`
	Copy int    `json:"copy"` // ArchiveCopy.Seq
	Hash string `json:"hash"`
}
