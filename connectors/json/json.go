// Package json reads meetings from any JSON feed or folder that uses the
// codec's own transcript shape. It is the adapter for meeting bot APIs that
// have no connector of their own: a short script or service turns the
// vendor's API into this shape, and the connector reads it.
//
// # Where it reads
//
// Set exactly one of:
//   - Extra["url"]: an http(s) endpoint that returns JSON. Config.APIKey,
//     when set, is sent as "Authorization: Bearer <key>"; set
//     Extra["auth_header"] (for example "X-Api-Key") to send the bare key
//     in another header. The key can come from MEETING_CODEC_JSON_TOKEN.
//   - Extra["path"]: a .json, .jsonl or .ndjson file, or a folder; every
//     such file under the folder is read (hidden files and folders are
//     skipped).
//
// Extra["name"] renames the connector (and so Transcript.Source), for
// example "acme-bot"; the default is "json".
//
// # Input shape
//
// Each meeting is one object in the format.Transcript JSON shape:
//
//	{
//	  "source_id":  "m-123",                  // required, unique per meeting
//	  "source_rev": "2026-11-02T10:00:00Z",   // optional: changes when the transcript changes
//	  "title":      "Weekly sync",
//	  "started_at": "2026-11-02T09:00:00Z",   // RFC 3339
//	  "url":        "https://meet.example.com/abc",
//	  "language":   "en",
//	  "participants": [{"name": "Ana Lopez", "email": "ana@example.com"}],
//	  "utterances": [
//	    {"speaker": "Ana Lopez", "email": "ana@example.com",
//	     "start_ms": 0, "end_ms": 4200, "text": "Let's start."}
//	  ],
//	  "payload": {"any": "original vendor JSON, kept verbatim"},
//	  "deleted": false                        // optional: true marks a deleted meeting
//	}
//
// start_ms and end_ms are milliseconds from the start of the meeting. A
// document may hold one such object, an array of them, one object per line
// (JSONL), or a wrapper with pagination:
//
//	{"meetings": [ ...objects... ], "next": "https://feed.example.com/meetings?page=2"}
//
// "next" may be absolute or relative to the current URL; leave it out (or
// null, or "") on the last page. Without "source_rev" the connector uses a
// hash of the title and utterances, so any transcript change is seen.
// Objects without "started_at" are listed on every sync. "payload", when
// present, becomes Transcript.Payload; otherwise the whole object does.
//
// # Writing an adapter
//
// An adapter for another vendor is about 50 lines in any language: list the
// vendor's meetings, fetch each transcript, map speaker, start, end and text,
// and write the objects above. In Go:
//
//	type Out struct {
//		SourceID     string               `json:"source_id"`
//		SourceRev    string               `json:"source_rev,omitempty"`
//		Title        string               `json:"title,omitempty"`
//		StartedAt    time.Time            `json:"started_at"`
//		Participants []format.Participant `json:"participants,omitempty"`
//		Utterances   []format.Utterance   `json:"utterances"`
//		Payload      json.RawMessage      `json:"payload,omitempty"`
//	}
//
//	func main() {
//		enc := json.NewEncoder(os.Stdout)        // one object per line: JSONL
//		for _, m := range vendorListMeetings() { // follow the vendor's pagination
//			raw, segs := vendorTranscript(m.ID)  // raw = the vendor's JSON bytes
//			out := Out{SourceID: m.ID, SourceRev: m.UpdatedAt, Title: m.Title,
//				StartedAt: m.Start, Payload: raw}
//			for _, s := range segs {
//				out.Utterances = append(out.Utterances, format.Utterance{
//					Speaker: s.Speaker, StartMS: int64(s.Start * 1000),
//					EndMS: int64(s.End * 1000), Text: s.Text})
//			}
//			enc.Encode(out)
//		}
//	}
//
// Run it to a file (adapter > meetings.jsonl) and read the file with
// Extra["path"], or serve the same objects over HTTP and use Extra["url"].
package json

import (
	"bytes"
	"context"
	stdjson "encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/doluz/meeting-codec/connectors/internal/core"
	"github.com/doluz/meeting-codec/format"
)

// DefaultName is the connector name unless Extra["name"] sets another.
const DefaultName = "json"

const maxPages = 100000

// Connector reads a JSON feed or folder.
type Connector struct {
	name string
	url  string
	path string
	c    *core.Client

	mu    sync.Mutex
	cache map[string]entry // from the last load, by source_id
}

// New returns a JSON connector. Extra["url"] or Extra["path"] is required.
func New(cfg core.Config) (*Connector, error) {
	c := &Connector{
		name: cfg.Get("name", DefaultName),
		url:  cfg.Get("url", cfg.BaseURL),
		path: cfg.Get("path", ""),
	}
	switch {
	case c.url != "" && c.path != "":
		return nil, fmt.Errorf("%s: set Extra url or path, not both", c.name)
	case c.url != "":
		u, err := url.Parse(c.url)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("%s: url %q must be an http(s) URL", c.name, c.url)
		}
		cfg.BaseURL = ""
		c.c = core.NewClient(c.name, cfg, "")
		c.c.AuthOrigin = core.Origin(c.url)
		if key := strings.TrimSpace(cfg.APIKey); key != "" {
			if h := cfg.Get("auth_header", "Authorization"); strings.EqualFold(h, "Authorization") {
				c.c.Header.Set("Authorization", "Bearer "+key)
			} else {
				c.c.Header.Set(h, key)
			}
		}
	case c.path == "":
		return nil, fmt.Errorf("%s: set Extra url (a JSON endpoint) or path (a .json/.jsonl file or folder)", c.name)
	}
	return c, nil
}

// Name returns Extra["name"], or "json".
func (c *Connector) Name() string { return c.name }

// entry is one meeting object as read.
type entry struct {
	format.Transcript
	Deleted bool `json:"deleted"`
	raw     []byte
}

// List reads the whole feed or folder and returns its meetings.
func (c *Connector) List(ctx context.Context, since time.Time) ([]core.Ref, error) {
	entries, err := c.load(ctx)
	if err != nil {
		return nil, err
	}
	refs := make([]core.Ref, 0, len(entries))
	for _, e := range entries {
		if !e.StartedAt.IsZero() && !core.After(e.StartedAt, since) {
			continue
		}
		rev := e.SourceRev
		if rev == "" {
			rev = core.HashRev(struct {
				Title      string
				Utterances []format.Utterance
			}{e.Title, e.Utterances})
		}
		refs = append(refs, core.Ref{SourceID: e.SourceID, Title: e.Title, StartedAt: e.StartedAt, SourceRev: rev, Deleted: e.Deleted})
	}
	core.SortNewestFirst(refs)
	return refs, nil
}

// Fetch returns the meeting from the last List, reading the input again
// when it is not there.
func (c *Connector) Fetch(ctx context.Context, ref core.Ref) (*format.Transcript, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", c.name, err)
	}
	c.mu.Lock()
	e, ok := c.cache[ref.SourceID]
	c.mu.Unlock()
	if !ok {
		if _, err := c.load(ctx); err != nil {
			return nil, err
		}
		c.mu.Lock()
		e, ok = c.cache[ref.SourceID]
		c.mu.Unlock()
	}
	if !ok {
		return nil, fmt.Errorf("%s: meeting %q not found", c.name, ref.SourceID)
	}
	if e.Deleted {
		return nil, fmt.Errorf("%s: meeting %q is marked deleted", c.name, ref.SourceID)
	}
	t := e.Transcript
	t.Source, t.SourceID, t.SourceRev = c.name, ref.SourceID, ref.SourceRev
	if len(bytes.TrimSpace(t.Payload)) == 0 || string(bytes.TrimSpace(t.Payload)) == "null" {
		t.Payload = stdjson.RawMessage(e.raw)
	}
	t.Utterances = append([]format.Utterance(nil), t.Utterances...)
	for i := range t.Utterances {
		t.Utterances[i].EndMS = max(t.Utterances[i].EndMS, t.Utterances[i].StartMS)
	}
	if t.Utterances == nil {
		t.Utterances = []format.Utterance{}
	}
	core.SortUtterances(t.Utterances)
	return &t, nil
}

func (c *Connector) load(ctx context.Context) ([]entry, error) {
	var (
		entries []entry
		err     error
	)
	if c.url != "" {
		entries, err = c.loadURL(ctx)
	} else {
		entries, err = c.loadPath(ctx)
	}
	if err != nil {
		return nil, err
	}
	byID := make(map[string]entry, len(entries))
	var order []string
	for _, e := range entries {
		if _, dup := byID[e.SourceID]; !dup {
			order = append(order, e.SourceID)
		}
		byID[e.SourceID] = e // a later copy wins
	}
	out := make([]entry, 0, len(order))
	for _, id := range order {
		out = append(out, byID[id])
	}
	c.mu.Lock()
	c.cache = byID
	c.mu.Unlock()
	return out, nil
}

func (c *Connector) loadURL(ctx context.Context) ([]entry, error) {
	var out []entry
	next := c.url
	seen := map[string]bool{}
	for page := 0; next != ""; page++ {
		if page >= maxPages {
			return nil, fmt.Errorf("%s: more than %d pages", c.name, maxPages)
		}
		if seen[next] {
			return nil, fmt.Errorf("%s: page %s repeats", c.name, next)
		}
		seen[next] = true
		resp, err := c.c.Do(ctx, core.Request{Path: next})
		if err != nil {
			return nil, err
		}
		es, nextRef, err := parse(resp.Body, next)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", c.name, err)
		}
		out = append(out, es...)
		if nextRef == "" {
			break
		}
		base, _ := url.Parse(next)
		ref, err := url.Parse(nextRef)
		if err != nil {
			return nil, fmt.Errorf("%s: bad next link %q: %w", c.name, nextRef, err)
		}
		resolved := base.ResolveReference(ref).String()
		if core.Origin(resolved) != core.Origin(c.url) {
			return nil, fmt.Errorf("%s: next link %q leaves %s; refusing to follow it", c.name, core.Origin(resolved), core.Origin(c.url))
		}
		next = resolved
	}
	return out, nil
}

func (c *Connector) loadPath(ctx context.Context) ([]entry, error) {
	st, err := os.Stat(c.path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", c.name, err)
	}
	var files []string
	if !st.IsDir() {
		files = []string{c.path}
	} else {
		err = filepath.WalkDir(c.path, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if p != c.path && strings.HasPrefix(d.Name(), ".") {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			switch strings.ToLower(filepath.Ext(p)) {
			case ".json", ".jsonl", ".ndjson":
				if !d.IsDir() {
					files = append(files, p)
				}
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("%s: %w", c.name, err)
		}
		sort.Strings(files)
	}
	var out []entry
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("%s: %w", c.name, err)
		}
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", c.name, err)
		}
		es, next, err := parse(data, f)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", c.name, err)
		}
		if next != "" {
			return nil, fmt.Errorf("%s: %s: \"next\" links work only with Extra url", c.name, f)
		}
		out = append(out, es...)
	}
	return out, nil
}

// parse reads one document: an object, an array of objects, JSONL, or a
// {"meetings": [...], "next": "..."} wrapper. where names it in errors.
func parse(data []byte, where string) ([]entry, string, error) {
	dec := stdjson.NewDecoder(bytes.NewReader(data))
	var values []stdjson.RawMessage
	for {
		var v stdjson.RawMessage
		err := dec.Decode(&v)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, "", fmt.Errorf("%s: value %d: %w", where, len(values)+1, err)
		}
		values = append(values, v)
	}
	var items []stdjson.RawMessage
	next := ""
	if len(values) == 1 {
		v := bytes.TrimSpace(values[0])
		switch {
		case len(v) > 0 && v[0] == '[':
			if err := stdjson.Unmarshal(v, &items); err != nil {
				return nil, "", fmt.Errorf("%s: %w", where, err)
			}
		case len(v) > 0 && v[0] == '{':
			var w struct {
				Meetings *[]stdjson.RawMessage `json:"meetings"`
				Next     *string               `json:"next"`
			}
			if err := stdjson.Unmarshal(v, &w); err != nil {
				return nil, "", fmt.Errorf("%s: %w", where, err)
			}
			if w.Meetings != nil {
				items = *w.Meetings
				if w.Next != nil {
					next = strings.TrimSpace(*w.Next)
				}
			} else {
				items = values
			}
		default:
			return nil, "", fmt.Errorf("%s: want a JSON object or array", where)
		}
	} else {
		items = values
	}
	out := make([]entry, 0, len(items))
	for i, raw := range items {
		var e entry
		if err := stdjson.Unmarshal(raw, &e); err != nil {
			return nil, "", fmt.Errorf("%s: meeting %d: %w", where, i+1, err)
		}
		e.SourceID = strings.TrimSpace(e.SourceID)
		if e.SourceID == "" {
			return nil, "", fmt.Errorf("%s: meeting %d has no source_id", where, i+1)
		}
		e.raw = append([]byte(nil), bytes.TrimSpace(raw)...)
		out = append(out, e)
	}
	return out, next, nil
}

var _ core.Connector = (*Connector)(nil)
