// Command bench measures what an agent has to read to answer questions about
// meetings, four ways: paste every transcript, grep the transcripts, seek
// alone, and the full codec (keyframe, then seek when the keyframe does not
// answer). It runs offline on synthetic meetings with known ground truth.
//
// It measures tokens and retrieval: whether the text the agent would read
// contains the evidence for the right answer. It does not run an agent, so
// it does not measure answer accuracy; see bench/README.md for that run.
//
//	go run ./bench -meetings 20 -questions 50 -out bench/results
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/doluz/meeting-codec/codec"
	"github.com/doluz/meeting-codec/format"
	"github.com/doluz/meeting-codec/internal/synth"
	"github.com/doluz/meeting-codec/seek/index"
	"github.com/doluz/meeting-codec/store"
	"github.com/doluz/meeting-codec/tokens"
)

// Question is one benchmark question with its ground truth.
type Question struct {
	Kind     string   `json:"kind"`
	Text     string   `json:"text"`
	Evidence []string `json:"evidence"` // lower-case phrases the reader must see; empty = "not found"
}

// Way is one way to answer, with what the agent reads.
type Result struct {
	Way      string             `json:"way"`
	Tokens   []int              `json:"-"`
	Hits     int                `json:"retrieved_n"`
	Median   int                `json:"median_tokens"`
	P90      int                `json:"p90_tokens"`
	Mean     float64            `json:"mean_tokens"`
	Share    float64            `json:"retrieved"`
	CILow    float64            `json:"retrieved_ci95_low"`
	CIHigh   float64            `json:"retrieved_ci95_high"`
	FitsCtx  float64            `json:"fits_200k"`
	PerKind  map[string]float64 `json:"per_kind"`
	LatencyM float64            `json:"p99_ms,omitempty"`
}

func main() {
	nMeetings := flag.Int("meetings", 20, "synthetic meetings")
	nQuestions := flag.Int("questions", 50, "questions")
	minutes := flag.Int("minutes", 30, "length of each meeting")
	budget := flag.Int("budget", 1500, "seek budget")
	seed := flag.Int64("seed", 42, "seed")
	out := flag.String("out", "", "folder for results.json and results.md (empty = stdout only)")
	show := flag.String("show", "", "print the seek output for questions of this kind (debugging)")
	keep := flag.String("keep", "", "build the memory in this folder and keep it (debugging)")
	session := flag.Int("session", 5, "questions per agent session: the keyframe is loaded once per session")
	perMeeting := flag.Float64("questions-per-meeting", 2, "questions asked per encoded meeting, to spread the one-time digest cost")
	noDigest := flag.Bool("no-digest", false, "do not apply digests: seek reads transcripts and outlines only (the spec's seek-alone baseline)")
	flag.Parse()

	ctx := context.Background()
	dir := *keep
	if dir == "" {
		d, err := os.MkdirTemp("", "mcodec-bench-")
		must(err)
		defer os.RemoveAll(d)
		dir = d
	}
	c, err := codec.Open(filepath.Join(dir, "mem"))
	must(err)
	ms := synth.Generate(*seed, *nMeetings, time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), *minutes)
	digestTokens := load(ctx, c, ms, !*noDigest)

	digestPerMeeting := digestTokens / max(1, len(ms))
	qs := questions(ms, *nQuestions, *seed)
	paste, pasteTexts := pasteAll(ms)
	keyframe, _ := c.Store.ReadFile(store.KeyframeFile)
	kfTokens := tokens.Estimate(string(keyframe))

	ways := []*Result{{Way: "paste"}, {Way: "grep"}, {Way: "seek"}, {Way: "codec"}, {Way: "codec-no-oracle"}, {Way: "codec-per-session"}, {Way: "codec-all-in"}}
	for _, w := range ways {
		w.PerKind = map[string]float64{}
	}
	kindN := map[string]int{}
	var lat []time.Duration
	fromKeyframe := 0
	for _, q := range qs {
		kindN[q.Kind]++
		// paste: every transcript in the window.
		record(ways[0], q, paste, tokens.Estimate(paste))
		// grep: lines with any content word of the question, with file names.
		g := grep(pasteTexts, q.Text)
		record(ways[1], q, g, tokens.Estimate(g))
		// seek alone.
		t0 := time.Now()
		_, s, err := c.Seek(plan(q.Text, *budget))
		lat = append(lat, time.Since(t0))
		must(err)
		record(ways[2], q, s, tokens.Estimate(s))
		if q.Kind == *show {
			fmt.Fprintf(os.Stderr, "Q: %s\nevidence: %q\nplan: %+v\n%s\n", q.Text, q.Evidence, plan(q.Text, *budget), s)
		}
		// full codec: the keyframe is in context; seek only when it does not answer.
		read := string(keyframe)
		if len(q.Evidence) == 0 || !found(read, q) {
			read += "\n" + s
		} else {
			fromKeyframe++
		}
		record(ways[3], q, read, tokens.Estimate(read))
		// codec without the oracle: an agent cannot know the keyframe holds the
		// evidence, so it reads the keyframe and always seeks.
		both := string(keyframe) + "\n" + s
		record(ways[4], q, both, tokens.Estimate(both))
		// The keyframe is loaded once per session, so each question carries
		// 1/session of it, plus its own seek (no oracle).
		perSession := tokens.Estimate(s) + kfTokens/max(1, *session)
		record(ways[5], q, both, perSession)
		// All in: per-session reads plus the one-time digest cost spread over
		// the questions asked per meeting.
		record(ways[6], q, both, perSession+int(float64(digestPerMeeting)/max(*perMeeting, 0.01)))
	}
	for _, w := range ways {
		finish(w, len(qs), kindN)
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	ways[2].LatencyM = float64(lat[len(lat)*99/100].Microseconds()) / 1000

	var hours float64
	for _, m := range ms {
		hours += float64(m.T.DurationMS()) / 3_600_000
	}
	size := folderSize(c.Store.Root)
	rep := report{
		Meetings: len(ms), Hours: hours, Questions: len(qs), Budget: *budget, KeyframeTokens: kfTokens, Session: *session, PerMeeting: *perMeeting, NoDigest: *noDigest,
		FromKeyframe: fromKeyframe, DigestTokensPerMeeting: digestTokens / max(1, len(ms)),
		BytesPerHour: int64(float64(size) / hours), Ways: ways, KindN: kindN,
	}
	md := rep.markdown()
	fmt.Print(md)
	if *out != "" {
		must(os.MkdirAll(*out, 0o755))
		name := fmt.Sprintf("results-%d", len(ms))
		data, _ := json.MarshalIndent(map[string]any{"report": rep, "questions": qs}, "", "  ")
		must(os.WriteFile(filepath.Join(*out, name+".json"), append(data, '\n'), 0o644))
		must(os.WriteFile(filepath.Join(*out, name+".md"), []byte(md), 0o644))
	}
}

// load encodes the meetings and applies their ground-truth digests, the way
// an agent would through the skill. It returns the tokens an agent spends to
// write the digests: reading each transcript.md plus writing the digest.
func load(ctx context.Context, c *codec.Codec, ms []*synth.Meeting, digests bool) int {
	var ts []*format.Transcript
	for _, m := range ms {
		ts = append(ts, m.T)
	}
	rep, err := c.Encode(ctx, codec.EncodeOptions{Transcripts: ts})
	must(err)
	ids := map[string]string{}
	for _, id := range rep.Meetings {
		data, err := c.Store.ReadFile(id + "/" + store.MetaFile)
		must(err)
		var m format.Meta
		must(json.Unmarshal(data, &m))
		ids[m.Sources[0].SourceID] = id
	}
	total := 0
	if !digests {
		return 0
	}
	for _, m := range ms {
		in := &codec.DigestInput{Meeting: ids[m.T.SourceID], By: "bench"}
		for _, r := range m.Digest() {
			in.Delta = append(in.Delta, codec.DigestRow{Kind: r[0], ID: r[1], Text: r[2], Owner: r[3], Due: r[4], Span: r[5]})
		}
		_, err := c.Apply(ctx, in)
		must(err)
		tr, _ := c.Store.ReadFile(in.Meeting + "/" + store.TranscriptFile)
		dj, _ := json.Marshal(in)
		total += tokens.Estimate(string(tr)) + tokens.Estimate(string(dj))
	}
	return total
}

var dateRe = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}\b`)

// plan turns a question into seek options the way the skill tells an agent
// to: a date becomes --from/--to, a known first name --person, and "exactly"
// --exact. The query keeps the question's own words.
func plan(q string, budget int) codec.SeekOptions {
	o := codec.SeekOptions{Query: q, Budget: budget}
	if d := dateRe.FindString(q); d != "" {
		o.From, o.To = d, d
	}
	for _, p := range synth.Cast {
		if strings.Contains(q, p.First+" ") {
			o.Person = p.First
			break
		}
	}
	o.Exact = strings.Contains(strings.ToLower(q), "exactly")
	return o
}

// questions builds the question set from the ground truth.
func questions(ms []*synth.Meeting, n int, seed int64) []Question {
	r := rand.New(rand.NewSource(seed))
	type dec struct {
		text, date, topic, quote string
	}
	latest := map[string]dec{}
	var all []dec
	owners := map[string]synth.Fact{}
	var quotes []Question
	for _, m := range ms {
		date := m.T.StartedAt.Format("2006-01-02")
		for _, f := range m.Facts {
			u := m.T.Utterances[f.Line]
			switch f.Kind {
			case format.KindDecision:
				d := dec{strings.ToLower(f.Text), date, f.Topic, u.Text}
				latest[f.Topic] = d
				all = append(all, d)
			case format.KindAction:
				owners[f.ID] = f
			case format.KindDone:
				delete(owners, f.ID)
			}
		}
		// A quote question must have one answer: the speaker said only one
		// line about that topic and word in the meeting.
		type said struct{ speaker, topic, word string }
		count := map[said]int{}
		parse := func(text string) (topic, word, value string, ok bool) {
			// "On <topic>, I looked at the <word> numbers and <value> could work, but I'm not sure."
			rest, ok1 := strings.CutPrefix(text, "On ")
			topic, rest, ok2 := strings.Cut(rest, ", I looked at the ")
			word, rest, ok3 := strings.Cut(rest, " numbers and ")
			value, _, ok4 := strings.Cut(rest, " could work")
			return topic, word, value, ok1 && ok2 && ok3 && ok4
		}
		for _, u := range m.T.Utterances {
			if topic, word, _, ok := parse(u.Text); ok {
				count[said{u.Speaker, topic, word}]++
			}
		}
		for _, u := range m.T.Utterances {
			topic, word, value, ok := parse(u.Text)
			if !ok || r.Intn(40) != 0 || count[said{u.Speaker, topic, word}] > 1 {
				continue
			}
			first := strings.Fields(u.Speaker)[0]
			quotes = append(quotes, Question{
				Kind:     "exact quote",
				Text:     fmt.Sprintf("What exactly did %s say about the %s %s numbers on %s?", first, topic, word, date),
				Evidence: []string{strings.ToLower(value + " could work")},
			})
		}
	}
	var qs []Question
	var topics []string
	for t := range latest {
		topics = append(topics, t)
	}
	sort.Strings(topics)
	for _, t := range topics {
		d := latest[t]
		qs = append(qs, Question{Kind: "current decision", Text: fmt.Sprintf("What is the current %s?", t), Evidence: []string{d.text}})
	}
	var ids []string
	for id := range owners {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		f := owners[id]
		obj := strings.TrimPrefix(f.Text, "Update the ")
		qs = append(qs, Question{Kind: "who owns", Text: fmt.Sprintf("Who has to update the %s for the %s, and by when?", obj, f.Topic), Evidence: []string{strings.ToLower(f.Owner), f.Due}})
	}
	// The same decision can be made more than once over many meetings, so
	// the question asks for the last time, and the evidence is that date.
	lastDate := map[string]string{}
	for _, d := range all {
		lastDate[d.text] = d.date
	}
	asked := map[string]bool{}
	for i := 0; i < len(all); i += 3 {
		d := all[i]
		if asked[d.text] {
			continue
		}
		asked[d.text] = true
		qs = append(qs, Question{Kind: "when decided", Text: fmt.Sprintf("When did we last decide that %s?", d.text), Evidence: []string{d.text, lastDate[d.text]}})
	}
	qs = append(qs, quotes...)
	for _, t := range []string{"office move", "company offsite", "kubernetes migration", "logo redesign", "parental leave policy", "coffee machine"} {
		qs = append(qs, Question{Kind: "not found", Text: fmt.Sprintf("What did we decide about the %s?", t)})
	}
	// A fixed mix: shuffle deterministically, keep n, keep every kind.
	r.Shuffle(len(qs), func(i, j int) { qs[i], qs[j] = qs[j], qs[i] })
	byKind := map[string][]Question{}
	var kinds []string
	for _, q := range qs {
		if _, ok := byKind[q.Kind]; !ok {
			kinds = append(kinds, q.Kind)
		}
		byKind[q.Kind] = append(byKind[q.Kind], q)
	}
	sort.Strings(kinds)
	var out []Question
	for len(out) < n {
		added := false
		for _, k := range kinds {
			if len(byKind[k]) > 0 && len(out) < n {
				out = append(out, byKind[k][0])
				byKind[k] = byKind[k][1:]
				added = true
			}
		}
		if !added {
			break
		}
	}
	return out
}

// found reports whether text holds every evidence phrase. A "not found"
// question is retrieved when nothing claims an answer: the reader must
// not see a decision about the subject.
func found(text string, q Question) bool {
	// The seek header repeats the question; it is not evidence.
	var keep []string
	for _, l := range strings.Split(text, "\n") {
		if !strings.HasPrefix(l, "seek \"") {
			keep = append(keep, l)
		}
	}
	low := strings.ToLower(strings.Join(keep, "\n"))
	if len(q.Evidence) == 0 {
		subj := strings.TrimSuffix(strings.TrimPrefix(q.Text, "What did we decide about the "), "?")
		return !strings.Contains(low, subj)
	}
	for _, e := range q.Evidence {
		if !strings.Contains(low, e) {
			return false
		}
	}
	return true
}

func record(w *Result, q Question, text string, n int) {
	w.Tokens = append(w.Tokens, n)
	if found(text, q) {
		w.Hits++
		w.PerKind[q.Kind]++
	}
}

func finish(w *Result, n int, kindN map[string]int) {
	s := append([]int(nil), w.Tokens...)
	sort.Ints(s)
	w.Median, w.P90 = s[len(s)/2], s[len(s)*9/10]
	sum, fits := 0, 0
	for _, t := range s {
		sum += t
		if t <= 200_000 {
			fits++
		}
	}
	w.Mean = float64(sum) / float64(len(s))
	w.Share = float64(w.Hits) / float64(n)
	w.CILow, w.CIHigh = wilson(w.Hits, n)
	w.FitsCtx = float64(fits) / float64(n)
	for k, v := range w.PerKind {
		w.PerKind[k] = v / float64(kindN[k])
	}
}

// pasteAll renders every transcript the way a user pastes it.
func pasteAll(ms []*synth.Meeting) (string, []string) {
	var all strings.Builder
	var per []string
	for _, m := range ms {
		var b strings.Builder
		fmt.Fprintf(&b, "%s — %s\n", m.T.Title, m.T.StartedAt.Format("2006-01-02 15:04"))
		for _, u := range m.T.Utterances {
			fmt.Fprintf(&b, "[%s] %s: %s\n", format.FormatClock(u.StartMS/1000*1000), u.Speaker, u.Text)
		}
		per = append(per, b.String())
		all.WriteString(b.String())
		all.WriteString("\n")
	}
	return all.String(), per
}

// grep returns every transcript line holding a content word of the question,
// prefixed by its meeting header, like `grep -i -e w1 -e w2 *.txt`.
func grep(texts []string, q string) string {
	words := map[string]bool{}
	for _, w := range strings.Fields(strings.ToLower(q)) {
		w = strings.Trim(w, "?,.!\"'")
		if len(w) >= 3 && !index.IsStopword(w) {
			words[w] = true
		}
	}
	var b strings.Builder
	for _, t := range texts {
		lines := strings.Split(t, "\n")
		for _, l := range lines[1:] {
			low := strings.ToLower(l)
			for w := range words {
				if strings.Contains(low, w) {
					b.WriteString(lines[0] + ": " + l + "\n")
					break
				}
			}
		}
	}
	return b.String()
}

func folderSize(root string) int64 {
	var n int64
	filepath.Walk(root, func(_ string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			n += info.Size()
		}
		return nil
	})
	return n
}

type report struct {
	Meetings               int            `json:"meetings"`
	Hours                  float64        `json:"hours"`
	Questions              int            `json:"questions"`
	Budget                 int            `json:"budget"`
	KeyframeTokens         int            `json:"keyframe_tokens"`
	Session                int            `json:"questions_per_session"`
	PerMeeting             float64        `json:"questions_per_meeting"`
	NoDigest               bool           `json:"no_digest"`
	FromKeyframe           int            `json:"answered_from_keyframe"`
	DigestTokensPerMeeting int            `json:"digest_tokens_per_meeting"`
	BytesPerHour           int64          `json:"bytes_per_hour"`
	Ways                   []*Result      `json:"ways"`
	KindN                  map[string]int `json:"questions_by_kind"`
}

func (r report) markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "## %s (%s), %d questions, seek budget %d", plural(r.Meetings, "meeting"), hours(r.Hours), r.Questions, r.Budget)
	if r.NoDigest {
		b.WriteString(", no digests (seek reads transcripts and outlines only)")
	}
	b.WriteString("\n\n")
	b.WriteString("Tokens are what the agent reads per question (estimated, see tokens/). Retrieved means that text holds the evidence for the right answer (for \"not found\" questions: claims no answer). It is an upper bound on accuracy, not accuracy.\n\n")
	b.WriteString("| Way | Median tokens | p90 tokens | vs paste | Retrieved | 95% CI | Fits 200k context |\n|---|---:|---:|---:|---:|---:|---:|\n")
	paste := r.Ways[0].Median
	for _, w := range r.Ways {
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %.0f%% | %.0f–%.0f%% | %.0f%% |\n", w.Way, num(w.Median), num(w.P90), ratio(paste, w.Median), w.Share*100, w.CILow*100, w.CIHigh*100, w.FitsCtx*100)
	}
	var kinds []string
	for k := range r.KindN {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	b.WriteString("\nRetrieved, by question kind:\n\n| Kind | n |")
	for _, w := range r.Ways {
		b.WriteString(" " + w.Way + " |")
	}
	b.WriteString("\n|---|---:|" + strings.Repeat("---:|", len(r.Ways)) + "\n")
	for _, k := range kinds {
		fmt.Fprintf(&b, "| %s | %d |", k, r.KindN[k])
		for _, w := range r.Ways {
			fmt.Fprintf(&b, " %.0f%% |", w.PerKind[k]*100)
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "\nKeyframe: %s tokens; %d of %d questions answered from it with no seek. Seek p99 %.1f ms (warm, in process). Writing digests costs about %s tokens per meeting, once (the agent reads transcript.md and writes the digest). Folder: %s KiB per hour of meetings.\n\nRows: codec = keyframe, plus seek only when the keyframe lacks the evidence (an oracle routing an agent cannot do; an upper bound). codec-no-oracle = keyframe + seek for every question. codec-per-session = seek + the keyframe spread over %d questions per session. codec-all-in = codec-per-session + the digest cost spread over %g questions per meeting. Retries and agent reasoning tokens are not counted.\n\n",
		num(r.KeyframeTokens), r.FromKeyframe, r.Questions, r.Ways[2].LatencyM, num(r.DigestTokensPerMeeting), num(int(r.BytesPerHour/1024)), r.Session, r.PerMeeting)
	return b.String()
}

func num(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// wilson returns the 95% Wilson score interval for k successes in n trials.
func wilson(k, n int) (float64, float64) {
	if n == 0 {
		return 0, 0
	}
	const z = 1.96
	p, nf := float64(k)/float64(n), float64(n)
	d := 1 + z*z/nf
	c := (p + z*z/(2*nf)) / d
	h := z * math.Sqrt(p*(1-p)/nf+z*z/(4*nf*nf)) / d
	return math.Max(0, c-h), math.Min(1, c+h)
}

func ratio(paste, n int) string {
	if n == 0 {
		return "-"
	}
	if n >= paste {
		return "1×"
	}
	return fmt.Sprintf("1/%.0f", float64(paste)/float64(n))
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		os.Exit(1)
	}
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func hours(h float64) string {
	if h < 10 {
		return fmt.Sprintf("%.1f hours", h)
	}
	return fmt.Sprintf("%.0f hours", h)
}
