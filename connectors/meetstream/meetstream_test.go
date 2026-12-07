package meetstream

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/doluz/meeting-codec/connectors/internal/core"
	"github.com/doluz/meeting-codec/format"
)

func read(t *testing.T, parts ...string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(append([]string{"testdata"}, parts...)...))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseTranscriptSegmentListFromMock(t *testing.T) {
	us, _, _, err := ParseTranscript(read(t, "mock", "transcript_segments.json"))
	if err != nil {
		t.Fatal(err)
	}
	want := []format.Utterance{
		{Speaker: "Jane Smith", StartMS: 2000, EndMS: 9500, Text: "Can everyone hear me? Let's start with the launch plan."},
		{Speaker: "Ravi Kumar", StartMS: 9500, EndMS: 17200, Text: "Yes. The CLI release candidate is ready for testing on Thursday."},
		{Speaker: "Jane Smith", StartMS: 17200, EndMS: 21800, Text: "Good. Who owns the harness run?"},
		{Speaker: "Ana Lopez", StartMS: 21800, EndMS: 21800, Text: "I do. I will send the scores on Friday."},
	}
	if len(us) != len(want) {
		t.Fatalf("got %d utterances: %+v", len(us), us)
	}
	for i := range want {
		if us[i] != want[i] {
			t.Errorf("utterance %d = %+v, want %+v", i, us[i], want[i])
		}
	}
}

func TestParseTranscriptParticipantKeyed(t *testing.T) {
	us, lang, _, err := ParseTranscript(read(t, "docs", "transcript_participant_keyed.json"))
	if err != nil {
		t.Fatal(err)
	}
	if lang != "en" || len(us) != 3 {
		t.Fatalf("lang %q, utterances %+v", lang, us)
	}
	if us[1] != (format.Utterance{Speaker: "Bob", StartMS: 3600, EndMS: 8400, Text: "Thanks Alice. I have the numbers ready."}) {
		t.Errorf("utterance 1 = %+v", us[1])
	}
}

func TestParseTranscriptWordLevelEntriesAndAbsoluteStart(t *testing.T) {
	body := []byte(`[
	 {"participant":{"id":100,"name":"Alice"},"words":[
	   {"text":"Hello","start_timestamp":{"relative":1.0},"end_timestamp":{"relative":1.4}},
	   {"text":"there.","start_timestamp":{"relative":1.5},"end_timestamp":{"relative":1.9}}]},
	 {"speaker":"Bob","transcript":"","words":[{"word":"ok","punctuated_word":"Okay.","start":2.0,"end":2.3}],
	  "start_time":2.0,"absolute_start_time":"2026-12-03T15:00:02Z"},
	 {"speaker":3,"transcript":"   "}
	]`)
	us, _, t0, err := ParseTranscript(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(us) != 2 || us[0].Text != "Hello there." || us[0].StartMS != 1000 || us[0].EndMS != 1900 {
		t.Fatalf("utterances %+v", us)
	}
	if us[1].Speaker != "Bob" || us[1].Text != "Okay." || us[1].EndMS != 2300 {
		t.Errorf("segment from words: %+v", us[1])
	}
	if got := t0.Format("2006-01-02T15:04:05Z"); got != "2026-12-03T15:00:00Z" {
		t.Errorf("meeting start %s", got)
	}
	if _, _, _, err := ParseTranscript([]byte(`{"message":"x"}`)); err == nil {
		t.Errorf("object body parsed as a transcript")
	}
}

func TestNormalizeBase(t *testing.T) {
	for in, want := range map[string]string{
		"http://127.0.0.1:4010":            "http://127.0.0.1:4010/api/v1",
		"http://127.0.0.1:4010/":           "http://127.0.0.1:4010/api/v1",
		"http://127.0.0.1:4010/api/v1/":    "http://127.0.0.1:4010/api/v1",
		"https://api.meetstream.ai/api/v1": "https://api.meetstream.ai/api/v1",
	} {
		if got := normalizeBase(in); got != want {
			t.Errorf("normalizeBase(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBaseURLFromEnv(t *testing.T) {
	t.Setenv(EnvBaseURL, "http://127.0.0.1:4010")
	c, err := New(core.Config{APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	if c.c.BaseURL != "http://127.0.0.1:4010/api/v1" {
		t.Errorf("base %q", c.c.BaseURL)
	}
	if _, err := New(core.Config{}); err == nil {
		t.Errorf("New without a key succeeded")
	}
}

// TestFetchStatuses uses bodies captured from meetstream mock for 202 and
// 422 (scenario transcript-failed) and the by-bot 404 of a streaming-only bot.
func TestFetchStatuses(t *testing.T) {
	mux := http.NewServeMux()
	serve := func(status int, body []byte) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status); w.Write(body) }
	}
	mux.HandleFunc("/api/v1/bots/b1/detail", serve(200, read(t, "mock", "detail_processing.json")))
	mux.HandleFunc("/api/v1/transcript/tr-busy/get_transcript", serve(202, read(t, "mock", "transcript_202.json")))
	mux.HandleFunc("/api/v1/transcript/tr-fail/get_transcript", serve(422, read(t, "mock", "transcript_422.json")))
	mux.HandleFunc("/api/v1/transcript/tr-none/get_transcript", serve(409, []byte(`{"code":"TRANSCRIPTION_NOT_ENABLED","message":"Transcription was not enabled for this bot."}`)))
	mux.HandleFunc("/api/v1/bots/b1/get_transcript", serve(404, []byte(`{"message":"No transcript found for this bot"}`)))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c, err := New(core.Config{APIKey: "k", BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for rev, want := range map[string]error{
		"tr-busy@processing": core.ErrNotReady,
		"tr-fail@failed":     core.ErrFailed,
		"tr-none@ready":      core.ErrFailed,
	} {
		if _, err := c.Fetch(ctx, core.Ref{SourceID: "b1", SourceRev: rev}); !errors.Is(err, want) {
			t.Errorf("rev %s: err %v, want %v", rev, err, want)
		}
	}
	// No transcript id anywhere: the by-bot path answers 404, so none exists.
	c2, _ := New(core.Config{APIKey: "k", BaseURL: srv.URL})
	mux.HandleFunc("/api/v1/bots/b2/detail", serve(200, read(t, "mock", "detail_joining.json")))
	if _, err := c2.Fetch(ctx, core.Ref{SourceID: "b2", SourceRev: "@ready"}); err == nil {
		t.Errorf("by-bot fetch with no route succeeded")
	}
	mux.HandleFunc("/api/v1/bots/b2/get_transcript", serve(404, []byte(`{"message":"No transcript found for this bot"}`)))
	if _, err := c2.Fetch(ctx, core.Ref{SourceID: "b2", SourceRev: "@ready"}); !errors.Is(err, core.ErrFailed) {
		t.Errorf("streaming-only bot: err %v, want ErrFailed", err)
	}
}

func TestPhase(t *testing.T) {
	for _, tc := range []struct{ ts, bot, want string }{
		{"Success", "Done", "ready"},
		{"completed", "MediaProcessing", "ready"},
		{"Processing", "MediaProcessing", "processing"},
		{"failed", "Done", "failed"},
		{"", "Done", "ready"},
		{"", "MediaExpired", "ready"},
		{"", "Stopped", "processing"},
	} {
		if got := phase(tc.ts, tc.bot); got != tc.want {
			t.Errorf("phase(%q, %q) = %q, want %q", tc.ts, tc.bot, got, tc.want)
		}
	}
}

func TestParseWebhookCapturedLifecycle(t *testing.T) {
	for file, want := range map[string]WebhookEvent{
		"webhook_bot_joining.json":          {Kind: KindStatus, BotID: "mock-0001-232230", Event: "bot.joining", Status: "Joining"},
		"webhook_bot_recording.json":        {Kind: KindStatus, BotID: "mock-0001-232230", Event: "bot.recording", Status: "Recording"},
		"webhook_bot_stopped.json":          {Kind: KindStatus, BotID: "mock-0001-232230", Event: "bot.stopped", Status: "Stopped"},
		"webhook_bot_done.json":             {Kind: KindStatus, BotID: "mock-0001-232230", Event: "bot.done", Status: "Done"}, // no bot_status in the body
		"webhook_audio_processed.json":      {Kind: KindOther, BotID: "mock-0001-232230", Event: "audio.processed"},
		"webhook_transcription_failed.json": {Kind: KindOther, BotID: "mock-0001-232353", Event: "transcription.failed"},
	} {
		got, err := ParseWebhook(read(t, "mock", file))
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if got.Kind != want.Kind || got.BotID != want.BotID || got.Event != want.Event || got.Status != want.Status || got.Time.IsZero() {
			t.Errorf("%s = %+v, want %+v", file, got, want)
		}
	}
	got, _ := ParseWebhook([]byte(`{"event":"bot.stopped","bot_event":"bot.notallowed","bot_id":"b","status_code":500,"timestamp":"2026-06-16T06:28:14.445Z"}`))
	if got.Kind != KindStatus || got.Status != "NotAllowed" || got.Event != "bot.notallowed" {
		t.Errorf("notallowed terminal: %+v", got)
	}
	got, _ = ParseWebhook([]byte(`{"event":"participant_events.leave","timestamp":"2026-05-26T10:11:14.990Z","data":{"data":{"action":"leave"},"bot":{"id":"b9","metadata":{}}}}`))
	if got.Kind != KindOther || got.BotID != "b9" {
		t.Errorf("participant event: %+v", got)
	}
	if _, err := ParseWebhook([]byte(`[1]`)); err == nil {
		t.Errorf("array body parsed")
	}
}

func TestParseWebhookCapturedLive(t *testing.T) {
	interim, err := ParseWebhook(read(t, "mock", "live_raw_interim.json"))
	if err != nil {
		t.Fatal(err)
	}
	final, _ := ParseWebhook(read(t, "mock", "live_raw_final.json"))
	if interim.Kind != KindTranscript || len(interim.Utterances) != 1 || len(final.Utterances) != 1 {
		t.Fatalf("interim %+v final %+v", interim, final)
	}
	iu, fu := interim.Utterances[0], final.Utterances[0]
	if iu.Final || !fu.Final || iu.Speaker != "Jane Smith" || fu.Text != "Can everyone hear me? Let's start with the launch plan." {
		t.Errorf("interim %+v final %+v", iu, fu)
	}
	if iu.Timed || iu.StartMS != 0 || interim.Time.IsZero() {
		t.Errorf("mock chunks carry no word timings: %+v at %v", iu, interim.Time)
	}
	if iu.ID == fu.ID || iu.ID == "" {
		t.Errorf("ids interim %q final %q", iu.ID, fu.ID)
	}
	again, _ := ParseWebhook(read(t, "mock", "live_raw_final.json"))
	if again.Utterances[0].ID != fu.ID {
		t.Errorf("id is not stable across redelivery")
	}

	sentence, _ := ParseWebhook(read(t, "mock", "live_sentence.json"))
	if u := sentence.Utterances[0]; !u.Final || u.ID != "mock-0005-232412:turn:1" {
		t.Errorf("sentence chunk %+v", u)
	}
	word, _ := ParseWebhook(read(t, "mock", "live_word_level.json"))
	if u := word.Utterances[0]; !u.Final || u.Text != "Can" {
		t.Errorf("word_level chunk %+v", u)
	}

	timed, _ := ParseWebhook(read(t, "docs", "live_sentence_words.json"))
	if u := timed.Utterances[0]; !u.Timed || u.StartMS != 2000 || u.EndMS != 2940 || !u.Final || u.ID != "8ceabf49-d392-4c04-8e91-bd9601a0df6e:turn:4" {
		t.Errorf("docs sentence chunk %+v", u)
	}
	raw, _ := ParseWebhook(read(t, "docs", "live_raw_words_interim.json"))
	if u := raw.Utterances[0]; u.Final || u.StartMS != 26136 || u.EndMS != 27100 || u.Speaker != "Alex Rivera" {
		t.Errorf("docs raw chunk %+v", u)
	}
	empty, _ := ParseWebhook([]byte(`{"bot_id":"b","speakerName":"Unknown","transcript":"","utterance":"","words":[],"is_final":false,"transcription_mode":"raw"}`))
	if empty.Kind != KindTranscript || len(empty.Utterances) != 0 {
		t.Errorf("empty chunk %+v", empty)
	}
}

func TestParseListenLines(t *testing.T) {
	f, err := os.Open(filepath.Join("testdata", "mock", "listen.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	counts := map[string]int{}
	finals := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		ev, err := ParseListenLine(sc.Bytes())
		if err != nil {
			t.Fatalf("line %q: %v", sc.Text(), err)
		}
		counts[ev.Kind]++
		for _, u := range ev.Utterances {
			if u.Final {
				finals++
			}
		}
	}
	// 2 bots: 8 + 9 lifecycle lines, 8 live chunks (4 final), 1 transcription.processed.
	if counts[KindStatus] != 14 || counts[KindTranscript] != 8 || counts[KindTranscriptionReady] != 1 || counts[KindOther] != 2 || finals != 4 {
		t.Errorf("kinds %v, finals %d", counts, finals)
	}

	body := bytes.TrimSpace(read(t, "mock", "live_raw_final.json"))
	for _, line := range [][]byte{
		append(append([]byte(`{"received_at":"2026-12-07T17:52:31Z","path":"/webhook","body":`), body...), '}'),
		[]byte(`{"payload":` + strconvQuote(string(body)) + `}`),
	} {
		ev, err := ParseListenLine(line)
		if err != nil || ev.Kind != KindTranscript || len(ev.Utterances) != 1 || !ev.Utterances[0].Final {
			t.Errorf("wrapped line %s: %+v %v", line, ev, err)
		}
	}
	for _, line := range []string{
		`{"forward_to":"","local_url":"http://127.0.0.1:3333/webhook","public_url":"","tunnel":""}`,
		`listening on 127.0.0.1:3333`,
		``,
	} {
		if _, err := ParseListenLine([]byte(line)); !errors.Is(err, ErrNotEvent) {
			t.Errorf("%q: err %v, want ErrNotEvent", line, err)
		}
	}
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
