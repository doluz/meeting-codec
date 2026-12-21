package index

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// The MANIFEST is a small text file and the only commit point of the index:
//
//	mcseek-manifest 1
//	gen <n>                 bumped by every write
//	next <n>                next segment id
//	seg <id>                one line per live segment, ascending
//	m <id> <meeting>        the segment that holds the meeting's current docs
//	crc <hex>               crc32c of all bytes before this line
//
// A doc in segment S is live only if its meeting maps to S. A meeting that is
// not listed is removed everywhere.
const (
	manifestName   = "MANIFEST"
	manifestHeader = "mcseek-manifest 1"
)

type manifest struct {
	gen      uint64
	next     uint64
	segs     []uint64
	meetings map[string]uint64
}

func emptyManifest() *manifest { return &manifest{next: 1, meetings: map[string]uint64{}} }

func (m *manifest) clone() *manifest {
	c := &manifest{gen: m.gen, next: m.next, segs: append([]uint64(nil), m.segs...), meetings: make(map[string]uint64, len(m.meetings))}
	for k, v := range m.meetings {
		c.meetings[k] = v
	}
	return c
}

// setSegs sets segs to the segments that hold at least one meeting.
func (m *manifest) setSegs() {
	seen := map[uint64]bool{}
	m.segs = m.segs[:0]
	for _, id := range m.meetings {
		if !seen[id] {
			seen[id] = true
			m.segs = append(m.segs, id)
		}
	}
	sort.Slice(m.segs, func(i, j int) bool { return m.segs[i] < m.segs[j] })
}

func (m *manifest) encode() []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s\ngen %d\nnext %d\n", manifestHeader, m.gen, m.next)
	for _, id := range m.segs {
		fmt.Fprintf(&b, "seg %d\n", id)
	}
	names := make([]string, 0, len(m.meetings))
	for name := range m.meetings {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		fmt.Fprintf(&b, "m %d %s\n", m.meetings[name], name)
	}
	fmt.Fprintf(&b, "crc %08x\n", crc32.Checksum(b.Bytes(), castagnoli))
	return b.Bytes()
}

func parseManifest(data []byte) (*manifest, error) {
	i := bytes.LastIndex(data, []byte("\ncrc "))
	if i < 0 || !bytes.HasSuffix(data, []byte("\n")) {
		return nil, corruptf("manifest: no checksum line")
	}
	body := data[:i+1]
	sum, err := strconv.ParseUint(string(data[i+5:len(data)-1]), 16, 32)
	if err != nil || uint32(sum) != crc32.Checksum(body, castagnoli) {
		return nil, corruptf("manifest: checksum")
	}
	m := &manifest{meetings: map[string]uint64{}}
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	line := 0
	segSet := map[uint64]bool{}
	for sc.Scan() {
		t := sc.Text()
		line++
		if line == 1 {
			if t != manifestHeader {
				return nil, corruptf("manifest: unknown header %q", t)
			}
			continue
		}
		key, rest, _ := strings.Cut(t, " ")
		switch key {
		case "gen":
			m.gen, err = strconv.ParseUint(rest, 10, 64)
		case "next":
			m.next, err = strconv.ParseUint(rest, 10, 64)
		case "seg":
			var id uint64
			id, err = strconv.ParseUint(rest, 10, 64)
			m.segs = append(m.segs, id)
			segSet[id] = true
		case "m":
			idStr, name, ok := strings.Cut(rest, " ")
			var id uint64
			id, err = strconv.ParseUint(idStr, 10, 64)
			if err == nil && (!ok || name == "" || !segSet[id]) {
				err = errors.New("bad meeting line")
			}
			m.meetings[name] = id
		default:
			err = errors.New("unknown line")
		}
		if err != nil {
			return nil, corruptf("manifest line %d: %v", line, err)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, corruptf("manifest: %v", err)
	}
	for _, id := range m.segs {
		if id >= m.next {
			return nil, corruptf("manifest: segment %d not below next %d", id, m.next)
		}
	}
	return m, nil
}

// readManifest reads dir/MANIFEST. A missing manifest is an empty index (info
// is then nil).
func readManifest(dir string) (*manifest, os.FileInfo, error) {
	f, err := openShared(filepath.Join(dir, manifestName))
	if errors.Is(err, fs.ErrNotExist) {
		return emptyManifest(), nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, nil, err
	}
	m, err := parseManifest(data)
	if err != nil {
		return nil, nil, err
	}
	return m, info, nil
}

// writeManifest publishes m with temp file, fsync, rename and a directory
// fsync. hook, if set, runs after the temp file is written and before it is
// synced and renamed (tests use it to simulate a crash there).
func writeManifest(dir string, m *manifest, hook func(stage string) error) error {
	data := m.encode()
	err := writeAtomic(filepath.Join(dir, manifestName), "MANIFEST-*.tmp", func(w io.Writer) error {
		if _, err := w.Write(data); err != nil {
			return err
		}
		if hook != nil {
			return hook("manifest")
		}
		return nil
	})
	if err != nil {
		return err
	}
	return syncDir(dir)
}

// syncDir makes renames in dir durable. Some platforms and file systems do
// not support fsync on a directory; that is not an error.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := d.Sync(); err != nil && !isSyncUnsupported(err) {
		return err
	}
	return nil
}
