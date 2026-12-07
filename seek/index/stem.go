package index

// Stem applies the light English stemmer used by Tokenize to one lower-case
// token. Tokens that are not plain a-z (numbers, mixed tokens, other
// scripts) are returned unchanged.
//
// The stemmer removes plural s/es/ies, -ed, -ing and -ly, then normalizes a
// final e and a final double l the way the Porter stemmer does (steps 1a,
// 1b, 5a, 5b), so that every inflection of a word maps to one stem:
// price, prices, priced and pricing give "price"; decide, decided and
// deciding give "decid"; release and releasing give "releas". Stems are
// index keys, not display words. Short words (under 4 letters) only get the
// final-e rule, and a small list of words is kept as written.
func Stem(tok string) string {
	b := stemBytes([]byte(tok))
	if string(b) == tok {
		return tok
	}
	return string(b)
}

// stemBytes stems w in place (it may also append within w's capacity).
func stemBytes(w []byte) []byte {
	if len(w) < 3 {
		return w
	}
	for _, c := range w {
		if c < 'a' || c > 'z' {
			return w
		}
	}
	if _, ok := stemKeep[string(w)]; ok {
		return w
	}
	if len(w) >= 4 {
		w = stemPlural(w)
		if _, ok := stemKeep[string(w)]; ok {
			return w
		}
		w = stemEdIng(w)
		w = stemLy(w)
	}
	return stemFinal(w)
}

func stemPlural(w []byte) []byte {
	n := len(w)
	switch {
	case hasSuffix(w, "sses"):
		return w[:n-2]
	case hasSuffix(w, "ies"):
		if _, ok := ieNouns[string(w)]; ok {
			return w[:n-1]
		}
		if n >= 5 {
			return append(w[:n-3], 'y')
		}
		return w[:n-1]
	case hasSuffix(w, "ss"), hasSuffix(w, "us"), hasSuffix(w, "is"):
		return w
	case n >= 5 && (hasSuffix(w, "xes") || hasSuffix(w, "ches") || hasSuffix(w, "shes") || hasSuffix(w, "zzes")):
		return w[:n-2]
	case w[n-1] == 's':
		return w[:n-1]
	}
	return w
}

func stemEdIng(w []byte) []byte {
	n := len(w)
	switch {
	case hasSuffix(w, "eed"):
		// agreed -> agree; need, speed, proceed, exceed stay.
		if st := w[:n-3]; measure(st) > 0 && st[len(st)-1] != 'c' {
			return w[:n-1]
		}
		return w
	case hasSuffix(w, "ied"):
		if n > 4 {
			return append(w[:n-3], 'y') // applied -> apply
		}
		return w[:n-1] // tied -> tie
	case hasSuffix(w, "ed"):
		if st := w[:n-2]; len(st) >= 2 && hasVowel(st) {
			return stemFixup(st)
		}
	case hasSuffix(w, "ing"):
		if st := w[:n-3]; len(st) >= 2 && hasVowel(st) {
			return stemFixup(st)
		}
	}
	return w
}

// stemFixup repairs a stem after -ed or -ing removal (Porter step 1b).
func stemFixup(w []byte) []byte {
	n := len(w)
	switch {
	case hasSuffix(w, "at"), hasSuffix(w, "bl"), hasSuffix(w, "iz"):
		return append(w, 'e')
	case n >= 4 && w[n-1] == w[n-2] && isCons(w, n-1):
		switch w[n-1] {
		case 'l', 's', 'z', 'f':
			return w
		}
		return w[:n-1] // shipped -> ship, planning -> plan
	case measure(w) == 1 && cvc(w):
		return append(w, 'e') // making -> make, hoping -> hope
	}
	return w
}

func stemLy(w []byte) []byte {
	n := len(w)
	if n < 6 || !hasSuffix(w, "ly") {
		return w
	}
	switch {
	case hasSuffix(w, "ably"), hasSuffix(w, "ibly"):
		w[n-1] = 'e' // probably -> probable
		return w
	case hasSuffix(w, "ily"):
		return append(w[:n-3], 'y') // easily -> easy
	case w[n-3] == 'p':
		return w // apply, reply, supply, simply
	}
	return w[:n-2]
}

// stemFinal is Porter step 5: drop a final e and undouble a final ll on long
// stems, so base forms meet their -ed/-ing forms.
func stemFinal(w []byte) []byte {
	if n := len(w); n >= 3 && w[n-1] == 'e' {
		st := w[:n-1]
		if m := measure(st); m > 1 || (m == 1 && !cvc(st)) {
			w = st
		}
	}
	if n := len(w); n >= 4 && hasSuffix(w, "ll") && measure(w) > 1 {
		w = w[:n-1]
	}
	return w
}

func hasSuffix(w []byte, s string) bool {
	return len(w) >= len(s) && string(w[len(w)-len(s):]) == s
}

// isCons reports whether w[i] is a consonant in the Porter sense: y is a
// consonant at the start or after a vowel.
func isCons(w []byte, i int) bool {
	switch w[i] {
	case 'a', 'e', 'i', 'o', 'u':
		return false
	case 'y':
		return i == 0 || !isCons(w, i-1)
	}
	return true
}

func hasVowel(w []byte) bool {
	for i := range w {
		if !isCons(w, i) {
			return true
		}
	}
	return false
}

// measure counts vowel-consonant sequences: [C](VC){m}[V].
func measure(w []byte) int {
	m, i, n := 0, 0, len(w)
	for i < n && isCons(w, i) {
		i++
	}
	for i < n {
		for i < n && !isCons(w, i) {
			i++
		}
		if i >= n {
			break
		}
		for i < n && isCons(w, i) {
			i++
		}
		m++
	}
	return m
}

// cvc reports whether w ends consonant-vowel-consonant and the last
// consonant is not w, x or y (hop, make).
func cvc(w []byte) bool {
	n := len(w)
	if n < 3 || !isCons(w, n-1) || isCons(w, n-2) || !isCons(w, n-3) {
		return false
	}
	switch w[n-1] {
	case 'w', 'x', 'y':
		return false
	}
	return true
}

// stemKeep lists words the stemmer leaves as written, mostly to avoid
// collisions (news/new, morning/morn, early/ear, embed/emb).
var stemKeep = toSet(
	"news", "series", "species", "bias", "alias", "canvas", "atlas", "christmas", "texas", "vegas",
	"lens", "chaos", "always", "perhaps", "morning", "evening", "during", "embed", "shred", "family",
	"assembly", "anomaly", "monopoly", "butterfly", "firefly", "dragonfly", "early", "italy", "july",
)

// ieNouns are -ie words whose plural only drops the s (movies -> movie).
var ieNouns = toSet(
	"movies", "cookies", "zombies", "rookies", "selfies", "calories", "brownies", "goodies", "hoodies",
	"freebies", "newbies", "techies", "prairies", "pies", "ties", "lies", "dies",
)

func toSet(words ...string) map[string]struct{} {
	m := make(map[string]struct{}, len(words))
	for _, w := range words {
		m[w] = struct{}{}
	}
	return m
}
