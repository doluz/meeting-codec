package format

import (
	"bufio"
	"bytes"
	"fmt"
	"strconv"
	"strings"
)

// Column headers for each TSV file. The first line of every TSV file is its header.
var (
	SpansHeader   = []string{"span", "start_ms", "end_ms", "speaker", "hash"}
	OutlineHeader = []string{"span", "speakers", "topic", "keywords", "hash"}
	DeltaHeader   = []string{"kind", "id", "text", "owner", "due", "span", "hash"}
	PeopleHeader  = []string{"id", "name", "emails", "aliases"}
	EdgesHeader   = []string{"src", "rel", "dst", "meeting", "span"}
	IndexHeader   = []string{"id", "date", "title", "rev", "duration", "people", "sources", "digest"}
)

// EscapeField makes a value safe for one TSV cell: backslash, tab, CR and LF
// are written as \\ \t \r \n.
func EscapeField(s string) string {
	if !strings.ContainsAny(s, "\\\t\r\n") {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '\t':
			b.WriteString(`\t`)
		case '\r':
			b.WriteString(`\r`)
		case '\n':
			b.WriteString(`\n`)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// UnescapeField reverses EscapeField.
func UnescapeField(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' || i+1 == len(s) {
			b.WriteByte(c)
			continue
		}
		i++
		switch s[i] {
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		case 'n':
			b.WriteByte('\n')
		case '\\':
			b.WriteByte('\\')
		default:
			b.WriteByte('\\')
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// WriteTSV renders a header and rows. Every cell is escaped.
func WriteTSV(header []string, rows [][]string) []byte {
	var b bytes.Buffer
	writeRow(&b, header)
	for _, r := range rows {
		writeRow(&b, r)
	}
	return b.Bytes()
}

func writeRow(b *bytes.Buffer, cells []string) {
	for i, c := range cells {
		if i > 0 {
			b.WriteByte('\t')
		}
		b.WriteString(EscapeField(c))
	}
	b.WriteByte('\n')
}

// ReadTSV parses TSV data. It checks the header against want (when want is
// not nil) and returns the unescaped rows. Short rows are padded.
func ReadTSV(data []byte, want []string) ([][]string, error) {
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	var rows [][]string
	first := true
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if first {
			first = false
			if want != nil {
				got := strings.Split(line, "\t")
				if len(got) < len(want) || strings.Join(got[:len(want)], "\t") != strings.Join(want, "\t") {
					return nil, fmt.Errorf("tsv header %q, want %q", line, strings.Join(want, "\t"))
				}
			}
			continue
		}
		if line == "" {
			continue
		}
		cells := strings.Split(line, "\t")
		for i := range cells {
			cells[i] = UnescapeField(cells[i])
		}
		for want != nil && len(cells) < len(want) {
			cells = append(cells, "")
		}
		rows = append(rows, cells)
	}
	return rows, sc.Err()
}

func joinList(v []string) string { return strings.Join(v, ",") }

func splitList(v string) []string {
	if v == "" {
		return nil
	}
	parts := strings.Split(v, ",")
	out := parts[:0]
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// EncodeSpans renders spans.tsv.
func EncodeSpans(rows []SpanRow) []byte {
	out := make([][]string, len(rows))
	for i, r := range rows {
		out[i] = []string{r.Span.String(), strconv.FormatInt(r.Span.StartMS, 10), strconv.FormatInt(r.Span.EndMS, 10), r.Speaker, r.Hash}
	}
	return WriteTSV(SpansHeader, out)
}

// DecodeSpans parses spans.tsv.
func DecodeSpans(data []byte) ([]SpanRow, error) {
	rows, err := ReadTSV(data, SpansHeader)
	if err != nil {
		return nil, err
	}
	out := make([]SpanRow, 0, len(rows))
	for _, r := range rows {
		sp, err := ParseSpan(r[0])
		if err != nil {
			return nil, err
		}
		// start_ms / end_ms columns are exact; the span text may round nothing, but trust the numbers.
		if s, err := strconv.ParseInt(r[1], 10, 64); err == nil {
			sp.StartMS = s
		}
		if e, err := strconv.ParseInt(r[2], 10, 64); err == nil {
			sp.EndMS = e
		}
		out = append(out, SpanRow{Span: sp, Speaker: r[3], Hash: r[4]})
	}
	return out, nil
}

// EncodeOutline renders outline.tsv.
func EncodeOutline(rows []OutlineRow) []byte {
	out := make([][]string, len(rows))
	for i, r := range rows {
		out[i] = []string{r.Span.String(), joinList(r.Speakers), r.Topic, joinList(r.Keywords), r.Hash}
	}
	return WriteTSV(OutlineHeader, out)
}

// DecodeOutline parses outline.tsv.
func DecodeOutline(data []byte) ([]OutlineRow, error) {
	rows, err := ReadTSV(data, OutlineHeader)
	if err != nil {
		return nil, err
	}
	out := make([]OutlineRow, 0, len(rows))
	for _, r := range rows {
		sp, err := ParseSpan(r[0])
		if err != nil {
			return nil, err
		}
		out = append(out, OutlineRow{Span: sp, Speakers: splitList(r[1]), Topic: r[2], Keywords: splitList(r[3]), Hash: r[4]})
	}
	return out, nil
}

// EncodeDelta renders delta.tsv.
func EncodeDelta(rows []DeltaRow) []byte {
	out := make([][]string, len(rows))
	for i, r := range rows {
		out[i] = []string{r.Kind, r.ID, r.Text, r.Owner, r.Due, r.Span.String(), r.Hash}
	}
	return WriteTSV(DeltaHeader, out)
}

// DecodeDelta parses delta.tsv.
func DecodeDelta(data []byte) ([]DeltaRow, error) {
	rows, err := ReadTSV(data, DeltaHeader)
	if err != nil {
		return nil, err
	}
	out := make([]DeltaRow, 0, len(rows))
	for _, r := range rows {
		sp, err := ParseSpan(r[5])
		if err != nil {
			return nil, err
		}
		out = append(out, DeltaRow{Kind: r[0], ID: r[1], Text: r[2], Owner: r[3], Due: r[4], Span: sp, Hash: r[6]})
	}
	return out, nil
}

// EncodePeople renders people.tsv.
func EncodePeople(rows []Person) []byte {
	out := make([][]string, len(rows))
	for i, r := range rows {
		out[i] = []string{r.ID, r.Name, joinList(r.Emails), joinList(r.Aliases)}
	}
	return WriteTSV(PeopleHeader, out)
}

// DecodePeople parses people.tsv.
func DecodePeople(data []byte) ([]Person, error) {
	rows, err := ReadTSV(data, PeopleHeader)
	if err != nil {
		return nil, err
	}
	out := make([]Person, 0, len(rows))
	for _, r := range rows {
		out = append(out, Person{ID: r[0], Name: r[1], Emails: splitList(r[2]), Aliases: splitList(r[3])})
	}
	return out, nil
}

// EncodeEdges renders graph/edges.tsv.
func EncodeEdges(rows []Edge) []byte {
	out := make([][]string, len(rows))
	for i, r := range rows {
		out[i] = []string{r.Src, r.Rel, r.Dst, r.Meeting, r.Span.String()}
	}
	return WriteTSV(EdgesHeader, out)
}

// DecodeEdges parses graph/edges.tsv.
func DecodeEdges(data []byte) ([]Edge, error) {
	rows, err := ReadTSV(data, EdgesHeader)
	if err != nil {
		return nil, err
	}
	out := make([]Edge, 0, len(rows))
	for _, r := range rows {
		sp, err := ParseSpan(r[4])
		if err != nil {
			return nil, err
		}
		out = append(out, Edge{Src: r[0], Rel: r[1], Dst: r[2], Meeting: r[3], Span: sp})
	}
	return out, nil
}

// EncodeIndex renders INDEX.tsv.
func EncodeIndex(rows []IndexRow) []byte {
	out := make([][]string, len(rows))
	for i, r := range rows {
		out[i] = []string{r.ID, r.Date, r.Title, strconv.Itoa(r.Rev), FormatClock(r.DurationMS), joinList(r.People), joinList(r.Sources), r.Digest}
	}
	return WriteTSV(IndexHeader, out)
}

// DecodeIndex parses INDEX.tsv.
func DecodeIndex(data []byte) ([]IndexRow, error) {
	rows, err := ReadTSV(data, IndexHeader)
	if err != nil {
		return nil, err
	}
	out := make([]IndexRow, 0, len(rows))
	for _, r := range rows {
		rev, _ := strconv.Atoi(r[3])
		dur, _ := ParseClock(r[4])
		out = append(out, IndexRow{ID: r[0], Date: r[1], Title: r[2], Rev: rev, DurationMS: dur, People: splitList(r[5]), Sources: splitList(r[6]), Digest: r[7]})
	}
	return out, nil
}
