package store

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/klauspost/compress/zstd"

	"github.com/doluz/meeting-codec/format"
)

var (
	zenc, _ = zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedBetterCompression), zstd.WithEncoderConcurrency(1))
	zdec, _ = zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
)

// WriteArchive compresses and writes raw.json.zst for a meeting.
func (s *Store) WriteArchive(a *format.Archive) error {
	a.Schema = format.Schema
	raw, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return s.WriteFile(filepath.Join(a.Meeting, ArchiveFile), zenc.EncodeAll(raw, nil))
}

// ReadArchive reads and decompresses a meeting's archive.
func (s *Store) ReadArchive(meeting string) (*format.Archive, error) {
	data, err := os.ReadFile(s.MeetingPath(meeting, ArchiveFile))
	if err != nil {
		return nil, err
	}
	raw, err := zdec.DecodeAll(data, nil)
	if err != nil {
		return nil, fmt.Errorf("%s: archive: %w", meeting, err)
	}
	var a format.Archive
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, fmt.Errorf("%s: archive: %w", meeting, err)
	}
	return &a, nil
}

// CopyFor returns the archived copy used by a meeting revision.
func CopyFor(a *format.Archive, rev int) (*format.ArchiveCopy, error) {
	for _, r := range a.Revisions {
		if r.Rev != rev {
			continue
		}
		for i := range a.Copies {
			if a.Copies[i].Seq == r.Copy {
				return &a.Copies[i], nil
			}
		}
	}
	return nil, fmt.Errorf("%s: no revision %d in the archive", a.Meeting, rev)
}

// CurrentRev returns the latest meeting revision number (0 when none).
func CurrentRev(a *format.Archive) int {
	rev := 0
	for _, r := range a.Revisions {
		if r.Rev > rev {
			rev = r.Rev
		}
	}
	return rev
}
