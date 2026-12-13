// Package store owns the container folder: paths, file modes, atomic writes,
// the encode lock, the append-only event log and the compressed archive.
package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
)

// File modes: the folder is private to the user.
const (
	DirMode  os.FileMode = 0o700
	FileMode os.FileMode = 0o600
)

// Well-known paths inside the container, relative to the root.
const (
	KeyframeFile = "KEYFRAME.md"
	IndexFile    = "INDEX.tsv"
	PeopleFile   = "people.tsv"
	EdgesFile    = "graph/edges.tsv"
	SeekDir      = ".seek"
	EventsFile   = "log/events.jsonl"
	JournalFile  = "log/journal.json"
	LockFile     = ".lock"
	OrphanDir    = "orphaned-notes"
	ExportsDir   = "exports"

	MetaFile       = "meta.json"
	OutlineFile    = "outline.tsv"
	DeltaFile      = "delta.tsv"
	TranscriptFile = "transcript.md"
	SpansFile      = "spans.tsv"
	ArchiveFile    = "raw.json.zst"
	NotesFile      = "notes.md"

	// MarkerFile marks a folder as a Meeting Codec container. Open writes it;
	// Purge deletes only folders that have it.
	MarkerFile = ".meeting-codec"
)

const markerText = "Meeting Codec container. Format: FORMAT.md, schema 1.\n"

// ErrInjected is returned by a write when a test asked for a crash there.
var ErrInjected = errors.New("store: injected crash")

// Store is an open container folder.
type Store struct {
	Root string

	writes atomic.Int64
	failAt atomic.Int64 // when > 0, the write with this ordinal fails (crash injection)
}

// DefaultRoot returns $MEETING_CODEC_HOME or ~/.meeting-codec.
func DefaultRoot() string {
	if v := os.Getenv("MEETING_CODEC_HOME"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".meeting-codec"
	}
	return filepath.Join(home, ".meeting-codec")
}

// Open creates the folder (mode 0700) if needed and returns the store.
func Open(root string) (*Store, error) {
	if root == "" {
		root = DefaultRoot()
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err := checkRoot(abs); err != nil {
		return nil, err
	}
	for _, d := range []string{"", "log", "graph", SeekDir} {
		if err := os.MkdirAll(filepath.Join(abs, d), DirMode); err != nil {
			return nil, err
		}
		_ = os.Chmod(filepath.Join(abs, d), DirMode)
	}
	if !hasFile(filepath.Join(abs, MarkerFile)) {
		if err := writeAtomic(filepath.Join(abs, MarkerFile), []byte(markerText)); err != nil {
			return nil, err
		}
	}
	return &Store{Root: abs}, nil
}

// checkRoot refuses to turn a folder that holds something else (a home
// directory, a project) into a container: Open would chmod it to 0700 and
// Purge would later delete it. An empty or missing folder is fine, and so is
// a container from before the marker existed (it has log/events.jsonl).
func checkRoot(abs string) error {
	if protected(abs) {
		return fmt.Errorf("%s is not a safe place for a memory; choose a folder of its own (for example ~/.meeting-codec)", abs)
	}
	ents, err := os.ReadDir(abs)
	if errors.Is(err, os.ErrNotExist) || (err == nil && len(ents) == 0) {
		return nil
	}
	if err != nil {
		return err
	}
	if hasFile(filepath.Join(abs, MarkerFile)) || hasFile(filepath.Join(abs, EventsFile)) {
		return nil
	}
	return fmt.Errorf("%s already holds other files and is not a Meeting Codec folder; choose an empty or new folder", abs)
}

// protected reports whether abs is the filesystem root, the user's home
// folder or one of its ancestors.
func protected(abs string) bool {
	abs = filepath.Clean(abs)
	if filepath.Dir(abs) == abs {
		return true
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		home = filepath.Clean(home)
		if abs == home || strings.HasPrefix(home, abs+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func hasFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// Exists reports whether a container already exists at root.
func Exists(root string) bool {
	return hasFile(filepath.Join(root, MarkerFile)) || hasFile(filepath.Join(root, EventsFile))
}

// Path joins rel onto the root.
func (s *Store) Path(rel ...string) string {
	return filepath.Join(append([]string{s.Root}, rel...)...)
}

// MeetingPath returns a path inside a meeting folder.
func (s *Store) MeetingPath(meeting string, file string) string {
	return filepath.Join(s.Root, meeting, file)
}

// FailAtWrite makes the n-th write from now fail with ErrInjected (n >= 1).
// n = 0 turns crash injection off. Tests use it to simulate a kill between writes.
func (s *Store) FailAtWrite(n int64) {
	s.writes.Store(0)
	s.failAt.Store(n)
}

// Writes returns how many writes ran since the last FailAtWrite call.
func (s *Store) Writes() int64 { return s.writes.Load() }

func (s *Store) tick() error {
	n := s.writes.Add(1)
	if f := s.failAt.Load(); f > 0 && n >= f {
		return ErrInjected
	}
	return nil
}

// WriteFile writes data atomically (temp file, fsync, rename) with mode 0600.
// It skips the write when the file already holds exactly these bytes.
func (s *Store) WriteFile(rel string, data []byte) error {
	path := s.Path(rel)
	if old, err := os.ReadFile(path); err == nil && string(old) == string(data) {
		return nil
	}
	if err := s.tick(); err != nil {
		return err
	}
	return writeAtomic(path, data)
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, DirMode); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-"+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(FileMode); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	return nil
}

// ReadFile reads a file relative to the root.
func (s *Store) ReadFile(rel string) ([]byte, error) { return os.ReadFile(s.Path(rel)) }

// Remove deletes a file relative to the root; a missing file is not an error.
func (s *Store) Remove(rel string) error {
	if err := s.tick(); err != nil {
		return err
	}
	err := os.Remove(s.Path(rel))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// RemoveMeeting deletes a meeting folder. A notes.md the user wrote is moved
// to orphaned-notes/ first: user notes are never lost or overwritten.
func (s *Store) RemoveMeeting(meeting string) error {
	if err := s.tick(); err != nil {
		return err
	}
	notes := s.MeetingPath(meeting, NotesFile)
	if data, err := os.ReadFile(notes); err == nil && len(strings.TrimSpace(string(data))) > 0 {
		dst := s.Path(OrphanDir, meeting+".md")
		if _, err := os.Stat(dst); err == nil {
			for i := 2; ; i++ {
				dst = s.Path(OrphanDir, fmt.Sprintf("%s-%d.md", meeting, i))
				if _, err := os.Stat(dst); err != nil {
					break
				}
			}
		}
		if err := writeAtomic(dst, data); err != nil {
			return err
		}
	}
	return os.RemoveAll(s.Path(meeting))
}

// Meetings lists meeting folders (those holding an archive), sorted by name.
func (s *Store) Meetings() ([]string, error) {
	entries, err := os.ReadDir(s.Root)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if _, err := os.Stat(s.MeetingPath(e.Name(), ArchiveFile)); err == nil {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

// Purge deletes the whole container folder.
func Purge(root string) error {
	if root == "" {
		return fmt.Errorf("refusing to purge an empty path")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	if protected(abs) {
		return fmt.Errorf("refusing to purge %s", abs)
	}
	if !Exists(abs) {
		if _, err := os.Stat(abs); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("%s has neither %s nor %s, so it does not look like a Meeting Codec folder; not deleting it", abs, MarkerFile, EventsFile)
	}
	return os.RemoveAll(abs)
}
