package connectors_test

import (
	"strings"
	"testing"

	"github.com/doluz/meeting-codec/connectors"
)

func TestRegistry(t *testing.T) {
	want := []string{"meetstream", "fireflies", "fathom", "readai", "granola", "otter", "json", "mcp"}
	infos := connectors.Names()
	if len(infos) != len(want) {
		t.Fatalf("Names() = %+v", infos)
	}
	for i, in := range infos {
		if in.Name != want[i] || in.Description == "" {
			t.Errorf("Names()[%d] = %+v", i, in)
		}
	}
	t.Setenv("FIREFLIES_API_KEY", "  ff-key ")
	if got := connectors.KeyFromEnv("Fireflies"); got != "ff-key" {
		t.Errorf("KeyFromEnv = %q", got)
	}
	if got := connectors.KeyFromEnv("otter"); got != "" {
		t.Errorf("otter key %q", got)
	}
	if _, err := connectors.New("zoom", connectors.Config{}); err == nil || !strings.Contains(err.Error(), "meetstream") {
		t.Errorf("unknown connector: %v", err)
	}
	for _, name := range []string{"meetstream", "fireflies", "fathom", "readai", "granola"} {
		if _, err := connectors.New(name, connectors.Config{}); err == nil {
			t.Errorf("%s: New without a key succeeded", name)
		}
	}
	if c, err := connectors.New("otter", connectors.Config{}); err != nil || c.Name() != "otter" {
		t.Errorf("otter: %v", err)
	}
}
