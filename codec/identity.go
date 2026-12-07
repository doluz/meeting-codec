package codec

import (
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/doluz/meeting-codec/format"
)

// Identity rules (T12):
//   - A label from one source is one person in every meeting of that source
//     (same source, same normalized name).
//   - Across sources, two people merge only when they share an email AND their
//     names are compatible ("Ben K" and "Ben Kim"), or when the user merged them
//     explicitly. Near-namesakes ("Ben Kim", "Ben King") stay apart.
//   - Unnamed labels ("Speaker 2", "Unknown") are meeting-local and never merge.

var unnamedRe = regexp.MustCompile(`(?i)^(speaker|spk|participant|guest|unknown|user|caller|voice)[\s_#-]*([0-9]+|[a-z])?$`)

// IsUnnamed reports whether a speaker label carries no identity ("Speaker 2",
// "spk_1", "Unknown"). Such labels are meeting-local.
func IsUnnamed(label string) bool {
	l := strings.TrimSpace(label)
	if l == "" {
		return true
	}
	switch strings.ToLower(l) {
	case "unknown speaker", "?", "n/a", "none":
		return true
	}
	return unnamedRe.MatchString(l)
}

// normName lowercases, removes punctuation and collapses spaces.
func normName(s string) string {
	var b strings.Builder
	space := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = false
			b.WriteRune(r)
		default:
			space = true
		}
	}
	return b.String()
}

// namesCompatible reports whether two names can be the same person: the
// first names match and every other token of the shorter name is a prefix
// (or initial) of the matching token in the longer one.
func namesCompatible(a, b string) bool {
	ta, tb := strings.Fields(normName(a)), strings.Fields(normName(b))
	if len(ta) == 0 || len(tb) == 0 {
		return false
	}
	if len(ta) > len(tb) {
		ta, tb = tb, ta
	}
	if !firstNamesCompatible(ta[0], tb[0]) {
		return false
	}
	for i := 1; i < len(ta); i++ {
		if i >= len(tb) || !strings.HasPrefix(tb[i], ta[i]) {
			return false
		}
	}
	return true
}

// firstNamesCompatible: equal, a short form ("ben" / "benjamin", three
// letters or more), or an initial ("b" / "ben").
func firstNamesCompatible(a, b string) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	switch {
	case a == b:
		return true
	case len([]rune(a)) == 1:
		return strings.HasPrefix(b, a)
	default:
		return len([]rune(a)) >= 3 && strings.HasPrefix(b, a)
	}
}

// Slug makes a lower-case, dash-separated id from text.
func Slug(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
		} else {
			dash = true
		}
	}
	out := b.String()
	if len([]rune(out)) > 48 {
		out = string([]rune(out)[:48])
		out = strings.TrimRight(out, "-")
	}
	return out
}

// alias is one (source, label, email) seen in a meeting.
type alias struct {
	Source string
	Label  string
	Email  string
}

func (a alias) key() string { return a.Source + ":" + normName(a.Label) }

type aliasInfo struct {
	labels map[string]bool
	emails map[string]bool
	source string
	norm   string
}

// Resolver maps aliases to people.
type Resolver struct {
	People  []format.Person
	byAlias map[string]int // alias key -> index into People
}

// Merge is an explicit user merge, or a split when Split is true. A and B are
// person ids, names, or alias keys (source:label).
type Merge struct {
	A, B  string
	Split bool
}

type unionFind map[string]string

func (u unionFind) find(x string) string {
	p, ok := u[x]
	if !ok || p == x {
		u[x] = x
		return x
	}
	r := u.find(p)
	u[x] = r
	return r
}

func (u unionFind) union(a, b string) {
	ra, rb := u.find(a), u.find(b)
	if ra == rb {
		return
	}
	if ra < rb {
		u[rb] = ra
	} else {
		u[ra] = rb
	}
}

// Resolve builds the people table from every alias in every meeting plus the
// explicit merges and splits, in a deterministic way.
func Resolve(aliases []alias, merges []Merge) *Resolver {
	infos := map[string]*aliasInfo{}
	var keys []string
	for _, a := range aliases {
		if IsUnnamed(a.Label) {
			continue
		}
		k := a.key()
		in := infos[k]
		if in == nil {
			in = &aliasInfo{labels: map[string]bool{}, emails: map[string]bool{}, source: a.Source, norm: normName(a.Label)}
			infos[k] = in
			keys = append(keys, k)
		}
		in.labels[strings.TrimSpace(a.Label)] = true
		if e := strings.ToLower(strings.TrimSpace(a.Email)); e != "" {
			in.emails[e] = true
		}
	}
	sort.Strings(keys)

	// refKeys resolves a merge reference to alias keys.
	refKeys := func(ref string) []string {
		ref = strings.TrimSpace(ref)
		if i := strings.IndexByte(ref, ':'); i > 0 {
			k := ref[:i] + ":" + normName(ref[i+1:])
			if infos[k] != nil {
				return []string{k}
			}
		}
		var out []string
		for _, k := range keys {
			for l := range infos[k].labels {
				if Slug(l) == Slug(ref) {
					out = append(out, k)
					break
				}
			}
		}
		return out
	}

	// Replay explicit merges and splits in order. A split isolates an alias
	// from every merge that came before it.
	type pair struct{ a, b string }
	var explicit []pair
	isolated := map[string]bool{}
	for _, m := range merges {
		if m.Split {
			for _, k := range refKeys(m.A) {
				isolated[k] = true
				kept := explicit[:0]
				for _, p := range explicit {
					if p.a != k && p.b != k {
						kept = append(kept, p)
					}
				}
				explicit = kept
			}
			continue
		}
		ka, kb := refKeys(m.A), refKeys(m.B)
		for _, a := range ka {
			for _, b := range kb {
				delete(isolated, a)
				delete(isolated, b)
				explicit = append(explicit, pair{a, b})
			}
		}
	}

	uf := unionFind{}
	for _, k := range keys {
		uf[k] = k
	}
	// Automatic: same email and compatible names, across or within sources.
	byEmail := map[string][]string{}
	for _, k := range keys {
		for e := range infos[k].emails {
			byEmail[e] = append(byEmail[e], k)
		}
	}
	emails := make([]string, 0, len(byEmail))
	for e := range byEmail {
		emails = append(emails, e)
	}
	sort.Strings(emails)
	for _, e := range emails {
		ks := byEmail[e]
		for i := 0; i < len(ks); i++ {
			for j := i + 1; j < len(ks); j++ {
				if isolated[ks[i]] || isolated[ks[j]] {
					continue
				}
				if namesCompatible(infos[ks[i]].norm, infos[ks[j]].norm) {
					uf.union(ks[i], ks[j])
				}
			}
		}
	}
	for _, p := range explicit {
		uf.union(p.a, p.b)
	}

	groups := map[string][]string{}
	for _, k := range keys {
		r := uf.find(k)
		groups[r] = append(groups[r], k)
	}
	type built struct {
		p    format.Person
		keys []string
	}
	var all []built
	for _, ks := range groups {
		sort.Strings(ks)
		var labels, aliasList, em []string
		emailSet := map[string]bool{}
		for _, k := range ks {
			for e := range infos[k].emails {
				emailSet[e] = true
			}
			for l := range infos[k].labels {
				labels = append(labels, l)
				aliasList = append(aliasList, infos[k].source+":"+l)
			}
		}
		for e := range emailSet {
			em = append(em, e)
		}
		sort.Strings(labels)
		sort.Strings(em)
		sort.Strings(aliasList)
		all = append(all, built{p: format.Person{Name: bestName(labels), Emails: em, Aliases: dedupe(aliasList)}, keys: ks})
	}
	// Ids in name order, so they do not depend on map order.
	sort.Slice(all, func(i, j int) bool {
		if all[i].p.Name != all[j].p.Name {
			return all[i].p.Name < all[j].p.Name
		}
		return all[i].keys[0] < all[j].keys[0]
	})
	res := &Resolver{byAlias: map[string]int{}}
	used := map[string]int{}
	for i := range all {
		id := Slug(all[i].p.Name)
		if id == "" {
			id = "person"
		}
		used[id]++
		if n := used[id]; n > 1 {
			id = id + "-" + itoa(n)
		}
		all[i].p.ID = id
		res.People = append(res.People, all[i].p)
		for _, k := range all[i].keys {
			res.byAlias[k] = len(res.People) - 1
		}
	}
	return res
}

// bestName picks the display name: the label with the most name tokens, then
// the longest, then the alphabetically first.
func bestName(labels []string) string {
	best := ""
	for _, l := range labels {
		if best == "" || better(l, best) {
			best = l
		}
	}
	return best
}

func better(a, b string) bool {
	fa, fb := len(strings.Fields(a)), len(strings.Fields(b))
	if fa != fb {
		return fa > fb
	}
	if len(a) != len(b) {
		return len(a) > len(b)
	}
	return a < b
}

func dedupe(v []string) []string {
	out := v[:0]
	for i, s := range v {
		if i == 0 || s != v[i-1] {
			out = append(out, s)
		}
	}
	return out
}

// Person returns the person for a source label, or nil for unnamed labels.
func (r *Resolver) Person(source, label string) *format.Person {
	if IsUnnamed(label) {
		return nil
	}
	i, ok := r.byAlias[source+":"+normName(label)]
	if !ok {
		return nil
	}
	return &r.People[i]
}

// Find resolves free text (an id, full name, first name, alias or email) to
// people. A unique match returns one person; an ambiguous first name returns all.
func (r *Resolver) Find(q string) []format.Person {
	return FindPeople(r.People, q)
}

// FindPeople resolves free text to people from a people table.
func FindPeople(people []format.Person, q string) []format.Person {
	q = strings.TrimSpace(q)
	if q == "" {
		return nil
	}
	nq := normName(q)
	lq := strings.ToLower(q)
	var exact, first []format.Person
	for _, p := range people {
		if p.ID == lq || Slug(q) == p.ID || normName(p.Name) == nq {
			exact = append(exact, p)
			continue
		}
		hit := false
		for _, e := range p.Emails {
			if e == lq {
				hit = true
			}
		}
		for _, a := range p.Aliases {
			if i := strings.IndexByte(a, ':'); i >= 0 && normName(a[i+1:]) == nq {
				hit = true
			}
		}
		if hit {
			exact = append(exact, p)
			continue
		}
		if f := strings.Fields(normName(p.Name)); len(f) > 0 && (f[0] == nq || namesCompatible(nq, p.Name) && len(strings.Fields(nq)) > 1) {
			first = append(first, p)
		}
	}
	if len(exact) > 0 {
		return exact
	}
	return first
}

// Labels returns every raw label a person is known by, plus the display name.
func Labels(p format.Person) []string {
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		k := strings.ToLower(strings.TrimSpace(s))
		if k != "" && !seen[k] {
			seen[k] = true
			out = append(out, s)
		}
	}
	add(p.Name)
	for _, a := range p.Aliases {
		if i := strings.IndexByte(a, ':'); i >= 0 {
			add(a[i+1:])
		}
	}
	return out
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
