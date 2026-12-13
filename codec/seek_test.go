package codec

import (
	"fmt"
	"strings"
	"testing"

	"github.com/doluz/meeting-codec/tokens"
)

func TestNarrowPicksBestLine(t *testing.T) {
	lines := []tline{
		{ms: 0, end: 4000, short: "A", text: "Next is the hiring plan."},
		{ms: 5000, end: 9000, short: "A", text: "On hiring plan, I looked at the recruiter numbers and one designer could work."},
		{ms: 10000, end: 14000, short: "B", text: "On hiring plan, I looked at the candidates numbers and two engineers could work."},
		{ms: 15000, end: 19000, short: "B", text: "Okay, decision: the hiring plan is no new hires."},
		{ms: 20000, end: 24000, short: "C", text: "Jade, can you update the job description by 2026-01-20?"},
		{ms: 25000, end: 29000, short: "A", text: "Yes, I'll take that."},
	}
	cases := []struct {
		name     string
		query    string
		speakers map[string]bool
		best     int64
		s, e     int64
	}{
		// "recruiter" is the rarest query word in the window.
		{"rare word wins", "what did they say about the hiring plan recruiter numbers", nil, 5000, 0, 14000},
		// A part of a date ("2026", "01") is not a match: only the whole date is.
		{"partial date ignored", "hiring plan recruiter numbers on 2026-01-09", nil, 5000, 0, 14000},
		{"whole date matches", "what is due on 2026-01-20", nil, 20000, 15000, 29000},
		// Two lines tie on words; the speaker the question is about wins.
		{"speaker breaks tie", "candidates numbers", map[string]bool{"B": true}, 10000, 5000, 19000},
		{"no match keeps window", "pricing page", nil, -1, 0, 29000},
	}
	for _, c := range cases {
		s, e, best := narrow(lines, 0, 29000, c.query, c.speakers)
		if best != c.best || s != c.s || e != c.e {
			t.Errorf("%s: narrow = %d-%d best %d, want %d-%d best %d", c.name, s, e, best, c.s, c.e, c.best)
		}
	}
}

func TestRenderStateSharesBudget(t *testing.T) {
	st := &State{AsOf: "2026-06-01", After: "m", Meetings: 300}
	for i := 1; i <= 200; i++ {
		st.Items = append(st.Items, Item{ID: fmt.Sprintf("A%d", i), Kind: "action", Status: "open",
			Text: "Update the pricing page copy for the new plan", Owner: "Ben", Due: "2026-06-10",
			Opened: "m@1:1:00-1:10", OpenedDate: "2026-05-01"})
	}
	for i := 1; i <= 15; i++ {
		st.Items = append(st.Items, Item{ID: fmt.Sprintf("D%d", i), Kind: "decision", Status: "standing",
			Text: fmt.Sprintf("Topic %d is settled", i), Opened: "m@1:2:00-2:10", OpenedDate: "2026-05-01"})
	}
	out := RenderState(st, RenderOptions{Budget: 2000, Today: "2026-06-01"})
	if n := tokens.Estimate(out); n > 2000 {
		t.Fatalf("state is %d tokens, budget 2000", n)
	}
	for _, want := range []string{"## Open actions", "## Standing decisions", "D1 · 2026-05-01 · m@1:2:00-2:10 │ Topic 1 is settled", "more (`mcodec state"} {
		if !strings.Contains(out, want) {
			t.Errorf("state lacks %q:\n%s", want, out)
		}
	}
	// All 15 decisions fit when the actions share the budget.
	if !strings.Contains(out, "D15 · 2026-05-01 · m@1:2:00-2:10 │ Topic 15 is settled") {
		t.Errorf("a long action list pushed decisions out:\n%s", out)
	}
}

func TestLiveMatches(t *testing.T) {
	st := &State{Items: []Item{
		{ID: "D1", Kind: "decision", Status: "reversed", Text: "The data retention is forever", OpenedDate: "2026-01-01"},
		{ID: "D2", Kind: "decision", Status: "standing", Text: "The data retention is 30 days", OpenedDate: "2026-03-01"},
		{ID: "D3", Kind: "decision", Status: "standing", Text: "The hiring plan is no new hires", OpenedDate: "2026-02-01"},
		{ID: "A1", Kind: "action", Status: "open", Text: "Update the retention docs", Person: "ben-kim", OpenedDate: "2026-03-02"},
	}}
	ids := func(items []*Item) string {
		var v []string
		for _, it := range items {
			v = append(v, it.ID)
		}
		return strings.Join(v, ",")
	}
	cases := []struct {
		query string
		focus map[string]bool
		want  string
	}{
		// The reversed decision is not live; the standing one is.
		{"What is the current data retention?", nil, "D2"},
		// One query word is not enough.
		{"retention", nil, ""},
		// Most query words must match: two of six is not enough.
		{"what exactly did Chloe say about the hiring plan recruiter numbers", nil, ""},
		{"hiring plan", nil, "D3"},
		// A person filter keeps only that person's items.
		{"update retention docs", map[string]bool{"ben-kim": true}, "A1"},
		{"data retention", map[string]bool{"ben-kim": true}, ""},
	}
	for _, c := range cases {
		if got := ids(liveMatches(st, c.query, c.focus, 3)); got != c.want {
			t.Errorf("liveMatches(%q) = %q, want %q", c.query, got, c.want)
		}
	}
}
