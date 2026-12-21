package index

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Segment file format, version 1. All integers are little-endian.
//
//	header (144 bytes)
//	  0  magic "MCSEEKSG"
//	  8  version u16, flags u16 (bit 0: postings carry positions)
//	 12  nDocs, nMeetings, nDates, nPeople, nTerms (u32 each)
//	 32  totalTokens u64
//	 40  sec[0..10] u64: start offset of each section, sec[10] = file size
//	128  crc32c of the head region [sec0, sec8), of postings, of stored text
//	140  crc32c of header bytes [0, 140)
//	sec0 meeting names (string table)
//	sec1 meeting records: first doc u32, doc count u32, token sum u64
//	sec2 dates (string table)
//	sec3 people labels as written (string table)
//	sec4 doc table, 16 bytes per doc: meeting u32, token length u32,
//	     cold offset u32, date u16, kind u8, reserved u8
//	sec5 cold doc data, per doc: nPeople, people idx..., start (zigzag),
//	     end-start (zigzag), ref length, ref bytes, text offset, text length
//	sec6 dictionary, 16 bytes per term plus a sentinel: term offset u32,
//	     df u32, postings offset u64 (relative to sec8)
//	sec7 term bytes, sorted
//	sec8 postings, per term: per doc uvarint doc delta, uvarint tf, then tf
//	     uvarint position deltas
//	sec9 stored text of outline and delta docs
//
// A string table is (n+1) u32 offsets followed by the bytes.
// Docs are grouped by meeting; the docs of one meeting are contiguous.
// A search reads the header and the head region (sec0..sec7), then ReadAt
// only the postings of the query terms and the stored text of the hits.
const (
	segMagic      = "MCSEEKSG"
	segVersion    = 1
	flagPositions = 1
	headerSize    = 144
	nSections     = 10
	hotSize       = 16
	dictSize      = 16
	meetRecSize   = 16
	noDoc         = math.MaxUint32
)

const (
	secMeetStr = iota
	secMeetRec
	secDateStr
	secPeopleStr
	secHot
	secCold
	secDict
	secTerms
	secPostings
	secText
	secEnd
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// ErrCorrupt is returned when an index file fails its checks.
var ErrCorrupt = errors.New("seek/index: corrupt index")

func corruptf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrCorrupt, fmt.Sprintf(format, args...))
}

func segName(id uint64) string { return "seg-" + strconv.FormatUint(id, 10) + ".bin" }

func parseSegName(name string) (uint64, bool) {
	if !strings.HasPrefix(name, "seg-") || !strings.HasSuffix(name, ".bin") {
		return 0, false
	}
	id, err := strconv.ParseUint(name[4:len(name)-4], 10, 64)
	return id, err == nil
}

// storesText reports whether a doc kind keeps its text in the segment.
// Outline rows and delta items are short and callers show them; window text
// is long and lives in the transcript.
func storesText(k Kind) bool { return k == KindOutline || k == KindDelta }

// ---- builder ----

type docMeta struct {
	date       string
	kind       Kind
	start, end int64
	people     []string
	ref        string
	text       string
	length     uint32
}

type meetingRec struct {
	name   string
	first  uint32
	count  uint32
	tokens uint64
}

// plist is one term's postings while a segment is built.
type plist struct {
	buf  []byte
	last uint32
	df   uint32
	cur  int64
	pend []uint32
}

func (p *plist) add(doc, tf uint32) {
	delta := doc
	if p.df > 0 {
		delta = doc - p.last
	}
	p.buf = binary.AppendUvarint(p.buf, uint64(delta))
	p.buf = binary.AppendUvarint(p.buf, uint64(tf))
	p.last = doc
	p.df++
}

func (p *plist) flushDoc(doc uint32) {
	p.add(doc, uint32(len(p.pend)))
	prev := uint32(0)
	for _, pos := range p.pend {
		p.buf = binary.AppendUvarint(p.buf, uint64(pos-prev))
		prev = pos
	}
}

// builder collects docs and postings for one new segment. Docs must be added
// meeting by meeting, and postings of each term in increasing doc order.
type builder struct {
	docs     []docMeta
	meetings []meetingRec
	terms    map[string]*plist
	an       analyzer
	touched  []*plist
}

func newBuilder() *builder { return &builder{terms: make(map[string]*plist)} }

func (b *builder) startMeeting(name string) {
	b.meetings = append(b.meetings, meetingRec{name: name, first: uint32(len(b.docs))})
}

func (b *builder) addMeta(m docMeta) uint32 {
	id := uint32(len(b.docs))
	b.docs = append(b.docs, m)
	r := &b.meetings[len(b.meetings)-1]
	r.count++
	r.tokens += uint64(m.length)
	return id
}

func (b *builder) intern(term []byte) *plist {
	p := b.terms[string(term)]
	if p == nil {
		p = &plist{cur: -1}
		b.terms[string(term)] = p
	}
	return p
}

// addDoc tokenizes d.Text and adds the doc to the current meeting.
func (b *builder) addDoc(d *Doc) {
	id := uint32(len(b.docs))
	var pos uint32
	b.touched = b.touched[:0]
	b.an.run(d.Text, func(tok []byte) {
		p := b.intern(tok)
		if p.cur != int64(id) {
			p.cur = int64(id)
			p.pend = p.pend[:0]
			b.touched = append(b.touched, p)
		}
		p.pend = append(p.pend, pos)
		pos++
	})
	for _, p := range b.touched {
		p.flushDoc(id)
	}
	m := docMeta{date: d.Date, kind: d.Kind, start: d.StartMS, end: d.EndMS, people: d.People, ref: d.Ref, length: pos}
	if storesText(d.Kind) {
		m.text = d.Text
	}
	b.addMeta(m)
}

// addMeeting adds the docs of one meeting in a canonical order, so the same
// docs give the same segment whatever order the caller used.
func (b *builder) addMeeting(name string, docs []Doc) {
	sorted := make([]*Doc, len(docs))
	for i := range docs {
		sorted[i] = &docs[i]
	}
	sort.SliceStable(sorted, func(i, j int) bool {
		x, y := sorted[i], sorted[j]
		if x.StartMS != y.StartMS {
			return x.StartMS < y.StartMS
		}
		if x.Kind != y.Kind {
			return x.Kind < y.Kind
		}
		if x.Ref != y.Ref {
			return x.Ref < y.Ref
		}
		return x.EndMS < y.EndMS
	})
	b.startMeeting(name)
	for _, d := range sorted {
		b.addDoc(d)
	}
}

// mergeSegment copies the docs of the meetings of s that keep accepts, with
// their postings, into b. It reads all of s and checks every checksum.
func (b *builder) mergeSegment(s *segment, keep func(name string) bool) error {
	post, err := s.readSection(secPostings, s.postCRC)
	if err != nil {
		return err
	}
	text, err := s.readSection(secText, s.textCRC)
	if err != nil {
		return err
	}
	remap := make([]uint32, s.nDocs)
	for i := range remap {
		remap[i] = noDoc
	}
	kept := 0
	for mi, name := range s.meetNames {
		if !keep(name) {
			continue
		}
		first, count, _ := s.meeting(mi)
		b.startMeeting(name)
		for d := first; d < first+count; d++ {
			c, err := s.coldOf(d)
			if err != nil {
				return err
			}
			m := docMeta{date: s.dates[s.docDate(d)], kind: s.docKind(d), start: c.start, end: c.end, ref: string(c.ref), length: s.docLen(d)}
			if len(c.people) > 0 {
				m.people = make([]string, len(c.people))
				for i, p := range c.people {
					m.people[i] = s.people[p]
				}
			}
			if c.textLen > 0 {
				if !inRange(c.textOff, c.textLen, uint64(len(text))) {
					return corruptf("%s: text out of range", s.name())
				}
				m.text = string(text[c.textOff : c.textOff+c.textLen])
			}
			remap[d] = b.addMeta(m)
			kept++
		}
	}
	if kept == 0 {
		return nil
	}
	for ti := 0; ti < s.nTerms; ti++ {
		off, end := s.postRange(ti)
		raw := post[off:end]
		var p *plist
		it := postIter{raw: raw, nDocs: uint32(s.nDocs)}
		for it.next() {
			nd := remap[it.doc]
			if nd == noDoc {
				continue
			}
			if p == nil {
				p = b.intern(s.termAt(ti))
			}
			p.add(nd, it.tf)
			p.buf = append(p.buf, raw[it.posStart:it.i]...)
		}
		if it.err != nil {
			return fmt.Errorf("%s: %w", s.name(), it.err)
		}
	}
	return nil
}

// write encodes the segment and publishes it at path with a temp file,
// fsync and rename. It returns the file size.
func (b *builder) write(path string) (int64, error) {
	dateIdx, dates := uniqueStrings(len(b.docs), func(i int) []string { return []string{b.docs[i].date} })
	peopleIdx, people := uniqueStrings(len(b.docs), func(i int) []string { return b.docs[i].people })
	if len(dates) > math.MaxUint16 {
		return 0, fmt.Errorf("seek/index: too many distinct dates in one segment (%d)", len(dates))
	}
	if uint64(len(b.docs)) >= noDoc {
		return 0, fmt.Errorf("seek/index: too many docs in one segment (%d)", len(b.docs))
	}

	names := make([]string, len(b.meetings))
	meetRec := make([]byte, 0, len(b.meetings)*meetRecSize)
	var totalTokens uint64
	for i, m := range b.meetings {
		names[i] = m.name
		meetRec = binary.LittleEndian.AppendUint32(meetRec, m.first)
		meetRec = binary.LittleEndian.AppendUint32(meetRec, m.count)
		meetRec = binary.LittleEndian.AppendUint64(meetRec, m.tokens)
		totalTokens += m.tokens
	}

	hot := make([]byte, 0, len(b.docs)*hotSize)
	var cold, text []byte
	mi := 0
	for i := range b.docs {
		d := &b.docs[i]
		for uint32(i) >= b.meetings[mi].first+b.meetings[mi].count {
			mi++
		}
		if len(cold) > math.MaxUint32 || len(text)+len(d.text) > math.MaxUint32 {
			return 0, errors.New("seek/index: segment too large")
		}
		hot = binary.LittleEndian.AppendUint32(hot, uint32(mi))
		hot = binary.LittleEndian.AppendUint32(hot, d.length)
		hot = binary.LittleEndian.AppendUint32(hot, uint32(len(cold)))
		hot = binary.LittleEndian.AppendUint16(hot, uint16(dateIdx[d.date]))
		hot = append(hot, byte(d.kind), 0)

		cold = binary.AppendUvarint(cold, uint64(len(d.people)))
		for _, p := range d.people {
			cold = binary.AppendUvarint(cold, uint64(peopleIdx[p]))
		}
		cold = binary.AppendVarint(cold, d.start)
		cold = binary.AppendVarint(cold, d.end-d.start)
		cold = binary.AppendUvarint(cold, uint64(len(d.ref)))
		cold = append(cold, d.ref...)
		cold = binary.AppendUvarint(cold, uint64(len(text)))
		cold = binary.AppendUvarint(cold, uint64(len(d.text)))
		text = append(text, d.text...)
	}

	terms := make([]string, 0, len(b.terms))
	for t := range b.terms {
		terms = append(terms, t)
	}
	sort.Strings(terms)
	dict := make([]byte, 0, (len(terms)+1)*dictSize)
	var termBlob []byte
	var postLen uint64
	postCRC := uint32(0)
	for _, t := range terms {
		p := b.terms[t]
		if len(termBlob) > math.MaxUint32 {
			return 0, errors.New("seek/index: dictionary too large")
		}
		dict = binary.LittleEndian.AppendUint32(dict, uint32(len(termBlob)))
		dict = binary.LittleEndian.AppendUint32(dict, p.df)
		dict = binary.LittleEndian.AppendUint64(dict, postLen)
		termBlob = append(termBlob, t...)
		postLen += uint64(len(p.buf))
		postCRC = crc32.Update(postCRC, castagnoli, p.buf)
	}
	dict = binary.LittleEndian.AppendUint32(dict, uint32(len(termBlob)))
	dict = binary.LittleEndian.AppendUint32(dict, 0)
	dict = binary.LittleEndian.AppendUint64(dict, postLen)

	head := [][]byte{encodeStrtab(names), meetRec, encodeStrtab(dates), encodeStrtab(people), hot, cold, dict, termBlob}
	var sec [nSections + 1]uint64
	sec[0] = headerSize
	headCRC := uint32(0)
	for i, h := range head {
		sec[i+1] = sec[i] + uint64(len(h))
		headCRC = crc32.Update(headCRC, castagnoli, h)
	}
	sec[secText] = sec[secPostings] + postLen
	sec[secEnd] = sec[secText] + uint64(len(text))

	hdr := make([]byte, headerSize)
	copy(hdr, segMagic)
	binary.LittleEndian.PutUint16(hdr[8:], segVersion)
	binary.LittleEndian.PutUint16(hdr[10:], flagPositions)
	binary.LittleEndian.PutUint32(hdr[12:], uint32(len(b.docs)))
	binary.LittleEndian.PutUint32(hdr[16:], uint32(len(b.meetings)))
	binary.LittleEndian.PutUint32(hdr[20:], uint32(len(dates)))
	binary.LittleEndian.PutUint32(hdr[24:], uint32(len(people)))
	binary.LittleEndian.PutUint32(hdr[28:], uint32(len(terms)))
	binary.LittleEndian.PutUint64(hdr[32:], totalTokens)
	for i, s := range sec {
		binary.LittleEndian.PutUint64(hdr[40+8*i:], s)
	}
	binary.LittleEndian.PutUint32(hdr[128:], headCRC)
	binary.LittleEndian.PutUint32(hdr[132:], postCRC)
	binary.LittleEndian.PutUint32(hdr[136:], crc32.Checksum(text, castagnoli))
	binary.LittleEndian.PutUint32(hdr[140:], crc32.Checksum(hdr[:140], castagnoli))

	err := writeAtomic(path, "seg-*.tmp", func(w io.Writer) error {
		bw := bufio.NewWriterSize(w, 1<<20)
		bw.Write(hdr)
		for _, h := range head {
			bw.Write(h)
		}
		for _, t := range terms {
			bw.Write(b.terms[t].buf)
		}
		bw.Write(text)
		return bw.Flush()
	})
	return int64(sec[secEnd]), err
}

// uniqueStrings returns a sorted table of the distinct strings and an index.
func uniqueStrings(n int, get func(i int) []string) (map[string]int, []string) {
	idx := make(map[string]int)
	for i := 0; i < n; i++ {
		for _, s := range get(i) {
			idx[s] = 0
		}
	}
	list := make([]string, 0, len(idx))
	for s := range idx {
		list = append(list, s)
	}
	sort.Strings(list)
	for i, s := range list {
		idx[s] = i
	}
	return idx, list
}

func encodeStrtab(list []string) []byte {
	size := 0
	for _, s := range list {
		size += len(s)
	}
	out := make([]byte, 0, 4*(len(list)+1)+size)
	off := uint32(0)
	for _, s := range list {
		out = binary.LittleEndian.AppendUint32(out, off)
		off += uint32(len(s))
	}
	out = binary.LittleEndian.AppendUint32(out, off)
	for _, s := range list {
		out = append(out, s...)
	}
	return out
}

func decodeStrtab(b []byte, n int, what string) ([]string, error) {
	if len(b) < 4*(n+1) {
		return nil, corruptf("%s table too short", what)
	}
	data := b[4*(n+1):]
	out := make([]string, n)
	prev := uint32(0)
	for i := 0; i <= n; i++ {
		off := binary.LittleEndian.Uint32(b[4*i:])
		if off < prev || uint64(off) > uint64(len(data)) || (i == 0 && off != 0) {
			return nil, corruptf("%s table offsets", what)
		}
		if i > 0 {
			out[i-1] = string(data[prev:off])
		}
		prev = off
	}
	if int(prev) != len(data) {
		return nil, corruptf("%s table length", what)
	}
	return out, nil
}

// writeAtomic writes a file with mode 0600 through a temp file in the same
// directory, fsyncs it and renames it over path.
func writeAtomic(path, pattern string, fill func(io.Writer) error) (err error) {
	f, err := os.CreateTemp(filepath.Dir(path), pattern)
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(tmp)
		}
	}()
	if err = f.Chmod(fileMode); err != nil {
		return err
	}
	if err = fill(f); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return replaceFile(tmp, path)
}

// ---- reader ----

// segment is an open, validated segment file. The head region is in memory;
// postings and stored text are read on demand.
type segment struct {
	id          uint64
	path        string
	f           *os.File
	size        int64
	nDocs       int
	nTerms      int
	totalTokens uint64
	sec         [nSections + 1]int64
	postCRC     uint32
	textCRC     uint32
	meetNames   []string
	dates       []string
	people      []string
	meetRec     []byte
	hot         []byte
	cold        []byte
	dict        []byte
	terms       []byte
}

func (s *segment) name() string { return filepath.Base(s.path) }

func openSegment(path string, id uint64) (*segment, error) {
	f, err := openShared(path)
	if err != nil {
		return nil, err
	}
	s, err := readSegment(f, path, id)
	if err != nil {
		f.Close()
		return nil, err
	}
	return s, nil
}

func readSegment(f *os.File, path string, id uint64) (*segment, error) {
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	s := &segment{id: id, path: path, f: f, size: fi.Size()}
	name := s.name()
	hdr := make([]byte, headerSize)
	if _, err := f.ReadAt(hdr, 0); err != nil {
		return nil, corruptf("%s: short header: %v", name, err)
	}
	if string(hdr[:8]) != segMagic {
		return nil, corruptf("%s: bad magic", name)
	}
	if crc32.Checksum(hdr[:140], castagnoli) != binary.LittleEndian.Uint32(hdr[140:]) {
		return nil, corruptf("%s: header checksum", name)
	}
	if v := binary.LittleEndian.Uint16(hdr[8:]); v != segVersion {
		return nil, corruptf("%s: unsupported version %d", name, v)
	}
	if binary.LittleEndian.Uint16(hdr[10:])&flagPositions == 0 {
		return nil, corruptf("%s: segment without positions", name)
	}
	s.nDocs = int(binary.LittleEndian.Uint32(hdr[12:]))
	nMeetings := int(binary.LittleEndian.Uint32(hdr[16:]))
	nDates := int(binary.LittleEndian.Uint32(hdr[20:]))
	nPeople := int(binary.LittleEndian.Uint32(hdr[24:]))
	s.nTerms = int(binary.LittleEndian.Uint32(hdr[28:]))
	s.totalTokens = binary.LittleEndian.Uint64(hdr[32:])
	for i := range s.sec {
		v := binary.LittleEndian.Uint64(hdr[40+8*i:])
		if v > math.MaxInt64 || (i > 0 && int64(v) < s.sec[i-1]) {
			return nil, corruptf("%s: section offsets", name)
		}
		s.sec[i] = int64(v)
	}
	if s.sec[0] != headerSize || s.sec[secEnd] != s.size {
		return nil, corruptf("%s: file size %d, header says %d", name, s.size, s.sec[secEnd])
	}
	s.postCRC = binary.LittleEndian.Uint32(hdr[132:])
	s.textCRC = binary.LittleEndian.Uint32(hdr[136:])

	head := make([]byte, s.sec[secPostings]-s.sec[0])
	if _, err := f.ReadAt(head, s.sec[0]); err != nil {
		return nil, corruptf("%s: short head: %v", name, err)
	}
	if crc32.Checksum(head, castagnoli) != binary.LittleEndian.Uint32(hdr[128:]) {
		return nil, corruptf("%s: head checksum", name)
	}
	part := func(i int) []byte { return head[s.sec[i]-s.sec[0] : s.sec[i+1]-s.sec[0]] }
	if s.meetNames, err = decodeStrtab(part(secMeetStr), nMeetings, "meeting"); err != nil {
		return nil, err
	}
	if s.dates, err = decodeStrtab(part(secDateStr), nDates, "date"); err != nil {
		return nil, err
	}
	if s.people, err = decodeStrtab(part(secPeopleStr), nPeople, "people"); err != nil {
		return nil, err
	}
	s.meetRec, s.hot, s.cold = part(secMeetRec), part(secHot), part(secCold)
	s.dict, s.terms = part(secDict), part(secTerms)
	if len(s.meetRec) != nMeetings*meetRecSize || len(s.hot) != s.nDocs*hotSize || len(s.dict) != (s.nTerms+1)*dictSize {
		return nil, corruptf("%s: table sizes", name)
	}
	// Meetings partition the docs in order; each doc names its meeting.
	next := uint32(0)
	for mi := 0; mi < nMeetings; mi++ {
		first, count, _ := s.meeting(mi)
		if first != next || uint64(first)+uint64(count) > uint64(s.nDocs) {
			return nil, corruptf("%s: meeting records", name)
		}
		for d := first; d < first+count; d++ {
			if s.docMeeting(d) != uint32(mi) {
				return nil, corruptf("%s: doc %d meeting", name, d)
			}
		}
		next = first + count
	}
	if int(next) != s.nDocs {
		return nil, corruptf("%s: meetings cover %d of %d docs", name, next, s.nDocs)
	}
	prevCold := uint32(0)
	for d := uint32(0); d < uint32(s.nDocs); d++ {
		e := s.hot[d*hotSize:]
		c := binary.LittleEndian.Uint32(e[8:])
		if c < prevCold || uint64(c) >= uint64(len(s.cold)) || int(binary.LittleEndian.Uint16(e[12:])) >= nDates || e[14] < byte(KindWindow) || e[14] > byte(KindDelta) {
			return nil, corruptf("%s: doc %d record", name, d)
		}
		prevCold = c
	}
	postLen := uint64(s.sec[secText] - s.sec[secPostings])
	var prevTerm uint32
	var prevPost uint64
	for i := 0; i <= s.nTerms; i++ {
		e := s.dict[i*dictSize:]
		t, df, p := binary.LittleEndian.Uint32(e), binary.LittleEndian.Uint32(e[4:]), binary.LittleEndian.Uint64(e[8:])
		if t < prevTerm || uint64(t) > uint64(len(s.terms)) || p < prevPost || p > postLen ||
			(i < s.nTerms && (df == 0 || df > uint32(s.nDocs))) {
			return nil, corruptf("%s: dictionary entry %d", name, i)
		}
		prevTerm, prevPost = t, p
	}
	if int(prevTerm) != len(s.terms) || prevPost != postLen {
		return nil, corruptf("%s: dictionary end", name)
	}
	return s, nil
}

func (s *segment) close() error { return s.f.Close() }

// readSection reads a whole section and checks its checksum.
func (s *segment) readSection(i int, sum uint32) ([]byte, error) {
	b := make([]byte, s.sec[i+1]-s.sec[i])
	if _, err := s.f.ReadAt(b, s.sec[i]); err != nil && !(err == io.EOF && len(b) == 0) {
		return nil, corruptf("%s: read section %d: %v", s.name(), i, err)
	}
	if crc32.Checksum(b, castagnoli) != sum {
		return nil, corruptf("%s: section %d checksum", s.name(), i)
	}
	return b, nil
}

func (s *segment) meeting(mi int) (first, count uint32, tokens uint64) {
	e := s.meetRec[mi*meetRecSize:]
	return binary.LittleEndian.Uint32(e), binary.LittleEndian.Uint32(e[4:]), binary.LittleEndian.Uint64(e[8:])
}

func (s *segment) docMeeting(d uint32) uint32 { return binary.LittleEndian.Uint32(s.hot[d*hotSize:]) }
func (s *segment) docLen(d uint32) uint32     { return binary.LittleEndian.Uint32(s.hot[d*hotSize+4:]) }
func (s *segment) docDate(d uint32) uint16    { return binary.LittleEndian.Uint16(s.hot[d*hotSize+12:]) }
func (s *segment) docKind(d uint32) Kind      { return Kind(s.hot[d*hotSize+14]) }

func (s *segment) termAt(i int) []byte {
	a := binary.LittleEndian.Uint32(s.dict[i*dictSize:])
	b := binary.LittleEndian.Uint32(s.dict[(i+1)*dictSize:])
	return s.terms[a:b]
}

func (s *segment) postRange(i int) (off, end uint64) {
	return binary.LittleEndian.Uint64(s.dict[i*dictSize+8:]), binary.LittleEndian.Uint64(s.dict[(i+1)*dictSize+8:])
}

// lookup finds a term by binary search over the dictionary.
func (s *segment) lookup(term string) (int, bool) {
	lo, hi := 0, s.nTerms
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if string(s.termAt(mid)) < term {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo, lo < s.nTerms && string(s.termAt(lo)) == term
}

// readPostings reads the postings of dictionary entry i.
func (s *segment) readPostings(i int) ([]byte, error) {
	off, end := s.postRange(i)
	b := make([]byte, end-off)
	if _, err := s.f.ReadAt(b, s.sec[secPostings]+int64(off)); err != nil {
		return nil, corruptf("%s: read postings: %v", s.name(), err)
	}
	return b, nil
}

type coldDoc struct {
	people           []uint32
	start, end       int64
	ref              []byte
	textOff, textLen uint64
}

// coldOf decodes the variable part of doc d.
func (s *segment) coldOf(d uint32) (coldDoc, error) {
	var c coldDoc
	r := byteReader{b: s.cold, i: int(binary.LittleEndian.Uint32(s.hot[d*hotSize+8:]))}
	n := r.uvarint()
	if n > uint64(len(s.people)) {
		return c, corruptf("%s: doc %d people", s.name(), d)
	}
	if n > 0 {
		c.people = make([]uint32, n)
		for i := range c.people {
			p := r.uvarint()
			if p >= uint64(len(s.people)) {
				return c, corruptf("%s: doc %d people", s.name(), d)
			}
			c.people[i] = uint32(p)
		}
	}
	c.start = r.varint()
	c.end = c.start + r.varint()
	c.ref = r.bytes(r.uvarint())
	c.textOff = r.uvarint()
	c.textLen = r.uvarint()
	if r.err {
		return c, corruptf("%s: doc %d data", s.name(), d)
	}
	return c, nil
}

// hasPerson reports whether doc d has a people label whose index is set in want.
func (s *segment) hasPerson(d uint32, want []bool) (bool, error) {
	r := byteReader{b: s.cold, i: int(binary.LittleEndian.Uint32(s.hot[d*hotSize+8:]))}
	n := r.uvarint()
	found := false
	for i := uint64(0); i < n && !r.err; i++ {
		p := r.uvarint()
		if p >= uint64(len(want)) {
			return false, corruptf("%s: doc %d people", s.name(), d)
		}
		found = found || want[p]
	}
	if r.err {
		return false, corruptf("%s: doc %d data", s.name(), d)
	}
	return found, nil
}

// docText reads the stored text of a doc (empty for windows).
func (s *segment) docText(c *coldDoc) (string, error) {
	if c.textLen == 0 {
		return "", nil
	}
	if !inRange(c.textOff, c.textLen, uint64(s.sec[secEnd]-s.sec[secText])) {
		return "", corruptf("%s: text out of range", s.name())
	}
	b := make([]byte, c.textLen)
	if _, err := s.f.ReadAt(b, s.sec[secText]+int64(c.textOff)); err != nil {
		return "", corruptf("%s: read text: %v", s.name(), err)
	}
	return string(b), nil
}

// inRange reports whether [off, off+n) fits in size without overflow.
func inRange(off, n, size uint64) bool { return n <= size && off <= size-n }

type byteReader struct {
	b   []byte
	i   int
	err bool
}

func (r *byteReader) uvarint() uint64 {
	if r.i < len(r.b) && r.b[r.i] < 0x80 {
		v := r.b[r.i]
		r.i++
		return uint64(v)
	}
	if r.i > len(r.b) {
		r.err = true
		return 0
	}
	v, n := binary.Uvarint(r.b[r.i:])
	if n <= 0 {
		r.err = true
		r.i = len(r.b)
		return 0
	}
	r.i += n
	return v
}

func (r *byteReader) varint() int64 {
	u := r.uvarint()
	return int64(u>>1) ^ -int64(u&1)
}

func (r *byteReader) bytes(n uint64) []byte {
	if n > uint64(len(r.b)-r.i) {
		r.err = true
		r.i = len(r.b)
		return nil
	}
	b := r.b[r.i : r.i+int(n)]
	r.i += int(n)
	return b
}

// postIter walks one term's postings. After next returns true, doc and tf
// are set and raw[posStart:i] holds the tf position deltas.
type postIter struct {
	raw      []byte
	i        int
	nDocs    uint32
	n        int
	doc      uint32
	tf       uint32
	posStart int
	err      error
}

func (it *postIter) next() bool {
	if it.i >= len(it.raw) || it.err != nil {
		return false
	}
	r := byteReader{b: it.raw, i: it.i}
	delta := r.uvarint()
	tf := r.uvarint()
	if r.err || (it.n > 0 && delta == 0) || tf == 0 || uint64(it.doc)+delta >= uint64(it.nDocs) {
		it.err = ErrCorrupt
		return false
	}
	it.doc += uint32(delta)
	it.tf = uint32(tf)
	it.n++
	it.posStart = r.i
	// Skip the tf position varints.
	i := r.i
	for k := uint32(0); k < it.tf; k++ {
		for i < len(it.raw) && it.raw[i] >= 0x80 {
			i++
		}
		if i >= len(it.raw) {
			it.err = ErrCorrupt
			return false
		}
		i++
	}
	it.i = i
	return true
}

// decodePositions appends the absolute positions stored in raw.
func decodePositions(dst []uint32, raw []byte, tf uint32) []uint32 {
	r := byteReader{b: raw}
	pos := uint32(0)
	for k := uint32(0); k < tf; k++ {
		pos += uint32(r.uvarint())
		dst = append(dst, pos)
	}
	return dst
}
