package meetstream

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/doluz/meeting-codec/connectors/internal/core"
)

// TestAgainstLocalMock runs List and Fetch against a running
// "meetstream mock" (loopback, no charge). It is skipped unless
// MEETSTREAM_MOCK_URL is set, for example to http://127.0.0.1:4010.
func TestAgainstLocalMock(t *testing.T) {
	base := os.Getenv("MEETSTREAM_MOCK_URL")
	if base == "" {
		t.Skip("set MEETSTREAM_MOCK_URL to run against meetstream mock")
	}
	c, err := New(core.Config{APIKey: "mock-key", BaseURL: base})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	refs, err := c.List(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d bots", len(refs))
	for _, ref := range refs {
		tr, err := c.Fetch(ctx, ref)
		switch {
		case errors.Is(err, core.ErrNotReady), errors.Is(err, core.ErrFailed):
			t.Logf("%s rev=%q: %v", ref.SourceID, ref.SourceRev, err)
		case err != nil:
			t.Logf("%s rev=%q: error: %v", ref.SourceID, ref.SourceRev, err)
		default:
			t.Logf("%s rev=%q title=%q url=%q utterances=%d", ref.SourceID, ref.SourceRev, tr.Title, tr.URL, len(tr.Utterances))
			for _, u := range tr.Utterances {
				t.Logf("  %6d-%6d %s: %s", u.StartMS, u.EndMS, u.Speaker, u.Text)
			}
		}
	}
}
