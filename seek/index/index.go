// Package index is the ranked seek index of Meeting Codec: a local inverted
// index with BM25 ranking over transcript windows, outline rows and delta
// items.
//
// The index is LSM-style. dir/MANIFEST lists the live segment files
// (seg-<n>.bin) and, for each meeting, the segment that holds its current
// docs; a newer segment masks older docs of the same meeting and a removed
// meeting is masked everywhere. Segments are immutable. Every write creates
// at most one new segment and then swaps the manifest (temp file, fsync,
// rename), so a crash at any point leaves the previous manifest valid, and a
// reader sees either the old or the new state. Unreferenced segment files
// are deleted after a successful swap.
//
// Writers (Update, Compact, Rebuild) must be serialized by the caller across
// processes (the store's encode lock does this); one Index serializes its
// own writers. Searches can run at any time, also from other processes. An
// open Index notices a manifest written by another process at its next
// Search.
//
// Search does not decode a whole segment: it reads the header and the head
// region (meeting, date and people tables, doc table, dictionary), then reads
// only the postings of the query terms and the stored text of the hits.
// Nothing is cached across processes.
package index

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"unicode/utf8"
)

// Kind is the type of an indexed doc.
type Kind uint8

// Doc kinds.
const (
	KindWindow  Kind = 1 // a window of transcript utterances (~60 s)
	KindOutline Kind = 2 // an outline row: topic + keywords for a stretch of the meeting
	KindDelta   Kind = 3 // a delta item: an action, decision, question, etc.
)

// Doc is one indexed unit.
type Doc struct {
	Meeting string // meeting id, e.g. "2026-11-04-pricing-review"
	Date    string // YYYY-MM-DD, used for date filters and tie-breaks
	Kind    Kind
	StartMS int64
	EndMS   int64
	People  []string // speaker or owner labels, as written (matching is case-insensitive)
	// Text is the text to index. The index stores it for outline and delta
	// docs and returns it with their hits; window hits come back with an
	// empty Text (read the transcript for it).
	Text string
	Ref  string // opaque payload returned with hits (e.g. a delta id); not indexed
}

// Query is one search.
type Query struct {
	Text     string
	People   []string // filter: keep docs whose People include any of these (case-insensitive); empty = no filter
	Boost    []string // people labels that add a ranking boost when present in a doc (e.g. a name said in the query)
	Meetings []string // filter: only these meetings; empty = all
	From, To string   // inclusive YYYY-MM-DD range; empty = open
	Kinds    []Kind   // filter; empty = all
	Limit    int      // max hits (default 20)
}

// Hit is one ranked doc.
type Hit struct {
	Doc   Doc
	Score float64
}

// Stats describes the index on disk.
type Stats struct {
	Docs     int   // live docs
	Segments int   // live segment files
	Bytes    int64 // bytes on disk: live segments plus the manifest
}

// ErrClosed is returned by an Index after Close.
var ErrClosed = errors.New("seek/index: index is closed")

const (
	dirMode     os.FileMode = 0o700
	fileMode    os.FileMode = 0o600
	maxSegments             = 8
	maxIDBytes              = 512
)

// Index is an open seek index. It is safe for concurrent use.
type Index struct {
	dir string
	mu  sync.RWMutex // guards st
	st  *state
	wmu sync.Mutex // serializes writers of this Index
	// hook, when set by tests, runs at write stages ("segment" after the new
	// segment is published, "manifest" before the manifest rename); an error
	// aborts the write there, like a crash.
	hook func(stage string) error
}

// state is one immutable view of the index: a manifest and its open
// segments. It is reference counted so that files close only after the last
// search that uses them.
type state struct {
	dir     string
	man     *manifest
	segs    []*segment
	info    os.FileInfo
	manSize int64
	refs    atomic.Int64
}

func (s *state) release() {
	if s.refs.Add(-1) == 0 {
		for _, seg := range s.segs {
			seg.close()
		}
	}
}

// current reports whether the manifest on disk is still the one s was
// loaded from.
func (s *state) current() bool {
	fi, err := os.Stat(filepath.Join(s.dir, manifestName))
	if err != nil {
		return s.info == nil || !errors.Is(err, fs.ErrNotExist)
	}
	return s.info != nil && os.SameFile(fi, s.info) && fi.Size() == s.info.Size() && fi.ModTime().Equal(s.info.ModTime())
}

// loadState reads the manifest and opens its segments. If a segment is gone
// because a writer swapped the manifest meanwhile, it reads again.
func loadState(dir string) (*state, error) {
	var lastErr error
	for attempt := 0; attempt < 10; attempt++ {
		man, info, err := readManifest(dir)
		if err != nil {
			return nil, err
		}
		st := &state{dir: dir, man: man, info: info}
		if info != nil {
			st.manSize = info.Size()
		}
		retry := false
		for _, id := range man.segs {
			seg, err := openSegment(filepath.Join(dir, segName(id)), id)
			if err != nil {
				for _, s := range st.segs {
					s.close()
				}
				if !errors.Is(err, fs.ErrNotExist) {
					return nil, err
				}
				lastErr, retry = err, true
				break
			}
			st.segs = append(st.segs, seg)
		}
		if !retry {
			st.refs.Store(1)
			return st, nil
		}
	}
	return nil, fmt.Errorf("%w: segment listed in manifest is missing: %v", ErrCorrupt, lastErr)
}

// Open opens (or creates, empty) the index in dir. Open does not write: an
// empty index has no files until the first Update or Rebuild.
func Open(dir string) (*Index, error) {
	if dir == "" {
		return nil, errors.New("seek/index: empty directory")
	}
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return nil, err
	}
	st, err := loadState(dir)
	if err != nil {
		return nil, err
	}
	return &Index{dir: dir, st: st}, nil
}

// Close releases the open segment files. Searches in flight finish first.
func (ix *Index) Close() error {
	ix.mu.Lock()
	st := ix.st
	ix.st = nil
	ix.mu.Unlock()
	if st != nil {
		st.release()
	}
	return nil
}

// acquire returns the current state with a reference held, reloading it
// first if another writer replaced the manifest.
func (ix *Index) acquire() (*state, error) {
	for attempt := 0; ; attempt++ {
		ix.mu.RLock()
		st := ix.st
		if st == nil {
			ix.mu.RUnlock()
			return nil, ErrClosed
		}
		st.refs.Add(1)
		ix.mu.RUnlock()
		if attempt > 0 || st.current() {
			return st, nil
		}
		st.release()
		if err := ix.reload(st); err != nil {
			return nil, err
		}
	}
}

// reload replaces old with a fresh state unless someone else already did.
func (ix *Index) reload(old *state) error {
	nst, err := loadState(ix.dir)
	if err != nil {
		return err
	}
	ix.mu.Lock()
	if ix.st != old {
		ix.mu.Unlock()
		nst.release()
		return nil
	}
	ix.st = nst
	ix.mu.Unlock()
	old.release()
	return nil
}

// Stats returns doc count, segment count and bytes on disk.
func (ix *Index) Stats() Stats {
	st, err := ix.acquire()
	if err != nil {
		return Stats{}
	}
	defer st.release()
	s := Stats{Segments: len(st.segs), Bytes: st.manSize}
	for _, seg := range st.segs {
		s.Bytes += seg.size
		for mi, name := range seg.meetNames {
			if st.man.meetings[name] == seg.id {
				_, count, _ := seg.meeting(mi)
				s.Docs += int(count)
			}
		}
	}
	return s
}

// Update replaces all docs of the given meetings (a meeting with an empty
// slice is removed) by writing at most one new immutable segment and
// atomically swapping the manifest. A doc's Meeting must be empty (it is set
// from the map key) or equal to its key. If the write would leave more than
// 8 segments, the live docs of all segments are merged into the new segment
// (the same result as Compact, in one write).
func (ix *Index) Update(meetings map[string][]Doc) error {
	if len(meetings) == 0 {
		return nil
	}
	names := make([]string, 0, len(meetings))
	for name := range meetings {
		names = append(names, name)
	}
	sort.Strings(names)
	clean := make(map[string][]Doc, len(meetings))
	for _, name := range names {
		docs, err := checkMeetingDocs(name, meetings[name])
		if err != nil {
			return err
		}
		clean[name] = docs
	}

	ix.wmu.Lock()
	defer ix.wmu.Unlock()
	st, err := ix.acquire()
	if err != nil {
		return err
	}
	defer st.release()

	man := st.man.clone()
	man.gen++
	hasDocs := false
	for _, name := range names {
		delete(man.meetings, name)
		hasDocs = hasDocs || len(clean[name]) > 0
	}
	if hasDocs {
		id := man.next
		man.next++
		b := newBuilder()
		man.setSegs()
		if len(man.segs)+1 > maxSegments {
			for _, seg := range st.segs {
				if err := b.mergeSegment(seg, func(name string) bool { return man.meetings[name] == seg.id }); err != nil {
					return err
				}
			}
			for name := range man.meetings {
				man.meetings[name] = id
			}
		}
		for _, name := range names {
			if len(clean[name]) > 0 {
				b.addMeeting(name, clean[name])
				man.meetings[name] = id
			}
		}
		if _, err := b.write(filepath.Join(ix.dir, segName(id))); err != nil {
			return err
		}
		if err := syncDir(ix.dir); err != nil {
			return err
		}
	}
	man.setSegs()
	return ix.commit(st, man)
}

// Compact merges all segments into one, dropping masked docs. It does
// nothing when the index already is one segment without masked docs.
func (ix *Index) Compact() error {
	ix.wmu.Lock()
	defer ix.wmu.Unlock()
	st, err := ix.acquire()
	if err != nil {
		return err
	}
	defer st.release()
	if len(st.segs) == 0 {
		return nil
	}
	if len(st.segs) == 1 {
		dead := false
		for _, name := range st.segs[0].meetNames {
			dead = dead || st.man.meetings[name] != st.segs[0].id
		}
		if !dead {
			return nil
		}
	}
	man := st.man.clone()
	man.gen++
	id := man.next
	man.next++
	b := newBuilder()
	for _, seg := range st.segs {
		if err := b.mergeSegment(seg, func(name string) bool { return man.meetings[name] == seg.id }); err != nil {
			return err
		}
	}
	for name := range man.meetings {
		man.meetings[name] = id
	}
	if _, err := b.write(filepath.Join(ix.dir, segName(id))); err != nil {
		return err
	}
	if err := syncDir(ix.dir); err != nil {
		return err
	}
	man.setSegs()
	return ix.commit(st, man)
}

// commit swaps the manifest, loads the new state and deletes files that are
// no longer referenced.
func (ix *Index) commit(old *state, man *manifest) error {
	if ix.hook != nil {
		if err := ix.hook("segment"); err != nil {
			return err
		}
	}
	if err := writeManifest(ix.dir, man, ix.hook); err != nil {
		return err
	}
	// The write is committed. If loading fails here, the next Search sees the
	// new manifest and loads it again.
	if err := ix.reload(old); err == nil {
		removeUnreferenced(ix.dir, man)
	}
	return nil
}

// Rebuild replaces the whole index in dir with docs (one segment). Docs are
// grouped by their Meeting. It also repairs an index whose manifest is
// damaged.
func Rebuild(dir string, docs []Doc) error {
	if dir == "" {
		return errors.New("seek/index: empty directory")
	}
	groups := map[string][]Doc{}
	for i := range docs {
		groups[docs[i].Meeting] = append(groups[docs[i].Meeting], docs[i])
	}
	names := make([]string, 0, len(groups))
	for name, g := range groups {
		if _, err := checkMeetingDocs(name, g); err != nil {
			return err
		}
		names = append(names, name)
	}
	sort.Strings(names)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return err
	}
	old, _, err := readManifest(dir)
	if err != nil {
		if !errors.Is(err, ErrCorrupt) {
			return err
		}
		old = emptyManifest()
	}
	man := &manifest{gen: old.gen + 1, next: max(old.next, maxSegFileID(dir)+1), meetings: map[string]uint64{}}
	if len(names) > 0 {
		id := man.next
		man.next++
		b := newBuilder()
		for _, name := range names {
			b.addMeeting(name, groups[name])
			man.meetings[name] = id
		}
		if _, err := b.write(filepath.Join(dir, segName(id))); err != nil {
			return err
		}
		if err := syncDir(dir); err != nil {
			return err
		}
	}
	man.setSegs()
	if err := writeManifest(dir, man, nil); err != nil {
		return err
	}
	removeUnreferenced(dir, man)
	return nil
}

func maxSegFileID(dir string) uint64 {
	entries, _ := os.ReadDir(dir)
	var hi uint64
	for _, e := range entries {
		if id, ok := parseSegName(e.Name()); ok && id > hi {
			hi = id
		}
	}
	return hi
}

// removeUnreferenced deletes segment files the manifest does not list and
// temp files of earlier failed writes. Errors are ignored: a file that stays
// is deleted by the next write.
func removeUnreferenced(dir string, man *manifest) {
	live := map[uint64]bool{}
	for _, id := range man.segs {
		live[id] = true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if id, ok := parseSegName(name); ok && !live[id] {
			os.Remove(filepath.Join(dir, name))
		} else if strings.HasSuffix(name, ".tmp") && (strings.HasPrefix(name, "seg-") || strings.HasPrefix(name, "MANIFEST-")) {
			os.Remove(filepath.Join(dir, name))
		}
	}
}

// checkMeetingDocs validates the docs of one meeting and returns a copy with
// Meeting set.
func checkMeetingDocs(name string, docs []Doc) ([]Doc, error) {
	if err := checkMeetingID(name); err != nil {
		return nil, err
	}
	out := make([]Doc, len(docs))
	for i, d := range docs {
		if d.Meeting == "" {
			d.Meeting = name
		}
		if d.Meeting != name {
			return nil, fmt.Errorf("seek/index: doc of meeting %q listed under %q", d.Meeting, name)
		}
		if d.Kind < KindWindow || d.Kind > KindDelta {
			return nil, fmt.Errorf("seek/index: meeting %q: unknown doc kind %d", name, d.Kind)
		}
		if d.Date != "" && !isDate(d.Date) {
			return nil, fmt.Errorf("seek/index: meeting %q: date %q is not YYYY-MM-DD", name, d.Date)
		}
		out[i] = d
	}
	return out, nil
}

func checkMeetingID(name string) error {
	if name == "" || len(name) > maxIDBytes || !utf8.ValidString(name) {
		return fmt.Errorf("seek/index: bad meeting id %q", name)
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("seek/index: meeting id %q has a control character", name)
		}
	}
	return nil
}

// isDate reports whether s looks like YYYY-MM-DD.
func isDate(s string) bool {
	if len(s) != 10 || s[4] != '-' || s[7] != '-' {
		return false
	}
	for i := 0; i < 10; i++ {
		if i != 4 && i != 7 && (s[i] < '0' || s[i] > '9') {
			return false
		}
	}
	return true
}

func isSyncUnsupported(err error) bool {
	return runtime.GOOS == "windows" || errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOTSUP) || errors.Is(err, errors.ErrUnsupported)
}
