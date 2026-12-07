package otter

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/doluz/meeting-codec/connectors/internal/core"
)

func TestUnsupported(t *testing.T) {
	c, _ := New(core.Config{})
	if _, err := c.List(context.Background(), time.Time{}); !errors.Is(err, core.ErrUnsupported) || !strings.Contains(err.Error(), "--from file") {
		t.Errorf("List: %v", err)
	}
	if _, err := c.Fetch(context.Background(), core.Ref{SourceID: "x"}); !errors.Is(err, core.ErrUnsupported) {
		t.Errorf("Fetch: %v", err)
	}
}
