package codec

import (
	"math"
	"sort"
	"strings"
	"unicode"

	"github.com/doluz/meeting-codec/format"
	"github.com/doluz/meeting-codec/seek/index"
)

const (
	outlineSegmentMS = 180_000 // aim for one outline row per ~3 minutes
	outlineGapMS     = 20_000  // a pause this long starts a new row
	outlineKeywords  = 6
)

// autoOutline builds a deterministic outline without a model: the meeting is
// cut into ~3 minute stretches (or at long pauses) and each stretch gets the
// words that are frequent in it and rare in the rest of the meeting. The
// agent can replace it with a better outline through a digest.
func autoOutline(id string, rev int, lines []line, utts []format.Utterance) []format.OutlineRow {
	type seg struct {
		start, end int64
		lines      []line
	}
	var segs []seg
	var cur *seg
	for _, l := range lines {
		if l.Compact == "" {
			continue
		}
		if cur == nil || l.U.StartMS-cur.start >= outlineSegmentMS || l.U.StartMS-cur.end >= outlineGapMS {
			segs = append(segs, seg{start: l.U.StartMS, end: l.U.EndMS})
			cur = &segs[len(segs)-1]
		}
		cur.lines = append(cur.lines, l)
		if l.U.EndMS > cur.end {
			cur.end = l.U.EndMS
		}
	}
	// Merge a short last stretch into the one before it.
	if n := len(segs); n >= 2 && segs[n-1].end-segs[n-1].start < outlineSegmentMS/3 {
		segs[n-2].lines = append(segs[n-2].lines, segs[n-1].lines...)
		segs[n-2].end = max(segs[n-2].end, segs[n-1].end)
		segs = segs[:n-1]
	}

	// Speakers' names are not topics.
	names := map[string]bool{}
	for _, l := range lines {
		for _, w := range keywordWords(l.Name) {
			names[w] = true
		}
	}
	tfs := make([]map[string]int, len(segs))
	df := map[string]int{}
	for i, sg := range segs {
		tfs[i] = map[string]int{}
		for _, l := range sg.lines {
			for _, w := range keywordWords(l.Compact) {
				if !names[w] {
					tfs[i][w]++
				}
			}
		}
		for w := range tfs[i] {
			df[w]++
		}
	}
	var out []format.OutlineRow
	for i, sg := range segs {
		type kw struct {
			w string
			s float64
		}
		var kws []kw
		for w, tf := range tfs[i] {
			idf := math.Log(1 + float64(len(segs))/float64(df[w]))
			kws = append(kws, kw{w, float64(tf) * idf})
		}
		sort.Slice(kws, func(a, b int) bool {
			if kws[a].s != kws[b].s {
				return kws[a].s > kws[b].s
			}
			return kws[a].w < kws[b].w
		})
		var keys []string
		for _, k := range kws {
			if len(keys) == outlineKeywords {
				break
			}
			keys = append(keys, k.w)
		}
		topic := strings.Join(keys[:min(3, len(keys))], ", ")
		if topic == "" {
			topic = "(small talk)"
		}
		start, end, _ := SnapSpan(utts, sg.start, sg.end, false)
		out = append(out, format.OutlineRow{
			Span:     format.Span{Meeting: id, Rev: rev, StartMS: start, EndMS: end},
			Speakers: speakersByTalk(sg.lines),
			Topic:    topic,
			Keywords: keys,
			Hash:     SpanHash(SelectSpan(utts, start, end)),
		})
	}
	return out
}

// keywordWords returns candidate keywords: lower-case words of 3+ letters
// that are not stopwords or numbers.
func keywordWords(text string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '\''
	}) {
		w = strings.Trim(w, "'")
		if strings.HasSuffix(w, "'s") {
			w = strings.TrimSuffix(w, "'s")
		}
		if n := len([]rune(w)); n < 3 || n > 24 || strings.ContainsRune(w, '\'') || index.IsStopword(w) || fillerWord[w] {
			continue
		}
		if strings.IndexFunc(w, unicode.IsLetter) < 0 {
			continue
		}
		out = append(out, w)
	}
	return out
}

var fillerWord = map[string]bool{
	"yeah": true, "okay": true, "yes": true, "right": true, "think": true, "know": true, "going": true,
	"just": true, "really": true, "like": true, "gonna": true, "want": true, "sure": true, "thing": true,
	"things": true, "good": true, "great": true, "maybe": true, "kind": true, "sort": true, "actually": true,
	"mean": true, "something": true, "said": true, "say": true, "see": true, "get": true, "got": true,
	"one": true, "also": true, "well": true, "let": true, "lot": true, "need": true, "make": true,
	"thank": true, "thanks": true, "hello": true, "everyone": true, "guys": true, "cool": true,
	"not": true, "never": true, "nothing": true, "none": true, // kept by the index, empty as a topic
}

// speakersByTalk returns short ids ordered by speaking time.
func speakersByTalk(lines []line) []string {
	talk := map[string]int64{}
	for _, l := range lines {
		talk[l.Short] += max(1, l.U.EndMS-l.U.StartMS)
	}
	var out []string
	for s := range talk {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if talk[out[i]] != talk[out[j]] {
			return talk[out[i]] > talk[out[j]]
		}
		return out[i] < out[j]
	})
	return out
}
