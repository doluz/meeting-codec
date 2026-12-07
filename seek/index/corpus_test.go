package index

import (
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"strings"
	"time"
)

// corpus generates synthetic meetings for performance tests: about 60
// windows of about 150 words, 10 outline rows and 8 delta items per meeting.
// Words follow a Zipf distribution over a vocabulary of real business words
// (the head) and generated words (the tail); about 45% of the words of a
// window are stopwords. Each meeting has a few bursty topic words, and rare
// terms are planted in a few known meetings.
type corpus struct {
	seed      uint64
	meetings  int
	vocab     []string
	cdf       []float64
	stop      []string
	people    []string
	rare      []string
	rareHomes map[string][]int // rare term -> meeting indexes
}

var headWords = strings.Fields(`pricing customer roadmap launch budget revenue churn discount contract
renewal enterprise onboarding migration release feature bug deadline hiring forecast pipeline quota
deal partner integration security compliance audit dashboard metrics retention growth campaign
marketing sales support ticket escalation latency outage incident postmortem deploy staging production
database schema api endpoint webhook billing invoice payment subscription trial upgrade downgrade
quarter target goal milestone sprint backlog estimate scope risk dependency blocker owner action
decision question followup review approval legal procurement vendor cost margin infrastructure cloud
storage compute network bandwidth recording transcript summary meeting calendar agenda notes
analytics experiment cohort funnel conversion signup activation engagement feedback survey interview
design prototype mockup research persona journey workflow automation template report spreadsheet
budgeting headcount offsite training documentation handoff testing regression coverage refactor
performance scaling capacity region latency throughput cache queue worker scheduler cron alert pager`)

var corpusStopwords = strings.Fields(`the and to we that it is of a so i you this for on be but with just
yeah um they have was are think not like what know going there can if do about will at or get all
right one would our me my some because then really go out up how when no okay`)

var syllables = strings.Fields(`ka lo mi ne ru ta vo shi pe da gu ri zo ba fe ki mo nu sa te
po ha ji ku le ma ni ro su ti wa yo ze bi cu di fo ga hi`)

func newCorpus(meetings int, seed uint64) *corpus {
	c := &corpus{seed: seed, meetings: meetings, stop: corpusStopwords, rareHomes: map[string][]int{}}
	seen := map[string]bool{}
	for _, w := range headWords {
		if !seen[w] {
			seen[w] = true
			c.vocab = append(c.vocab, w)
		}
	}
	// Generated tail words: 2 or 3 syllables, unique by construction.
	ns := len(syllables)
	for k := 0; len(c.vocab) < 30000; k++ {
		var b strings.Builder
		n := k
		parts := 2
		if k >= ns*ns {
			parts, n = 3, k-ns*ns
		}
		for p := 0; p < parts; p++ {
			b.WriteString(syllables[n%ns])
			n /= ns
		}
		if w := b.String(); !seen[w] {
			seen[w] = true
			c.vocab = append(c.vocab, w)
		}
	}
	// Zipf-Mandelbrot weights.
	c.cdf = make([]float64, len(c.vocab))
	sum := 0.0
	for r := range c.vocab {
		sum += 1 / math.Pow(float64(r)+2.7, 1.07)
		c.cdf[r] = sum
	}
	for r := range c.cdf {
		c.cdf[r] /= sum
	}
	first := []string{"Alice", "Bob", "Carol", "Dan", "Erin", "Frank", "Grace", "Heidi", "Ivan", "Judy", "Ken", "Liam",
		"Mona", "Nate", "Olga", "Priya", "Quinn", "Raj", "Sara", "Tom", "Uma", "Vic", "Wen", "Xena", "Yuki", "Zoe"}
	last := []string{"Ng", "Smith", "Okafor", "Lee", "Garcia"}
	for i := 0; i < 60; i++ {
		c.people = append(c.people, first[i%len(first)]+" "+last[i%len(last)])
	}
	// Planted rare terms, each in 1 to 4 known meetings.
	rng := rand.New(rand.NewPCG(seed, 99))
	for i := 0; i < 80; i++ {
		term := fmt.Sprintf("zq%sx%d", syllables[i%ns], i)
		c.rare = append(c.rare, term)
		for k := 0; k < 1+i%4; k++ {
			c.rareHomes[term] = append(c.rareHomes[term], rng.IntN(meetings))
		}
	}
	return c
}

func (c *corpus) word(rng *rand.Rand) string {
	return c.vocab[sort.SearchFloat64s(c.cdf, rng.Float64())]
}

func (c *corpus) date(i int) string {
	base := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	return base.AddDate(0, 0, i*700/c.meetings).Format("2006-01-02")
}

func (c *corpus) meetingID(i int) string {
	return fmt.Sprintf("%s-%s-%04d", c.date(i), c.vocab[i%len(headWords)], i)
}

// meeting returns the docs of meeting i. The same i always gives the same docs.
func (c *corpus) meeting(i int) []Doc {
	rng := rand.New(rand.NewPCG(c.seed, uint64(i)+1))
	id, date := c.meetingID(i), c.date(i)
	attendees := make([]string, 3+rng.IntN(4))
	for k := range attendees {
		attendees[k] = c.people[rng.IntN(len(c.people))]
	}
	topics := make([]string, 5)
	for k := range topics {
		topics[k] = c.vocab[300+rng.IntN(3000)]
	}
	var planted []string
	for _, term := range c.rare {
		for _, h := range c.rareHomes[term] {
			if h == i {
				planted = append(planted, term)
			}
		}
	}
	text := func(words int) string {
		var b strings.Builder
		for w := 0; w < words; w++ {
			if w > 0 {
				b.WriteByte(' ')
			}
			switch x := rng.Float64(); {
			case x < 0.45:
				b.WriteString(c.stop[rng.IntN(len(c.stop))])
			case x < 0.50:
				b.WriteString(topics[rng.IntN(len(topics))])
			default:
				b.WriteString(c.word(rng))
			}
		}
		return b.String()
	}
	nWin := 50 + rng.IntN(21)
	docs := make([]Doc, 0, nWin+18)
	for w := 0; w < nWin; w++ {
		t := text(120 + rng.IntN(61))
		if len(planted) > 0 && w == 7 {
			t += " " + strings.Join(planted, " ")
		}
		speakers := []string{attendees[rng.IntN(len(attendees))], attendees[rng.IntN(len(attendees))]}
		docs = append(docs, Doc{Meeting: id, Date: date, Kind: KindWindow, StartMS: int64(w) * 60000, EndMS: int64(w+1) * 60000,
			People: uniqueLabels(speakers), Text: t, Ref: fmt.Sprintf("|%s/%d", id, w)})
	}
	for o := 0; o < 10; o++ {
		start := int64(o) * int64(nWin) * 6000
		docs = append(docs, Doc{Meeting: id, Date: date, Kind: KindOutline, StartMS: start, EndMS: start + 360000,
			People: uniqueLabels(attendees[:2]), Text: topics[o%5] + " " + text(8), Ref: fmt.Sprintf("|%s/o%d", id, o)})
	}
	kinds := []string{"action", "decision", "question", "risk"}
	for d := 0; d < 8; d++ {
		owner := attendees[rng.IntN(len(attendees))]
		t := kinds[d%4] + " " + text(12) + " " + owner
		if len(planted) > 0 && d == 2 {
			t += " " + planted[0]
		}
		start := int64(rng.IntN(nWin)) * 60000
		docs = append(docs, Doc{Meeting: id, Date: date, Kind: KindDelta, StartMS: start, EndMS: start + 30000,
			People: []string{owner}, Text: t, Ref: fmt.Sprintf("D%d|%s/%d", d, id, start)})
	}
	return docs
}

func uniqueLabels(in []string) []string {
	var out []string
	for _, s := range in {
		dup := false
		for _, o := range out {
			dup = dup || o == s
		}
		if !dup {
			out = append(out, s)
		}
	}
	return out
}

// benchQuery is a generated query; homes lists the meetings that must appear
// when the query is a planted rare term.
type benchQuery struct {
	q     Query
	kind  string
	homes []int
}

// queries returns n varied queries: head terms (long postings), mixes of
// head and mid terms, rare planted terms, phrases taken from a window,
// filters (people, meetings, dates, kinds), boosts and stopword-only
// listings.
func (c *corpus) queries(n int) []benchQuery {
	rng := rand.New(rand.NewPCG(c.seed, 7))
	head := func() string { return c.vocab[rng.IntN(30)] }
	mid := func() string { return c.vocab[30+rng.IntN(2000)] }
	person := func() string { return c.people[rng.IntN(len(c.people))] }
	out := make([]benchQuery, 0, n)
	for i := 0; i < n; i++ {
		var bq benchQuery
		switch i % 10 {
		case 0:
			bq = benchQuery{q: Query{Text: head()}, kind: "head"}
		case 1:
			bq = benchQuery{q: Query{Text: head() + " " + mid()}, kind: "head+mid"}
		case 2:
			bq = benchQuery{q: Query{Text: mid() + " " + mid() + " " + mid()}, kind: "3 mid"}
		case 3:
			term := c.rare[rng.IntN(len(c.rare))]
			bq = benchQuery{q: Query{Text: term}, kind: "rare", homes: c.rareHomes[term]}
		case 4:
			term := c.rare[rng.IntN(len(c.rare))]
			bq = benchQuery{q: Query{Text: "what about " + term + " " + head()}, kind: "rare+head"}
		case 5:
			m := c.meeting(rng.IntN(c.meetings))
			words := strings.Fields(m[rng.IntN(20)].Text)
			k := rng.IntN(len(words) - 4)
			bq = benchQuery{q: Query{Text: strings.Join(words[k:k+4], " ")}, kind: "phrase"}
		case 6:
			bq = benchQuery{q: Query{Text: head() + " " + head(), People: []string{person(), strings.ToLower(person())}}, kind: "people"}
		case 7:
			from := c.date(rng.IntN(c.meetings / 2))
			bq = benchQuery{q: Query{Text: mid() + " " + head(), From: from, To: c.date(c.meetings - 1 - rng.IntN(c.meetings/4)), Kinds: []Kind{KindDelta, KindOutline}}, kind: "dates+kinds"}
		case 8:
			bq = benchQuery{q: Query{Text: "what did they say", People: []string{person()}, Limit: 40}, kind: "listing"}
		case 9:
			ms := []string{c.meetingID(rng.IntN(c.meetings)), c.meetingID(rng.IntN(c.meetings))}
			bq = benchQuery{q: Query{Text: head() + " " + mid() + " " + mid() + " " + head() + " " + mid(), Boost: []string{person()}, Meetings: ms, Limit: 40}, kind: "5 terms+meetings"}
		}
		out = append(out, bq)
	}
	return out
}
