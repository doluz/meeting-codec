package index

import (
	"unicode"
	"unicode/utf8"
)

// maxTokenBytes caps one token. A longer run (for example a script without
// spaces that is not CJK) is cut at a rune boundary.
const maxTokenBytes = 64

// Tokenize is the analyzer used for indexing and queries. It lower-cases the
// text, splits it on anything that is not a letter or a digit, drops
// stopwords (negations are kept), stems English words, and turns CJK runs
// (Han, Hiragana, Katakana, Hangul) into character bigrams. A CJK run of one
// character gives one unigram. "15%" gives "15" and "Q1" gives "q1".
// Apostrophes inside words are handled: "Alice's" gives "alice", "we'll"
// gives "we" (a stopword), "don't" gives "dont".
func Tokenize(text string) []string {
	var out []string
	var a analyzer
	a.run(text, func(tok []byte) { out = append(out, string(tok)) })
	return out
}

// IsStopword reports whether a lower-case token is a stopword.
func IsStopword(tok string) bool {
	_, ok := stopwords[tok]
	return ok
}

// analyzer holds reusable buffers for one tokenizing goroutine.
type analyzer struct {
	word       []byte
	alpha      bool // word holds only a-z
	lastLetter bool // last rune added to word was a letter
	cjkPrev    rune
	cjkLen     int
	buf        []byte
	emit       func([]byte)
}

// run calls emit for each token of text, in order. The slice passed to emit
// is only valid during the call.
func (a *analyzer) run(text string, emit func([]byte)) {
	a.emit = emit
	a.word = a.word[:0]
	a.alpha = true
	a.lastLetter = false
	a.cjkLen = 0
	for i := 0; i < len(text); {
		r, size := rune(text[i]), 1
		if r >= utf8.RuneSelf {
			r, size = utf8.DecodeRuneInString(text[i:])
			if r >= 0xFF01 && r <= 0xFF5E { // fullwidth ASCII
				r -= 0xFEE0
			}
		}
		switch {
		case r < utf8.RuneSelf:
			switch c := byte(r); {
			case 'a' <= c && c <= 'z':
				a.endCJK()
				a.word = append(a.word, c)
				a.lastLetter = true
			case 'A' <= c && c <= 'Z':
				a.endCJK()
				a.word = append(a.word, c+('a'-'A'))
				a.lastLetter = true
			case '0' <= c && c <= '9':
				a.endCJK()
				a.word = append(a.word, c)
				a.alpha = false
				a.lastLetter = false
			case c == '\'':
				if next, ok := a.apostrophe(text, i+size); ok {
					i = next
					continue
				}
				a.flush()
			default:
				a.flush()
			}
		case r == '’' || r == 'ʼ':
			if next, ok := a.apostrophe(text, i+size); ok {
				i = next
				continue
			}
			a.flush()
		case isCJK(r):
			a.flushWord()
			a.addCJK(r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			a.endCJK()
			a.word = utf8.AppendRune(a.word, unicode.ToLower(r))
			a.alpha = false
			a.lastLetter = unicode.IsLetter(r)
		case unicode.IsMark(r) && len(a.word) > 0:
			a.word = utf8.AppendRune(a.word, r)
			a.alpha = false
		default:
			a.flush()
		}
		i += size
	}
	a.flush()
	a.emit = nil
}

// apostrophe handles an apostrophe that ends at text[j]. Inside a word it
// either drops a contraction or possessive suffix ('s 'll 're 've 'd 'm)
// or joins the parts ("don't" -> "dont"). It returns the index to continue
// from and false when the apostrophe is a separator.
func (a *analyzer) apostrophe(text string, j int) (int, bool) {
	if len(a.word) == 0 || !a.lastLetter {
		return 0, false
	}
	k := j
	for k < len(text) {
		r, size := utf8.DecodeRuneInString(text[k:])
		if !unicode.IsLetter(r) || isCJK(r) {
			break
		}
		k += size
	}
	if k == j {
		return 0, false
	}
	if isDropSuffix(text[j:k]) {
		return k, true
	}
	return j, true
}

func isDropSuffix(s string) bool {
	if len(s) > 2 {
		return false
	}
	var b [2]byte
	n := copy(b[:], s)
	for i := 0; i < n; i++ {
		if 'A' <= b[i] && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	switch string(b[:n]) {
	case "s", "ll", "re", "ve", "d", "m":
		return true
	}
	return false
}

func (a *analyzer) flush() {
	a.flushWord()
	a.endCJK()
}

func (a *analyzer) flushWord() {
	if len(a.word) == 0 {
		return
	}
	w := a.word
	if _, stop := stopwords[string(w)]; !stop {
		if a.alpha {
			w = stemBytes(w)
		}
		if len(w) > maxTokenBytes {
			w = truncateRunes(w, maxTokenBytes)
		}
		a.emit(w)
	}
	a.word = a.word[:0]
	a.alpha = true
	a.lastLetter = false
}

func (a *analyzer) addCJK(r rune) {
	if a.cjkLen > 0 {
		a.buf = utf8.AppendRune(utf8.AppendRune(a.buf[:0], a.cjkPrev), r)
		a.emit(a.buf)
	}
	a.cjkPrev = r
	a.cjkLen++
}

func (a *analyzer) endCJK() {
	if a.cjkLen == 1 {
		a.buf = utf8.AppendRune(a.buf[:0], a.cjkPrev)
		a.emit(a.buf)
	}
	a.cjkLen = 0
}

// isCJK reports whether r is indexed as CJK bigrams.
func isCJK(r rune) bool {
	if r < 0x1100 {
		return false
	}
	switch r {
	case 0x3005, 0x30FC, 0xFF70: // iteration mark, prolonged sound marks
		return true
	}
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) ||
		unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r)
}

func truncateRunes(b []byte, n int) []byte {
	for n > 0 && !utf8.RuneStart(b[n]) {
		n--
	}
	return b[:n]
}

// stopwords is a standard English list (NLTK-based, about 170 words) plus a
// few transcript fillers. Negations (no, nor, not, never) are kept as terms.
var stopwords = func() map[string]struct{} {
	words := []string{
		"a", "about", "above", "after", "again", "against", "all", "also", "am", "an", "and", "any",
		"are", "as", "at", "be", "because", "been", "before", "being", "below", "between", "both",
		"but", "by", "can", "could", "did", "do", "does", "doing", "down", "during", "each", "few",
		"for", "from", "further", "had", "has", "have", "having", "he", "her", "here", "hers",
		"herself", "him", "himself", "his", "how", "i", "if", "in", "into", "is", "it", "its",
		"itself", "just", "let", "may", "me", "might", "more", "most", "must", "my", "myself", "now",
		"of", "off", "on", "once", "only", "or", "other", "our", "ours", "ourselves", "out", "over",
		"own", "same", "shall", "she", "should", "so", "some", "such", "than", "that", "the",
		"their", "theirs", "them", "themselves", "then", "there", "these", "they", "this", "those",
		"through", "to", "too", "under", "until", "up", "us", "very", "was", "we", "were", "what",
		"when", "where", "which", "while", "who", "whom", "why", "will", "with", "would", "you",
		"your", "yours", "yourself", "yourselves",
		// Contraction fragments that can survive odd quoting.
		"s", "t", "d", "ll", "m", "re", "ve", "o", "y",
		// Transcript fillers.
		"um", "uh", "umm", "uhm", "hmm", "mm", "mhm", "oh", "ah", "yeah", "okay", "ok",
	}
	m := make(map[string]struct{}, len(words))
	for _, w := range words {
		m[w] = struct{}{}
	}
	return m
}()
