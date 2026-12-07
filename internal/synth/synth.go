// Package synth generates deterministic synthetic meetings for tests and the
// benchmark: a recurring cast, recurring topics, decisions that are later
// reversed, actions that are later done, and the ground truth for each.
package synth

import (
	"fmt"
	"math/rand"
	"strings"
	"time"

	"github.com/doluz/meeting-codec/format"
)

// Person is one member of the cast.
type Person struct{ Name, First, Email string }

// Cast is the recurring set of people.
var Cast = []Person{
	{"Ana Ruiz", "Ana", "ana@example.com"}, {"Ben Kim", "Ben", "ben@example.com"},
	{"Chloe Park", "Chloe", "chloe@example.com"}, {"Dev Patel", "Dev", "dev@example.com"},
	{"Eva Novak", "Eva", "eva@example.com"}, {"Femi Adeyemi", "Femi", "femi@example.com"},
	{"Gus Lindqvist", "Gus", "gus@example.com"}, {"Hana Sato", "Hana", "hana@example.com"},
	{"Ivan Petrov", "Ivan", "ivan@example.com"}, {"Jade Wong", "Jade", "jade@example.com"},
	{"Kofi Mensah", "Kofi", "kofi@example.com"}, {"Lena Fischer", "Lena", "lena@example.com"},
}

// Topic is a recurring subject with a decision variable.
type Topic struct {
	Name    string   // "annual discount"
	Values  []string // values a decision can set
	Objects []string // things an action can be about
	Words   []string // extra vocabulary
}

// Topics are the recurring subjects.
var Topics = []Topic{
	{"annual discount", []string{"10 percent", "15 percent", "20 percent", "25 percent"}, []string{"pricing page", "discount FAQ"}, []string{"prospects", "billing", "renewal"}},
	{"launch date", []string{"March 3", "March 17", "April 7", "April 21"}, []string{"launch checklist", "press list"}, []string{"announcement", "beta", "waitlist"}},
	{"hiring plan", []string{"two engineers", "three engineers", "one designer", "no new hires"}, []string{"job description", "interview loop"}, []string{"candidates", "recruiter", "offer"}},
	{"security audit", []string{"Vanta", "Drata", "an outside firm", "an internal review"}, []string{"audit scope", "evidence folder"}, []string{"controls", "SOC 2", "pentest"}},
	{"onboarding flow", []string{"three steps", "five steps", "a single page", "a guided tour"}, []string{"onboarding mockups", "welcome email"}, []string{"activation", "signup", "tutorial"}},
	{"support SLA", []string{"4 hours", "8 hours", "24 hours", "one business day"}, []string{"SLA policy", "escalation runbook"}, []string{"tickets", "on-call", "customers"}},
	{"data retention", []string{"30 days", "90 days", "one year", "forever"}, []string{"retention policy", "deletion job"}, []string{"GDPR", "storage", "backups"}},
	{"API rate limit", []string{"100 requests per minute", "600 requests per minute", "1000 requests per minute", "no limit"}, []string{"rate limit docs", "429 handling"}, []string{"throttling", "quota", "abuse"}},
	{"mobile app", []string{"React Native", "Flutter", "native Swift", "a web wrapper"}, []string{"mobile prototype", "app store listing"}, []string{"iOS", "Android", "push"}},
	{"partner program", []string{"20 percent revenue share", "30 percent revenue share", "a flat referral fee", "no program"}, []string{"partner agreement", "partner portal"}, []string{"agencies", "resellers", "referrals"}},
	{"design system", []string{"Tailwind", "our own tokens", "Material", "Radix"}, []string{"component library", "token audit"}, []string{"buttons", "typography", "spacing"}},
	{"analytics dashboard", []string{"Metabase", "Looker", "a custom React page", "PostHog"}, []string{"dashboard spec", "metrics list"}, []string{"retention", "funnel", "cohorts"}},
	{"billing migration", []string{"Stripe Billing", "Chargebee", "Paddle", "staying on invoices"}, []string{"migration plan", "billing export"}, []string{"invoices", "subscriptions", "dunning"}},
	{"localization", []string{"Spanish first", "German first", "Japanese first", "no localization"}, []string{"translation brief", "string freeze"}, []string{"locales", "translators", "i18n"}},
	{"incident review", []string{"a weekly review", "a review after every outage", "a monthly review", "no reviews"}, []string{"postmortem template", "status page"}, []string{"outage", "root cause", "pager"}},
}

// Fact is one ground-truth item a meeting created or closed.
type Fact struct {
	Kind, ID, Text, Owner, Due string
	Topic                      string
	Line                       int // index of the utterance that states it
	Lines                      int // how many utterances it spans
}

// Meeting is one synthetic meeting and its ground truth.
type Meeting struct {
	T     *format.Transcript
	Facts []Fact
}

// Digest returns the meeting's facts as delta rows (kind id text owner due
// span) with spans as transcript line labels.
func (m *Meeting) Digest() [][6]string {
	var out [][6]string
	us := m.T.Utterances
	for _, f := range m.Facts {
		a := us[f.Line].StartMS
		b := us[min(f.Line+f.Lines-1, len(us)-1)].StartMS
		span := format.FormatClock(a/1000*1000) + "-" + format.FormatClock(b/1000*1000)
		out = append(out, [6]string{f.Kind, f.ID, f.Text, f.Owner, f.Due, span})
	}
	return out
}

var filler = []string{
	"Okay, let's get going.", "Can everyone hear me?", "Sorry, I was on mute.",
	"Let me share my screen.", "Good point.", "Yeah, that makes sense.",
	"I think we covered that last time.", "Quick update from my side.",
	"Let's move on.", "Anything else on this?", "Um, so, I mean, we could try that.",
	"I'll keep it short.", "Right, right.", "Thanks, that's helpful.",
}

// Generate returns n meetings starting on start, deterministic for a seed.
// Each meeting runs about minutes long.
func Generate(seed int64, n int, start time.Time, minutes int) []*Meeting {
	r := rand.New(rand.NewSource(seed))
	type open struct {
		id, topic, owner, obj string
	}
	var actions []open
	decided := map[string]string{} // topic -> decision id
	value := map[string]string{}
	nA, nD, nQ := 0, 0, 0
	var out []*Meeting
	day := start
	for i := 0; i < n; i++ {
		for day.Weekday() == time.Saturday || day.Weekday() == time.Sunday {
			day = day.AddDate(0, 0, 1)
		}
		at := time.Date(day.Year(), day.Month(), day.Day(), 9+r.Intn(8), []int{0, 30}[r.Intn(2)], 0, 0, time.UTC)
		day = day.AddDate(0, 0, 1)
		// Attendees: 3-5 people.
		perm := r.Perm(len(Cast))
		att := []Person{}
		for _, k := range perm[:3+r.Intn(3)] {
			att = append(att, Cast[k])
		}
		tps := r.Perm(len(Topics))[:2+r.Intn(2)]
		name := Topics[tps[0]].Name
		title := strings.ToUpper(name[:1]) + name[1:] + " sync"
		m := &Meeting{T: &format.Transcript{
			Source: "synth", SourceID: fmt.Sprintf("synth-%04d", i), SourceRev: "1", Title: title,
			StartedAt: at, Language: "en",
		}}
		for _, p := range att {
			m.T.Participants = append(m.T.Participants, format.Participant{Name: p.Name, Email: p.Email})
		}
		var ms int64 = 2000 + int64(r.Intn(3000))
		say := func(p Person, text string) int {
			words := len(strings.Fields(text))
			dur := int64(words)*int64(330+r.Intn(120)) + 600
			m.T.Utterances = append(m.T.Utterances, format.Utterance{Speaker: p.Name, Email: p.Email, StartMS: ms, EndMS: ms + dur, Text: text})
			ms += dur + int64(200+r.Intn(900))
			return len(m.T.Utterances) - 1
		}
		pick := func() Person { return att[r.Intn(len(att))] }
		budget := int64(minutes) * 60_000
		say(att[0], filler[0])
		// Close some open actions owned by attendees.
		for k := 0; k < len(actions); k++ {
			a := actions[k]
			owner := personByFirst(a.owner)
			if !attends(att, owner) || r.Intn(3) == 0 {
				continue
			}
			l := say(owner, fmt.Sprintf("Update on %s: the %s is done, I shared it yesterday.", a.topic, a.obj))
			m.Facts = append(m.Facts, Fact{Kind: format.KindDone, ID: a.id, Text: "Done: " + a.obj, Topic: a.topic, Line: l, Lines: 1})
			actions = append(actions[:k], actions[k+1:]...)
			k--
		}
		for _, ti := range tps {
			tp := Topics[ti]
			lead := pick()
			say(lead, fmt.Sprintf("Next is the %s. We need to settle it today.", tp.Name))
			for k := 0; k < 3+r.Intn(4); k++ {
				p := pick()
				w := tp.Words[r.Intn(len(tp.Words))]
				v := tp.Values[r.Intn(len(tp.Values))]
				say(p, fmt.Sprintf("On %s, I looked at the %s numbers and %s could work, but I'm not sure.", tp.Name, w, v))
				if r.Intn(3) == 0 {
					say(pick(), filler[r.Intn(len(filler))])
				}
			}
			v := tp.Values[r.Intn(len(tp.Values))]
			for v == value[tp.Name] {
				v = tp.Values[r.Intn(len(tp.Values))]
			}
			dl := say(lead, fmt.Sprintf("Okay, decision: the %s is %s.", tp.Name, v))
			say(pick(), "Agreed.")
			if old, ok := decided[tp.Name]; ok {
				m.Facts = append(m.Facts, Fact{Kind: format.KindReverse, ID: old, Text: fmt.Sprintf("Changed from %s", value[tp.Name]), Topic: tp.Name, Line: dl, Lines: 2})
			}
			nD++
			id := fmt.Sprintf("D%d", nD)
			decided[tp.Name], value[tp.Name] = id, v
			m.Facts = append(m.Facts, Fact{Kind: format.KindDecision, ID: id, Text: fmt.Sprintf("The %s is %s", tp.Name, v), Topic: tp.Name, Line: dl, Lines: 2})
			if r.Intn(2) == 0 {
				owner := pick()
				for owner.Name == lead.Name && len(att) > 1 {
					owner = pick()
				}
				obj := tp.Objects[r.Intn(len(tp.Objects))]
				due := at.AddDate(0, 0, 3+r.Intn(10)).Format("2006-01-02")
				al := say(lead, fmt.Sprintf("%s, can you update the %s by %s?", owner.First, obj, due))
				say(owner, "Yes, I'll take that.")
				nA++
				aid := fmt.Sprintf("A%d", nA)
				actions = append(actions, open{aid, tp.Name, owner.First, obj})
				m.Facts = append(m.Facts, Fact{Kind: format.KindAction, ID: aid, Text: "Update the " + obj, Owner: owner.First, Due: due, Topic: tp.Name, Line: al, Lines: 2})
			}
			if r.Intn(4) == 0 {
				q := pick()
				ql := say(q, fmt.Sprintf("Open question: does the %s change affect existing customers?", tp.Name))
				nQ++
				m.Facts = append(m.Facts, Fact{Kind: format.KindQuestion, ID: fmt.Sprintf("Q%d", nQ), Text: fmt.Sprintf("Does the %s change affect existing customers?", tp.Name), Owner: q.First, Topic: tp.Name, Line: ql, Lines: 1})
			}
		}
		for ms < budget {
			p := pick()
			tp := Topics[tps[r.Intn(len(tps))]]
			say(p, fmt.Sprintf("Another thought on the %s: the %s side needs more %s before we commit.", tp.Name, tp.Words[r.Intn(len(tp.Words))], tp.Words[r.Intn(len(tp.Words))]))
			if r.Intn(2) == 0 {
				say(pick(), filler[r.Intn(len(filler))])
			}
		}
		say(att[0], "Thanks everyone, that's it for today.")
		out = append(out, m)
	}
	return out
}

func personByFirst(first string) Person {
	for _, p := range Cast {
		if p.First == first {
			return p
		}
	}
	return Person{Name: first, First: first}
}

func attends(att []Person, p Person) bool {
	for _, a := range att {
		if a.Name == p.Name {
			return true
		}
	}
	return false
}
