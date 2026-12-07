// Package tokens estimates how many model tokens a text costs. The estimate
// is deliberately high: on the calibration corpus in testdata (seek and state
// output, transcripts, JSON, code, hashes, spans, seven languages) it never
// counts fewer tokens than tiktoken cl100k_base or o200k_base, and on every
// sample of 20 tokens or more it counts at least 15% more than both, as a
// margin for tokenizers we cannot run offline. So a --budget N answer stays
// within N tokens.
package tokens

import "unicode/utf8"

// Estimate returns a conservative token count for s.
func Estimate(s string) int {
	if s == "" {
		return 0
	}
	n, r2, r3 := 0, 0, 0
	i := 0
	for i < len(s) {
		c := s[i]
		switch {
		case isLetter(c):
			j := i
			for j < len(s) && isLetter(s[j]) {
				j++
			}
			n += letterRun(j - i)
			i = j
		case c >= '0' && c <= '9':
			j := i
			for j < len(s) && s[j] >= '0' && s[j] <= '9' {
				j++
			}
			n += (j - i + 1) / 2 // BPE splits numbers into groups of up to 3 digits
			if i > 0 && s[i-1] == ' ' {
				n++ // a space before a number is its own token
			}
			i = j
		case c == ' ':
			// A single space usually merges into the next word; runs of spaces cost.
			j := i
			for j < len(s) && s[j] == ' ' {
				j++
			}
			if j-i > 1 {
				n += (j - i + 3) / 4
			}
			i = j
		case c == '\n' || c == '\t' || c == '\r':
			n++
			i++
		case c < utf8.RuneSelf:
			n++ // punctuation and symbols
			i++
		default:
			r, size := utf8.DecodeRuneInString(s[i:])
			i += size
			switch {
			case r == utf8.RuneError:
				n++
			case size == 2:
				r2++ // accented Latin, Greek, Cyrillic, Hebrew, Arabic
			case size == 3:
				r3++ // CJK, Devanagari and most other scripts
			default:
				n += 2 // emoji and rare symbols
			}
		}
	}
	n += r2 + (r2+1)/2 + r3 + (r3+1)/2 // 1.5 tokens a character, rounded up
	return n + n/16 + 1
}

func isLetter(c byte) bool { return (c|0x20) >= 'a' && (c|0x20) <= 'z' }

// letterRun estimates tokens for an ASCII word of n letters: words of up to
// five letters are one token; longer or rare words split into pieces of
// about three letters.
func letterRun(n int) int {
	if n <= 5 {
		return 1
	}
	return 1 + (n-5+2)/3
}

// Fits reports whether s fits in budget tokens.
func Fits(s string, budget int) bool { return Estimate(s) <= budget }
