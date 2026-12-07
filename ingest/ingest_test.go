package ingest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/doluz/meeting-codec/format"
)

// u builds an expected utterance.
func u(speaker string, start, end int64, text string) format.Utterance {
	return format.Utterance{Speaker: speaker, StartMS: start, EndMS: end, Text: text}
}

func names(ps []format.Participant) []string {
	var out []string
	for _, p := range ps {
		s := p.Name
		if p.Email != "" {
			s += " <" + p.Email + ">"
		}
		out = append(out, s)
	}
	return out
}

// local is a time without a zone, read as the user's local time: what
// transcripts and file names mean when they give no zone.
func local(s string) time.Time {
	t, err := time.ParseInLocation("2006-01-02T15:04:05", s, time.Local)
	if err != nil {
		panic(err)
	}
	return t
}

func date(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func parseFixture(t *testing.T, name string) *format.Transcript {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	tr, err := Parse(name, data)
	if err != nil {
		t.Fatalf("Parse(%s): %v", name, err)
	}
	return tr
}

func TestDialects(t *testing.T) {
	cases := []struct {
		file         string
		want         []format.Utterance
		participants []string
		title        string
		started      time.Time
		language     string
	}{
		{
			file: "zoom.vtt",
			want: []format.Utterance{
				u("Ana Ruiz", 360, 3420, "We need to settle the annual discount."),
				u("Ben Kim", 3900, 6100, "I'd keep it at fifteen percent."),
				u("Ana Ruiz", 6500, 9000, "Okay. Fifteen it is, but only for annual plans."),
				u("Ben Kim", 62000, 64250, "Agreed."),
			},
			participants: []string{"Ana Ruiz", "Ben Kim"},
		},
		{
			file: "teams.vtt",
			want: []format.Utterance{
				u("Ana Ruiz", 1000, 4000, "We need to settle the annual discount."),
				u("Ben Kim", 4500, 7000, "I'd keep it at fifteen percent & no more."),
				u("Ana Ruiz", 7500, 10000, "Fine. Let's write it down."),
				u("Ben Kim", 10500, 12000, "Done."),
				u("Cara Diaz", 10500, 12000, "Thanks, both."),
			},
			participants: []string{"Ana Ruiz", "Ben Kim", "Cara Diaz"},
			language:     "en-US",
		},
		{
			file: "sample.srt",
			want: []format.Utterance{
				u("Ana Ruiz", 1000, 3500, "Welcome to the pricing review."),
				u("Ben Kim", 4000, 6000, "Thanks for having me."),
				u("Ana Ruiz", 6500, 9000, "Shall we start?"),
				u("Ben Kim", 6500, 9000, "Yes, let's go."),
				u("Cara Diaz", 9500, 12000, "I have the numbers."),
				u("", 12500, 14000, "[Music]"),
				u("Ana Ruiz", 14500, 16000, "Great, thank you."),
			},
			participants: []string{"Ana Ruiz", "Ben Kim", "Cara Diaz"},
		},
		{
			file: "otter.txt",
			want: []format.Utterance{
				u("Ana Ruiz", 3000, 12000, "We need to settle the annual discount. It has been open for weeks."),
				u("Ben Kim", 12000, 65000, "I'd keep it at fifteen percent."),
				u("Ana Ruiz", 65000, 3730000, "Agreed."),
				u("Unknown Speaker", 3730000, 3730800, "Next topic."),
			},
			participants: []string{"Ana Ruiz", "Ben Kim", "Unknown Speaker"},
			title:        "Pricing review",
		},
		{
			file: "meet.txt",
			want: []format.Utterance{
				u("Ana Ruiz", 0, 10000, "We need to settle the annual discount."),
				u("Ben Kim", 10000, 20000, "I'd keep it at fifteen percent."),
				u("Ana Ruiz", 20000, 30000, "Fine."),
				u("Ben Kim", 30000, 60000, "Next topic is the roadmap. continuing the same thought."),
				u("Ana Ruiz", 60000, 61200, "Let's wrap up."),
			},
			participants: []string{"Ana Ruiz", "Ben Kim"},
			title:        "Pricing review",
			started:      local("2026-11-04T00:00:00"),
		},
		{
			file: "timed.txt",
			want: []format.Utterance{
				u("Ana Ruiz", 5000, 9000, "Morning, everyone."),
				u("Ben Kim", 9000, 15000, "Morning."),
				u("Ana Ruiz", 15000, 21000, "First item is the API."),
				u("Cara Diaz", 21000, 30000, "I can take it."),
				u("Ben Kim", 30000, 41000, "Sounds good. which is fine by me."),
				u("", 41000, 43000, "No speaker on this line."),
			},
			participants: []string{"Ana Ruiz", "Ben Kim", "Cara Diaz"},
			title:        "Design sync",
			started:      local("2026-11-04T00:00:00"),
		},
		{
			file: "speakers.txt",
			want: []format.Utterance{
				u("Ana", 0, 1600, "Can everyone hear me?"),
				u("Ben", 1600, 2000, "Yes."),
				u("Ana", 2000, 4000, "Good. Let's start with pricing."),
				u("Ben", 4000, 5600, "I'd keep fifteen percent."),
			},
			participants: []string{"Ana", "Ben"},
		},
		{
			file: "speakerless.txt",
			want: []format.Utterance{
				u("", 0, 4800, "We reviewed the pricing page and agreed to keep the annual discount."),
				u("", 4800, 14400, "Next we looked at the roadmap. The API work moves to Q2. Note: this paragraph has a colon but is not a speaker line."),
				u("", 14400, 17600, "Finally, the team will meet again on Friday."),
			},
		},
		{
			file: "transcript.md",
			want: []format.Utterance{
				u("Ana Ruiz", 5000, 12000, "We need to settle the annual discount."),
				u("Ben Kim", 12000, 63000, "I'd keep it at fifteen percent."),
				u("Ana Ruiz", 63000, 100000, "Agreed."),
				u("Speaker 3", 100000, 3729000, "Can I add something?"),
				u("Ben Kim", 3729000, 3750000, "Next topic."),
			},
			participants: []string{"Ana Ruiz", "Ben Kim", "Speaker 3"},
			title:        "Pricing review",
			started:      local("2026-11-04T00:00:00"),
		},
		{
			file: "bold.md",
			want: []format.Utterance{
				u("Ana Ruiz", 0, 2000, "Let's look at the roadmap."),
				u("Ben Kim", 2000, 6400, "The API ships in Q2. It depends on the auth work."),
				u("Cara Diaz", 6400, 7200, "Any risks?"),
				u("Ben Kim", 7200, 8800, "Only the auth work."),
			},
			participants: []string{"Ana Ruiz", "Ben Kim", "Cara Diaz"},
			title:        "Roadmap sync",
			started:      local("2026-11-05T00:00:00"),
		},
		{
			file: "bold_timed.md",
			want: []format.Utterance{
				u("Ana Ruiz", 5000, 12000, "Let's look at the roadmap."),
				u("Ben Kim", 12000, 62000, "The API ships in Q2."),
				u("Ana Ruiz", 62000, 62400, "Good."),
			},
			participants: []string{"Ana Ruiz", "Ben Kim"},
		},
		{
			file: "overlap.vtt",
			want: []format.Utterance{
				u("Ana", 1000, 5000, "I think we should"),
				u("Cara", 2000, 3000, "Wait."),
				u("Ben", 3000, 4000, "Sorry, go ahead."),
				u("Ana", 3000, 6000, "ship on Friday."),
			},
			participants: []string{"Ana", "Cara", "Ben"},
		},
		{
			file: "missing_speakers.vtt",
			want: []format.Utterance{
				u("Ana", 1000, 2000, "Hello."),
				u("", 2500, 4000, "Is anyone there?"),
				u("Ben", 4500, 6000, "Yes, I'm here."),
				u("", 6500, 8000, "Anonymous voice tag."),
				u("Ana", 8500, 9000, "Good."),
			},
			participants: []string{"Ana", "Ben"},
		},
		{
			file: "multilingual.vtt",
			want: []format.Utterance{
				u("田中", 1000, 3000, "来週リリースします。"),
				u("Lucía", 3500, 6000, "Perfecto, ¿y el precio?"),
				u("田中", 6500, 8000, "価格は据え置きです。"),
			},
			participants: []string{"田中", "Lucía"},
		},
		{
			file: "codec.json",
			want: []format.Utterance{
				u("Ana Ruiz", 5000, 9000, "We need to settle the annual discount."),
				u("Ben Kim", 9500, 12000, "I'd keep it at fifteen percent."),
			},
			participants: []string{"Ana Ruiz <ana@example.com>", "Ben Kim", "Dee Silent"},
			title:        "Pricing review",
			started:      date("2026-11-04T10:00:00Z"),
			language:     "en",
		},
		{
			file: "meetstream_words.json",
			want: []format.Utterance{
				u("Alice", 500, 3200, "Hello everyone."),
				u("Bob", 3500, 5000, "Hi Alice."),
				u("Alice", 7000, 8250, "Let's begin."),
				u("", 9000, 10000, "Unknown voice."),
			},
			participants: []string{"Alice", "Bob"},
			started:      date("2026-11-04T10:00:00Z"),
			language:     "en",
		},
		{
			file: "meetstream_segments.json",
			want: []format.Utterance{
				u("Alice", 500, 3200, "Hello everyone."),
				u("Bob", 3500, 5000, "Hi Alice."),
				u("Alice", 40000, 41000, "Thank you."),
			},
			participants: []string{"Alice", "Bob"},
			started:      date("2026-11-04T10:00:00Z"),
		},
		{
			file: "fireflies.json",
			want: []format.Utterance{
				u("Ana Ruiz", 1200, 3400, "Let's start."),
				u("Ben Kim", 3600, 4900, "Sounds good."),
				u("", 5000, 6000, "Who said that?"),
			},
			participants: []string{"Ana Ruiz <ana@example.com>", "Ben Kim", "Eve Quiet <eve@example.com>", "ben@example.com <ben@example.com>"},
			title:        "Weekly sync",
			started:      time.UnixMilli(1730700000000).UTC(),
		},
		{
			file: "generic.json",
			want: []format.Utterance{
				{Speaker: "Lucía", Email: "lucia@example.com", StartMS: 1000, EndMS: 2500, Text: "Empezamos."},
				u("Marco", 3000, 61000, "Vale."),
				u("Lucía", 61000, 64000, "Siguiente punto."),
			},
			participants: []string{"Lucía <lucia@example.com>", "Marco"},
			title:        "Ops review",
			language:     "es",
		},
	}
	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			tr := parseFixture(t, c.file)
			if !reflect.DeepEqual(tr.Utterances, c.want) {
				t.Errorf("utterances:\n got  %+v\n want %+v", tr.Utterances, c.want)
			}
			if got := names(tr.Participants); !reflect.DeepEqual(got, c.participants) {
				t.Errorf("participants = %q, want %q", got, c.participants)
			}
			if tr.Title != c.title {
				t.Errorf("title = %q, want %q", tr.Title, c.title)
			}
			if !tr.StartedAt.Equal(c.started) {
				t.Errorf("started = %v, want %v", tr.StartedAt, c.started)
			}
			if tr.Language != c.language {
				t.Errorf("language = %q, want %q", tr.Language, c.language)
			}
			if len(tr.Payload) == 0 || !json.Valid(tr.Payload) {
				t.Errorf("payload is not valid JSON: %.80s", tr.Payload)
			}
			// The transcript must encode: Payload is embedded raw.
			if _, err := json.Marshal(tr); err != nil {
				t.Errorf("marshal: %v", err)
			}
		})
	}
}

func TestFirefliesMeta(t *testing.T) {
	tr := parseFixture(t, "fireflies.json")
	if tr.URL != "https://app.fireflies.ai/view/ff-1" {
		t.Errorf("url = %q", tr.URL)
	}
}

func TestCodecJSONKeepsSource(t *testing.T) {
	tr := parseFixture(t, "codec.json")
	if tr.Source != "meetstream" || tr.SourceID != "bot-123" {
		t.Errorf("source = %q/%q", tr.Source, tr.SourceID)
	}
}

func TestPayload(t *testing.T) {
	text := []byte("\xef\xbb\xbfAna: Hi.\r\nBen: Hello.\r\n")
	tr, err := Parse("call.txt", text)
	if err != nil {
		t.Fatal(err)
	}
	var s string
	if err := json.Unmarshal(tr.Payload, &s); err != nil || s != string(text) {
		t.Errorf("text payload = %s (%v), want the verbatim input as a JSON string", tr.Payload, err)
	}
	if len(tr.Utterances) != 2 || tr.Utterances[1].Text != "Hello." {
		t.Errorf("CRLF/BOM input parsed as %+v", tr.Utterances)
	}

	raw := []byte(`[{"speaker":"A","text":"Hi.","start":1}]`)
	tr, err = Parse("x.json", append([]byte("\xef\xbb\xbf"), raw...))
	if err != nil {
		t.Fatal(err)
	}
	if string(tr.Payload) != string(raw) {
		t.Errorf("JSON payload = %s, want %s", tr.Payload, raw)
	}
}

// TestCodecMarkdownRoundTrip checks that the transcript.md parser is lossless
// for speaker and start time: rendering the parsed utterances back in the
// same layout reproduces the body lines.
func TestCodecMarkdownRoundTrip(t *testing.T) {
	src := `# Pricing review
2026-11-04 · rev 2 · 52:10
speakers: A=Ana Ruiz · B=Ben Kim · C=Speaker 3

## 0:00
A :05 We need to settle the annual discount.
B :12 I'd keep it at fifteen percent.
## 1:00
A :03 Agreed.
## 1:02:00
B :09 Next topic.
`
	tr, err := Parse("transcript.md", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	short := map[string]string{"Ana Ruiz": "A", "Ben Kim": "B", "Speaker 3": "C"}
	var b strings.Builder
	minute := int64(-1)
	for _, x := range tr.Utterances {
		if m := x.StartMS / 60000; m != minute {
			minute = m
			b.WriteString("## " + format.FormatClock(m*60000) + "\n")
		}
		fmt.Fprintf(&b, "%s :%02d %s\n", short[x.Speaker], x.StartMS%60000/1000, x.Text)
	}
	want := src[strings.Index(src, "## 0:00"):]
	if b.String() != want {
		t.Errorf("round trip:\n%s\nwant:\n%s", b.String(), want)
	}
}

func TestGenericJSONVariants(t *testing.T) {
	cases := []struct {
		name, in string
		want     []format.Utterance
		started  time.Time
	}{
		{
			name: "clock strings",
			in:   `[{"name":"Ana","text":"Hi.","start":"00:00:02","end":"00:00:04"},{"name":"Ben","text":"Hello there.","start":"00:01:02.500"}]`,
			want: []format.Utterance{u("Ana", 2000, 4000, "Hi."), u("Ben", 62500, 63300, "Hello there.")},
		},
		{
			name:    "epoch ms and numeric speakers",
			in:      `{"results":{"utterances":[{"speaker":1,"words":"Second.","timestamp":1762250405500},{"speaker":0,"words":"First one.","timestamp":1762250400000}]}}`,
			want:    []format.Utterance{u("Speaker 0", 0, 5500, "First one."), u("Speaker 1", 5500, 5900, "Second.")},
			started: time.UnixMilli(1762250400000).UTC(),
		},
		{
			name: "seconds offsets",
			in:   `{"segments":[{"speaker":"Ana","text":"One.","offset":1.5,"end":2},{"speaker":"Ben","text":"Two.","offset":2.25,"end":3}]}`,
			want: []format.Utterance{u("Ana", 1500, 2000, "One."), u("Ben", 2250, 3000, "Two.")},
		},
		{
			name: "no times",
			in:   `{"transcript":[{"speaker":"Ana","text":"One two three."},{"speaker":"Ben","text":"Four."}]}`,
			want: []format.Utterance{u("Ana", 0, 1200, "One two three."), u("Ben", 1200, 1600, "Four.")},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tr, err := Parse("x.json", []byte(c.in))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(tr.Utterances, c.want) {
				t.Errorf("got  %+v\nwant %+v", tr.Utterances, c.want)
			}
			if !tr.StartedAt.Equal(c.started) {
				t.Errorf("started = %v, want %v", tr.StartedAt, c.started)
			}
		})
	}
}

func TestJSONErrors(t *testing.T) {
	for _, c := range []struct{ name, in string }{
		{"x.json", `{"foo": 1}`},
		{"x.json", `[1, 2, 3]`},
		{"x.json", `[{"title": "no text here"}]`},
		{"x.json", `{"broken": `},
		{"x.json", `42`},
		{"empty.vtt", "  \n\n"},
	} {
		if _, err := Parse(c.name, []byte(c.in)); err == nil {
			t.Errorf("Parse(%s, %q) succeeded, want an error", c.name, c.in)
		}
	}
	_, err := Parse("x.json", []byte(`{"foo": 1}`))
	if err == nil || !strings.Contains(err.Error(), "no recognizable transcript") {
		t.Errorf("error = %v, want a clear message", err)
	}
}

// TestContentSniffing checks that the content wins over a wrong extension.
func TestContentSniffing(t *testing.T) {
	vtt, _ := os.ReadFile(filepath.Join("testdata", "zoom.vtt"))
	tr, err := Parse("export.txt", vtt)
	if err != nil || len(tr.Utterances) != 4 || tr.Utterances[0].Speaker != "Ana Ruiz" {
		t.Errorf("vtt in .txt: %+v %v", tr, err)
	}
	js, _ := os.ReadFile(filepath.Join("testdata", "meetstream_segments.json"))
	tr, err = Parse("download", js)
	if err != nil || len(tr.Utterances) != 3 {
		t.Errorf("json without extension: %+v %v", tr, err)
	}
	srt, _ := os.ReadFile(filepath.Join("testdata", "sample.srt"))
	tr, err = Parse("", srt)
	if err != nil || len(tr.Utterances) != 7 {
		t.Errorf("srt without name: %+v %v", tr, err)
	}
	md, _ := os.ReadFile(filepath.Join("testdata", "otter.txt"))
	tr, err = Parse("notes.md", md)
	if err != nil || len(tr.Utterances) != 4 || tr.Utterances[3].Speaker != "Unknown Speaker" {
		t.Errorf("otter text in .md: %+v %v", tr, err)
	}
}

// TestProseIsNotSpeakers checks that "Word: text" lines in ordinary notes do
// not become speakers.
func TestProseIsNotSpeakers(t *testing.T) {
	cases := []string{
		"Agenda: pricing and roadmap.\n\nWe talked about pricing for a long time. The team agreed: no change.\n\nThe roadmap moves to Q2.\n",
		"Priority: high\nTeam: Core\nArea: Billing\nRisk: low\nBudget: 10k\nRegion: EU\nTier: gold\nPlan: annual\n",
		"Ratio was 10:30 at the time.\nWe met at 9:15 and left at 10:00.\nSee https://example.com/x for more.\n",
	}
	for _, in := range cases {
		tr, err := Parse("notes.txt", []byte(in))
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range tr.Utterances {
			if x.Speaker != "" {
				t.Errorf("prose %q produced speaker %q", in, x.Speaker)
			}
		}
	}
}

func TestSpeakerName(t *testing.T) {
	good := []string{"Ana", "Ana Ruiz", "Dr. Ana Ruiz", "J. R. Smith", "Speaker 2", "田中", "O'Neil", "Ana Ruiz (Acme)", "ana@example.com"}
	bad := []string{"", "The plan", "We", "This is a very long sentence that goes on", "One two three four five", "Note", "http", "10", "Ana, Ben", "Why?", "Ana and Ben"}
	for _, s := range good {
		if _, ok := speakerName(s); !ok {
			t.Errorf("speakerName(%q) = false, want true", s)
		}
	}
	for _, s := range bad {
		if _, ok := speakerName(s); ok {
			t.Errorf("speakerName(%q) = true, want false", s)
		}
	}
}

func TestParseFile(t *testing.T) {
	dir := t.TempDir()
	vtt, err := os.ReadFile(filepath.Join("testdata", "zoom.vtt"))
	if err != nil {
		t.Fatal(err)
	}
	meet, err := os.ReadFile(filepath.Join("testdata", "meet.txt"))
	if err != nil {
		t.Fatal(err)
	}
	mtime := date("2026-10-01T08:00:00Z")
	cases := []struct {
		file    string
		data    []byte
		title   string
		started time.Time
	}{
		{"2026-11-04_1030 pricing-review.vtt", vtt, "Pricing review", local("2026-11-04T10:30:00")},
		{"2026-11-04T0915_weekly_sync.vtt", vtt, "Weekly sync", local("2026-11-04T09:15:00")},
		{"standup-notes-2026-11-05.vtt", vtt, "Standup notes", local("2026-11-05T00:00:00")},
		{"customer call.vtt", vtt, "Customer call", mtime},
		{"export.txt", meet, "Pricing review", local("2026-11-04T00:00:00")},
		{"2026-11-04_1400 export.txt", meet, "Pricing review", local("2026-11-04T14:00:00")},
	}
	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			path := filepath.Join(dir, c.file)
			if err := os.WriteFile(path, c.data, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, mtime, mtime); err != nil {
				t.Fatal(err)
			}
			tr, err := ParseFile(path)
			if err != nil {
				t.Fatal(err)
			}
			abs, _ := filepath.Abs(path)
			if tr.Source != "file" || tr.SourceID != abs || tr.SourceRev != format.HashText(string(c.data)) {
				t.Errorf("source = %q %q %q", tr.Source, tr.SourceID, tr.SourceRev)
			}
			if tr.Title != c.title {
				t.Errorf("title = %q, want %q", tr.Title, c.title)
			}
			if !tr.StartedAt.Equal(c.started) {
				t.Errorf("started = %v, want %v", tr.StartedAt, c.started)
			}
		})
	}
	if _, err := ParseFile(filepath.Join(dir, "missing.vtt")); err == nil {
		t.Error("ParseFile on a missing file succeeded")
	}
}

func TestNameMeta(t *testing.T) {
	cases := []struct {
		stem, title string
		hasDate     bool
	}{
		{"2026-11-04 Pricing Review", "Pricing Review", true},
		{"pricing_review_2026-11-04", "Pricing review", true},
		{"q3-planning-2026-11-04-notes", "Q3 planning 2026 11 04 notes", true},
		{"retro", "Retro", false},
		{"2026-11-04", "", true},
	}
	for _, c := range cases {
		title, at, _ := nameMeta(c.stem)
		if title != c.title || at.IsZero() == c.hasDate {
			t.Errorf("nameMeta(%q) = %q, %v; want %q, date %v", c.stem, title, at, c.title, c.hasDate)
		}
	}
}

func TestWordCount(t *testing.T) {
	cases := map[string]int{
		"":                1,
		"one two three":   3,
		"来週リリースします。":      5,
		"東京 office opens": 3,
	}
	for in, want := range cases {
		if got := wordCount(in); got != want {
			t.Errorf("wordCount(%q) = %d, want %d", in, got, want)
		}
	}
}

// checkInvariants verifies what every successful parse guarantees.
func checkInvariants(t *testing.T, tr *format.Transcript) {
	t.Helper()
	for i, x := range tr.Utterances {
		if strings.TrimSpace(x.Text) == "" || x.Text != strings.TrimSpace(x.Text) {
			t.Fatalf("utterance %d has untrimmed or empty text %q", i, x.Text)
		}
		if x.EndMS < x.StartMS {
			t.Fatalf("utterance %d ends before it starts: %+v", i, x)
		}
		if i > 0 && tr.Utterances[i-1].StartMS > x.StartMS {
			t.Fatalf("utterances not sorted at %d", i)
		}
	}
	if !json.Valid(tr.Payload) {
		t.Fatalf("payload is not valid JSON")
	}
}

// TestTruncatedInputs parses every fixture cut at many offsets: malformed
// input may fail, but it must never panic or break the invariants.
func TestTruncatedInputs(t *testing.T) {
	entries, err := os.ReadDir("testdata")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join("testdata", e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for cut := 0; cut <= len(data); cut++ {
			tr, err := Parse(e.Name(), data[:cut])
			if err == nil {
				checkInvariants(t, tr)
			}
		}
	}
}

func FuzzParse(f *testing.F) {
	entries, err := os.ReadDir("testdata")
	if err != nil {
		f.Fatal(err)
	}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join("testdata", e.Name()))
		if err != nil {
			f.Fatal(err)
		}
		f.Add(e.Name(), data)
	}
	f.Fuzz(func(t *testing.T, name string, data []byte) {
		if tr, err := Parse(name, data); err == nil {
			checkInvariants(t, tr)
		}
	})
}
