package index

import (
	"reflect"
	"strings"
	"testing"
)

func TestTokenizeBasics(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"The pricing of the Plans", []string{"price", "plan"}},
		{"Revenue grew 15% in Q1", []string{"revenu", "grew", "15", "q1"}},
		{"We will NOT ship; no, never.", []string{"not", "ship", "no", "never"}},
		{"Alice's plan isn't ready, we'll see. Don't!", []string{"alic", "plan", "isnt", "ready", "see", "dont"}},
		{"it’s Bob’s call", []string{"bob", "call"}},
		{"follow-up e-mail v2.0", []string{"follow", "e", "mail", "v2", "0"}},
		{"ÉCOLE Straße café", []string{"école", "straße", "café"}},
		{"Ｑ１ ｒｅｖｉｅｗ", []string{"q1", "review"}},
		{"um, uh, yeah okay so the API", []string{"api"}},
		{"'quoted' rock 'n' roll", []string{"quot", "rock", "n", "roll"}},
	}
	for _, c := range cases {
		if got := Tokenize(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("Tokenize(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestTokenizeCJK(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"会议室", []string{"会议", "议室"}},
		{"会", []string{"会"}},
		{"Q1会议 预算", []string{"q1", "会议", "预算"}},
		{"東京タワーへ", []string{"東京", "京タ", "タワ", "ワー", "ーへ"}},
		{"회의록 검토", []string{"회의", "의록", "검토"}},
		{"价格2026年", []string{"价格", "2026", "年"}},
		{"pricing价格review", []string{"price", "价格", "review"}},
	}
	for _, c := range cases {
		if got := Tokenize(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("Tokenize(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestTokenizeLongToken(t *testing.T) {
	long := strings.Repeat("x", 200)
	got := Tokenize(long)
	if len(got) != 1 || len(got[0]) != maxTokenBytes {
		t.Fatalf("long token: got %d tokens, len %d", len(got), len(got[0]))
	}
	// A multi-byte run is cut at a rune boundary.
	got = Tokenize(strings.Repeat("é", 100))
	if len(got) != 1 || len(got[0]) > maxTokenBytes || !strings.HasPrefix(strings.Repeat("é", 100), got[0]) {
		t.Fatalf("long rune token: %q", got)
	}
}

func TestStopwords(t *testing.T) {
	for _, w := range []string{"the", "and", "would", "yeah", "um", "we", "it"} {
		if !IsStopword(w) {
			t.Errorf("IsStopword(%q) = false", w)
		}
	}
	for _, w := range []string{"no", "not", "never", "nor", "pricing", "price", "q1", "15"} {
		if IsStopword(w) {
			t.Errorf("IsStopword(%q) = true", w)
		}
	}
	if n := len(stopwords); n < 140 || n > 200 {
		t.Errorf("stopword list has %d words, want about 150", n)
	}
}

func TestStem(t *testing.T) {
	cases := map[string]string{
		"policies": "policy", "classes": "class", "boxes": "box", "matches": "match", "status": "status",
		"analysis": "analysis", "news": "news", "series": "series", "ties": "tie", "movies": "movi",
		"meeting": "meet", "meetings": "meet", "shipping": "ship", "shipped": "ship", "planning": "plan",
		"pricing": "price", "priced": "price", "making": "make", "hoping": "hope", "hopping": "hop",
		"agreed": "agre", "needed": "need", "need": "need", "proceed": "proceed", "applied": "apply",
		"tried": "try", "quickly": "quick", "easily": "easy", "really": "real", "probably": "probabl",
		"apply": "apply", "reply": "reply", "family": "family", "early": "early", "monthly": "month",
		"controlled": "control", "install": "instal", "adding": "add", "add": "add", "staffing": "staff",
		"embedding": "embed", "embeds": "embed", "morning": "morning", "mornings": "morning",
		"q1": "q1", "2026": "2026", "café": "café", "go": "go", "use": "us", "using": "us",
	}
	for in, want := range cases {
		if got := Stem(in); got != want {
			t.Errorf("Stem(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestStemGroups checks that the inflections of a word meet at one stem and
// that some look-alike words stay apart.
func TestStemGroups(t *testing.T) {
	groups := [][]string{
		{"price", "prices", "priced", "pricing"},
		{"ship", "ships", "shipped", "shipping"},
		{"decide", "decides", "decided", "deciding"},
		{"release", "releases", "released", "releasing"},
		{"use", "uses", "used", "using"},
		{"plan", "plans", "planned", "planning"},
		{"meet", "meets", "meeting", "meetings"},
		{"policy", "policies"},
		{"match", "matches", "matched", "matching"},
		{"agree", "agrees", "agreed", "agreeing"},
		{"update", "updates", "updated", "updating"},
		{"change", "changes", "changed", "changing"},
		{"cache", "caches", "cached", "caching"},
		{"schedule", "schedules", "scheduled", "scheduling"},
		{"control", "controls", "controlled", "controlling"},
		{"add", "adds", "added", "adding"},
		{"stop", "stops", "stopped", "stopping"},
		{"make", "makes", "making"},
		{"hope", "hopes", "hoped", "hoping"},
		{"issue", "issues", "issued"},
		{"apply", "applies", "applied", "applying"},
		{"copy", "copies", "copied", "copying"},
		{"staff", "staffed", "staffing"},
		{"focus", "focused", "focuses", "focusing"},
		{"process", "processes", "processed", "processing"},
		{"embed", "embeds", "embedded", "embedding", "embeddings"},
		{"close", "closes", "closed", "closing"},
		{"hire", "hires", "hired", "hiring"},
		{"complete", "completed", "completely"},
		{"quarter", "quarterly"},
		{"movie", "movies"},
		{"create", "creates", "created", "creating"},
		{"enable", "enables", "enabled", "enabling"},
		{"debug", "debugging", "debugged"},
		{"onboard", "onboarding", "onboarded"},
		{"deploy", "deploys", "deployed", "deploying"},
		{"value", "values", "valued"},
		{"database", "databases"},
		{"size", "sizes", "sizing"},
	}
	for _, g := range groups {
		want := Stem(g[0])
		for _, w := range g[1:] {
			if got := Stem(w); got != want {
				t.Errorf("Stem(%q) = %q, want %q (stem of %q)", w, got, want, g[0])
			}
		}
	}
	apart := [][2]string{{"hop", "hope"}, {"app", "apply"}, {"ear", "early"}, {"new", "news"}, {"morn", "morning"}, {"bia", "bias"}, {"even", "evening"}}
	for _, p := range apart {
		if Stem(p[0]) == Stem(p[1]) {
			t.Errorf("Stem(%q) == Stem(%q) == %q", p[0], p[1], Stem(p[0]))
		}
	}
}

func BenchmarkTokenize(b *testing.B) {
	text := strings.Repeat("So the pricing review went well, we agreed to ship the Q1 discounts by Friday and Alice's team owns the follow-up. ", 8)
	b.SetBytes(int64(len(text)))
	var a analyzer
	n := 0
	for i := 0; i < b.N; i++ {
		a.run(text, func([]byte) { n++ })
	}
}
