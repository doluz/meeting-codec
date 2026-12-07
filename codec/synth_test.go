package codec

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/doluz/meeting-codec/format"
	"github.com/doluz/meeting-codec/internal/synth"
	"github.com/doluz/meeting-codec/tokens"
)

func estimate(s string) int { return tokens.Estimate(s) }

func synthMeetings(n int) []*synth.Meeting {
	return synth.Generate(7, n, time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), 12)
}

// loadSynth encodes synthetic meetings and applies their ground-truth digests.
func loadSynth(c *Codec, ms []*synth.Meeting) error {
	var ts []*format.Transcript
	for _, m := range ms {
		ts = append(ts, m.T)
	}
	rep, err := c.Encode(ctx, EncodeOptions{Transcripts: ts, Wait: true})
	if err != nil {
		return err
	}
	if len(rep.Meetings) != len(ms) {
		return fmt.Errorf("encoded %d meetings, want %d", len(rep.Meetings), len(ms))
	}
	ids := map[string]string{}
	for _, id := range rep.Meetings {
		meta, err := c.metaOf(id)
		if err != nil {
			return err
		}
		ids[meta.Sources[0].SourceID] = id
	}
	for _, m := range ms {
		in := &DigestInput{Meeting: ids[m.T.SourceID]}
		for _, r := range m.Digest() {
			in.Delta = append(in.Delta, DigestRow{Kind: r[0], ID: r[1], Text: r[2], Owner: r[3], Due: r[4], Span: r[5]})
		}
		if _, err := c.Apply(ctx, in); err != nil {
			return fmt.Errorf("%s: %w", in.Meeting, err)
		}
	}
	return nil
}

func readKeyframes(t *testing.T, c *Codec) []kfRef {
	t.Helper()
	data, err := c.Store.ReadFile(keyframesIndex)
	if err != nil {
		t.Fatal(err)
	}
	var kfs []kfRef
	if err := json.Unmarshal(data, &kfs); err != nil {
		t.Fatal(err)
	}
	return kfs
}

// T17: seek p99 < 100 ms and state < 50 ms on 500 synthetic meetings; the
// folder size per hour of meetings is logged.
func TestT17Performance(t *testing.T) {
	if testing.Short() {
		t.Skip("500 meetings")
	}
	c := newCodec(t)
	ms := synth.Generate(11, 500, time.Date(2025, 1, 6, 0, 0, 0, 0, time.UTC), 30)
	t0 := time.Now()
	if err := loadSynth(c, ms); err != nil {
		t.Fatal(err)
	}
	t.Logf("encoded and digested 500 meetings in %s", time.Since(t0).Round(time.Millisecond))
	queries := []string{"annual discount", "launch date", "who owns the press list", "security audit vendor", "Ben", "data retention GDPR",
		"what did Hana say about the mobile app", "API rate limit", "billing migration plan", "support SLA", "partner program revenue share",
		"design system tokens", "hiring plan engineers", "onboarding flow steps", "incident review postmortem", "localization Spanish"}
	var lat []time.Duration
	for i := 0; i < 200; i++ {
		fresh := reopen(t, c) // cold: a new process per question
		q := queries[i%len(queries)]
		t1 := time.Now()
		if _, _, err := fresh.Seek(SeekOptions{Query: q, Budget: 1500}); err != nil {
			t.Fatal(err)
		}
		lat = append(lat, time.Since(t1))
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	p50, p99 := lat[len(lat)/2], lat[len(lat)*99/100]
	t.Logf("seek cold p50 %s p99 %s", p50, p99)
	if p99 > 100*time.Millisecond {
		t.Errorf("seek p99 %s > 100ms", p99)
	}
	var st []time.Duration
	for i := 0; i < 50; i++ {
		fresh := reopen(t, c)
		t1 := time.Now()
		res, err := fresh.State(StateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		_ = RenderState(res.State, RenderOptions{Budget: 2000, Today: "2026-12-01", People: res.People, Meetings: res.Meetings})
		st = append(st, time.Since(t1))
	}
	sort.Slice(st, func(i, j int) bool { return st[i] < st[j] })
	t.Logf("state p50 %s max %s", st[len(st)/2], st[len(st)-1])
	if st[len(st)*99/100] > 50*time.Millisecond {
		t.Errorf("state p99 %s > 50ms", st[len(st)*99/100])
	}
	var bytes int64
	filepath.WalkDir(c.Store.Root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				bytes += info.Size()
			}
		}
		return nil
	})
	var hours float64
	for _, m := range ms {
		hours += float64(m.T.DurationMS()) / 3_600_000
	}
	t.Logf("folder %.1f MiB for %.0f hours of meetings: %.0f KiB per hour", float64(bytes)/(1<<20), hours, float64(bytes)/1024/hours)
}
