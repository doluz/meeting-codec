package codec

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/doluz/meeting-codec/compact"
	"github.com/doluz/meeting-codec/connectors"
	"github.com/doluz/meeting-codec/format"
	"github.com/doluz/meeting-codec/redact"
	"github.com/doluz/meeting-codec/store"
)

// Source is a connector: it lists a source's meetings and fetches one.
type Source interface {
	Name() string
	List(ctx context.Context, since time.Time) ([]connectors.Ref, error)
	Fetch(ctx context.Context, ref connectors.Ref) (*format.Transcript, error)
}

// DeleteScope says which source ids a file import expects to exist, so a
// file removed from a folder deletes its meeting on the next encode.
type DeleteScope struct {
	Source  string
	Prefix  string          // source ids under this prefix are in scope
	Present map[string]bool // source ids that still exist
}

// EncodeOptions controls one encode run.
type EncodeOptions struct {
	Source      Source
	Since       time.Time
	Transcripts []*format.Transcript
	Scope       *DeleteScope
	Wait        bool // wait for another encode to finish instead of failing
	Rebuild     bool // rewrite every derived file from the archives and the log
	Prune       bool // allow deletions even when a source lists nothing
}

// EncodeReport summarizes an encode run.
type EncodeReport struct {
	Source    string   `json:"source,omitempty"`
	Listed    int      `json:"listed"`
	Added     int      `json:"added"`
	Updated   int      `json:"updated"`
	Unchanged int      `json:"unchanged"`
	Aligned   int      `json:"aligned"`
	Deleted   int      `json:"deleted"`
	Failed    int      `json:"failed"`
	Redacted  int      `json:"redacted"`
	Meetings  []string `json:"meetings"`
	Pending   []string `json:"pending"`
	Errors    []string `json:"errors,omitempty"`
}

// Encode brings meetings in. It is idempotent: an unchanged source is skipped
// without a download, and running it twice changes nothing.
func (c *Codec) Encode(ctx context.Context, opt EncodeOptions) (*EncodeReport, error) {
	s, err := c.begin(ctx, opt.Wait)
	if err != nil {
		return nil, err
	}
	rep := &EncodeReport{}
	if opt.Rebuild {
		s.global = true
	}
	touched := map[string]bool{}
	fail := func(err error) error {
		s.abort()
		return err
	}

	if opt.Source != nil {
		rep.Source = opt.Source.Name()
		refs, err := opt.Source.List(ctx, opt.Since)
		if err != nil {
			return nil, fail(fmt.Errorf("%s: list: %w", opt.Source.Name(), err))
		}
		rep.Listed = len(refs)
		listed := map[string]bool{}
		for _, ref := range refs {
			if err := ctx.Err(); err != nil {
				return nil, fail(err)
			}
			key := opt.Source.Name() + ":" + ref.SourceID
			listed[ref.SourceID] = true
			if ref.Deleted {
				if m, err := c.deleteCopy(s, opt.Source.Name(), ref.SourceID); err != nil {
					return nil, fail(err)
				} else if m != "" {
					rep.Deleted++
					touched[m] = true
				}
				continue
			}
			if m := s.sourceOf[key]; m != "" && ref.SourceRev != "" && c.knownRev(m, opt.Source.Name(), ref.SourceID) == ref.SourceRev {
				rep.Unchanged++
				continue
			}
			t, err := opt.Source.Fetch(ctx, ref)
			if errors.Is(err, connectors.ErrNotReady) {
				c.logf("%s %s: transcript not ready yet; next encode picks it up", opt.Source.Name(), ref.SourceID)
				continue
			}
			if err != nil {
				if errors.Is(err, connectors.ErrAuth) {
					return nil, fail(err)
				}
				rep.Failed++
				rep.Errors = append(rep.Errors, fmt.Sprintf("%s: %v", ref.SourceID, err))
				continue
			}
			if t.SourceRev == "" {
				t.SourceRev = ref.SourceRev
			}
			act, m, red, err := c.ingest(s, t)
			if err != nil {
				return nil, fail(err)
			}
			rep.count(act, m, red, touched)
		}
		// Deletion by absence, inside the listed window only.
		gone := c.missingFromListing(s, opt.Source.Name(), opt.Since, listed)
		if len(gone) > 0 && len(refs) == 0 && !opt.Prune {
			rep.Errors = append(rep.Errors, fmt.Sprintf("%s listed no meetings but %d are stored; not deleting them (use --prune to confirm)", opt.Source.Name(), len(gone)))
		} else {
			for _, sid := range gone {
				if m, err := c.deleteCopy(s, opt.Source.Name(), sid); err != nil {
					return nil, fail(err)
				} else if m != "" {
					rep.Deleted++
					touched[m] = true
				}
			}
		}
	}

	for _, t := range opt.Transcripts {
		act, m, red, err := c.ingest(s, t)
		if err != nil {
			return nil, fail(err)
		}
		rep.count(act, m, red, touched)
	}
	if sc := opt.Scope; sc != nil {
		var gone []string
		for key := range s.sourceOf {
			src, sid, _ := strings.Cut(key, ":")
			if src == sc.Source && strings.HasPrefix(sid, sc.Prefix) && !sc.Present[sid] {
				gone = append(gone, sid)
			}
		}
		sort.Strings(gone)
		for _, sid := range gone {
			if m, err := c.deleteCopy(s, sc.Source, sid); err != nil {
				return nil, fail(err)
			} else if m != "" {
				rep.Deleted++
				touched[m] = true
			}
		}
	}

	if err := s.finish(); err != nil {
		return nil, err
	}
	for m := range touched {
		rep.Meetings = append(rep.Meetings, m)
	}
	sort.Strings(rep.Meetings)
	rep.Pending, _ = c.Pending()
	return rep, nil
}

func (r *EncodeReport) count(act, meeting string, redacted int, touched map[string]bool) {
	r.Redacted += redacted
	switch act {
	case "added":
		r.Added++
	case "aligned":
		r.Added++
		r.Aligned++
	case "updated":
		r.Updated++
	case "unchanged":
		r.Unchanged++
		return
	}
	touched[meeting] = true
}

// knownRev returns the stored source revision of a meeting's copy from a source.
func (c *Codec) knownRev(meeting, source, sid string) string {
	m, err := c.metaOf(meeting)
	if err != nil {
		return ""
	}
	for _, src := range m.Sources {
		if src.Source == source && src.SourceID == sid {
			return src.SourceRev
		}
	}
	return ""
}

// missingFromListing returns the source ids of stored meetings that started
// inside the listing window but were not listed.
func (c *Codec) missingFromListing(s *session, source string, since time.Time, listed map[string]bool) []string {
	var out []string
	for key, meeting := range s.sourceOf {
		src, sid, _ := strings.Cut(key, ":")
		if src != source || listed[sid] {
			continue
		}
		if !since.IsZero() {
			m, err := c.metaOf(meeting)
			if err != nil || m.StartedAt.IsZero() || m.StartedAt.Before(since) {
				continue
			}
		}
		out = append(out, sid)
	}
	sort.Strings(out)
	return out
}

// prepare redacts secrets and normalizes a transcript in place. It returns
// how many secrets were redacted.
func prepare(t *format.Transcript) int {
	n := 0
	var k int
	t.Title, k = redact.Text(strings.TrimSpace(t.Title))
	n += k
	us := t.Utterances[:0]
	for _, u := range t.Utterances {
		u.Text, k = redact.Text(strings.TrimSpace(u.Text))
		n += k
		u.Speaker = strings.TrimSpace(u.Speaker)
		if u.Text == "" {
			continue
		}
		if u.StartMS < 0 {
			u.StartMS = 0
		}
		us = append(us, u)
	}
	sort.SliceStable(us, func(i, j int) bool { return us[i].StartMS < us[j].StartMS })
	for i := range us {
		if us[i].EndMS < us[i].StartMS {
			us[i].EndMS = us[i].StartMS
		}
		if us[i].EndMS == us[i].StartMS {
			// No end time: assume speech at 150 words a minute, capped by the next start.
			est := us[i].StartMS + int64(len(strings.Fields(us[i].Text)))*400
			if i+1 < len(us) && us[i+1].StartMS > us[i].StartMS && us[i+1].StartMS < est {
				est = us[i+1].StartMS
			}
			us[i].EndMS = est
		}
	}
	t.Utterances = us
	if len(t.Payload) > 0 {
		p, k := redact.JSON(t.Payload)
		t.Payload = p
		n += k
	}
	return n
}

// ingest stores one transcript copy. It returns the action taken
// (added, aligned, updated, unchanged), the meeting id and the redaction count.
func (c *Codec) ingest(s *session, t *format.Transcript) (string, string, int, error) {
	if t.Source == "" || t.SourceID == "" {
		return "", "", 0, fmt.Errorf("transcript without source or source id")
	}
	red := prepare(t)
	if len(t.Utterances) == 0 {
		c.logf("%s %s: no speech; skipped", t.Source, t.SourceID)
		return "unchanged", "", red, nil
	}
	hash := format.HashUtterances(t.Utterances)
	key := t.Source + ":" + t.SourceID
	act := "updated"
	meeting := s.sourceOf[key]
	var a *format.Archive
	if meeting != "" {
		var err error
		a, err = c.Store.ReadArchive(meeting)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", "", red, err
		}
		if a != nil {
			if cp := latestCopy(a, key); cp != nil && cp.Hash == hash {
				return "unchanged", meeting, red, nil
			}
		}
	} else {
		meeting = c.alignTo(s, t)
		act = "added"
		if meeting != "" {
			act = "aligned"
			a, _ = c.Store.ReadArchive(meeting)
		} else {
			meeting = c.newMeetingID(s, t)
		}
	}
	if a == nil {
		a = &format.Archive{Schema: format.Schema, Meeting: meeting}
	}
	if err := s.touch(meeting); err != nil {
		return "", "", red, err
	}
	gen := 0
	for _, e := range s.events {
		if e.Type == store.EvDelete && e.Source == t.Source && e.SourceID == t.SourceID {
			gen++
		}
	}
	if err := s.appendEvents(store.Event{
		EID:     fmt.Sprintf("copy:%s:%s:%d", key, hash, gen),
		Type:    store.EvCopy,
		Meeting: meeting, Source: t.Source, SourceID: t.SourceID, Hash: hash,
	}); err != nil {
		return "", "", red, err
	}
	addCopy(a, *t, hash)
	if err := c.Store.WriteArchive(a); err != nil {
		return "", "", red, err
	}
	c.logf("%s %s → %s (%s)", t.Source, t.SourceID, meeting, act)
	return act, meeting, red, nil
}

// deleteCopy removes a source's copy. When no copy is left, the meeting is
// removed from disk (user notes are kept in orphaned-notes/).
func (c *Codec) deleteCopy(s *session, source, sid string) (string, error) {
	key := source + ":" + sid
	meeting := s.sourceOf[key]
	if meeting == "" {
		return "", nil
	}
	if err := s.touch(meeting); err != nil {
		return "", err
	}
	gen := 0
	for _, e := range s.events {
		if e.Type == store.EvDelete && e.Source == source && e.SourceID == sid {
			gen++
		}
	}
	if err := s.appendEvents(store.Event{EID: fmt.Sprintf("delete:%s:%d", key, gen), Type: store.EvDelete, Meeting: meeting, Source: source, SourceID: sid}); err != nil {
		return "", err
	}
	a, err := c.Store.ReadArchive(meeting)
	if errors.Is(err, os.ErrNotExist) {
		return meeting, nil
	}
	if err != nil {
		return "", err
	}
	kept := a.Copies[:0]
	for _, cp := range a.Copies {
		if cp.Transcript.Source+":"+cp.Transcript.SourceID != key {
			kept = append(kept, cp)
		}
	}
	a.Copies = kept
	if len(a.Copies) == 0 {
		c.logf("%s deleted at %s; removing %s", sid, source, meeting)
		s.removed[meeting] = true
		return meeting, c.Store.RemoveMeeting(meeting)
	}
	choosePrimary(a)
	return meeting, c.Store.WriteArchive(a)
}

func latestCopy(a *format.Archive, key string) *format.ArchiveCopy {
	var best *format.ArchiveCopy
	for i := range a.Copies {
		cp := &a.Copies[i]
		if cp.Transcript.Source+":"+cp.Transcript.SourceID == key && (best == nil || cp.Seq > best.Seq) {
			best = cp
		}
	}
	return best
}

// addCopy appends a copy and starts a new meeting revision when the best copy changed.
func addCopy(a *format.Archive, t format.Transcript, hash string) {
	seq := 0
	for _, cp := range a.Copies {
		if cp.Seq > seq {
			seq = cp.Seq
		}
	}
	a.Copies = append(a.Copies, format.ArchiveCopy{Seq: seq + 1, Hash: hash, Transcript: t})
	choosePrimary(a)
}

// choosePrimary picks the best current copy and adds a revision if it changed.
func choosePrimary(a *format.Archive) {
	latest := map[string]*format.ArchiveCopy{}
	for i := range a.Copies {
		cp := &a.Copies[i]
		k := cp.Transcript.Source + ":" + cp.Transcript.SourceID
		if l := latest[k]; l == nil || cp.Seq > l.Seq {
			latest[k] = cp
		}
	}
	var best *format.ArchiveCopy
	bestScore := math.Inf(-1)
	keys := make([]string, 0, len(latest))
	for k := range latest {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		cp := latest[k]
		if sc := copyScore(cp); sc > bestScore {
			best, bestScore = cp, sc
		}
	}
	if best == nil {
		return
	}
	last := format.ArchiveRev{}
	for _, r := range a.Revisions {
		if r.Rev > last.Rev {
			last = r
		}
	}
	if last.Rev > 0 && last.Hash == best.Hash {
		return
	}
	a.Revisions = append(a.Revisions, format.ArchiveRev{Rev: last.Rev + 1, Copy: best.Seq, Hash: best.Hash})
}

var sourcePriority = map[string]float64{
	"meetstream": 5, "fireflies": 4, "fathom": 4, "readai": 4, "granola": 4,
	"json": 3, "file": 2, "otter": 2,
}

// copyScore ranks copies: named speakers first, then completeness, then source.
func copyScore(cp *format.ArchiveCopy) float64 {
	us := cp.Transcript.Utterances
	if len(us) == 0 {
		return math.Inf(-1)
	}
	named, words := 0, 0
	for _, u := range us {
		if !IsUnnamed(u.Speaker) {
			named++
		}
		words += len(strings.Fields(u.Text))
	}
	return float64(named)/float64(len(us))*100 + math.Log1p(float64(words))*10 + sourcePriority[cp.Transcript.Source]
}

// newMeetingID makes date-title, unique among stored and logged meetings.
func (c *Codec) newMeetingID(s *session, t *format.Transcript) string {
	when := t.StartedAt
	if when.IsZero() {
		when = c.Now()
	}
	base := when.Local().Format("2006-01-02") + "-" + firstNonEmpty(Slug(t.Title), "meeting")
	used := map[string]bool{}
	for _, m := range s.sourceOf {
		used[m] = true
	}
	for _, e := range s.events {
		if e.Meeting != "" {
			used[e.Meeting] = true
		}
	}
	id := base
	for i := 2; used[id] || dirExists(c.Store.Path(id)); i++ {
		id = fmt.Sprintf("%s-%d", base, i)
	}
	return id
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

// alignTo finds a stored meeting that is the same meeting as t, recorded by
// another source (T13). It returns "" when there is none.
func (c *Codec) alignTo(s *session, t *format.Transcript) string {
	if t.StartedAt.IsZero() && t.URL == "" {
		return ""
	}
	entries, err := os.ReadDir(c.Store.Root)
	if err != nil {
		return ""
	}
	tsh := shingles(t.Utterances)
	best, bestScore := "", 0.0
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || len(name) < 11 || strings.HasPrefix(name, ".") || s.removed[name] {
			continue
		}
		if !t.StartedAt.IsZero() {
			d, err := time.ParseInLocation("2006-01-02", name[:10], time.Local)
			if err != nil || math.Abs(t.StartedAt.Sub(d).Hours()-12) > 36 {
				continue
			}
		}
		a, err := c.Store.ReadArchive(name)
		if err != nil || len(a.Revisions) == 0 {
			continue
		}
		cp, err := store.CopyFor(a, store.CurrentRev(a))
		if err != nil {
			continue
		}
		o := &cp.Transcript
		if o.Source == t.Source && o.SourceID == t.SourceID {
			continue
		}
		urlMatch := t.URL != "" && normURL(t.URL) == normURL(o.URL)
		timeOK := true
		if !t.StartedAt.IsZero() && !o.StartedAt.IsZero() {
			timeOK = math.Abs(t.StartedAt.Sub(o.StartedAt).Minutes()) <= 20
		}
		if !timeOK && !urlMatch {
			continue
		}
		sim := containment(tsh, shingles(o.Utterances))
		need := 0.2
		if urlMatch {
			need = 0.05
		}
		if sim >= need && sim > bestScore {
			best, bestScore = name, sim
		}
	}
	return best
}

func normURL(u string) string {
	u = strings.ToLower(strings.TrimSpace(u))
	u = strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		u = u[:i]
	}
	return strings.TrimRight(u, "/")
}

// shingles returns the set of word 3-grams over the compacted text.
func shingles(us []format.Utterance) map[string]bool {
	var words []string
	for _, u := range us {
		for _, w := range strings.FieldsFunc(strings.ToLower(compact.Text(u.Text)), func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r)
		}) {
			words = append(words, w)
		}
	}
	out := map[string]bool{}
	for i := 0; i+3 <= len(words); i++ {
		out[words[i]+" "+words[i+1]+" "+words[i+2]] = true
	}
	return out
}

// containment is |A∩B| / min(|A|, |B|).
func containment(a, b map[string]bool) float64 {
	if len(a) < 10 || len(b) < 10 {
		return 0
	}
	if len(a) > len(b) {
		a, b = b, a
	}
	n := 0
	for k := range a {
		if b[k] {
			n++
		}
	}
	return float64(n) / float64(len(a))
}

// Rebuild rewrites every derived file from the archives and the event log.
func (c *Codec) Rebuild(ctx context.Context) error {
	_, err := c.Encode(ctx, EncodeOptions{Rebuild: true, Wait: true})
	return err
}

// meetingDir returns the folder of a meeting.
func (c *Codec) meetingDir(id string) string { return filepath.Join(c.Store.Root, id) }
