// Package otter is a placeholder for Otter.ai. Otter's API is available only
// on Enterprise plans, so List and Fetch return ErrUnsupported with a hint:
// export each conversation as .txt from Otter and import the files with
// --from file.
package otter

import (
	"context"
	"fmt"
	"time"

	"github.com/doluz/meeting-codec/connectors/internal/core"
	"github.com/doluz/meeting-codec/format"
)

// Name is the connector name.
const Name = "otter"

// Hint tells the user what to do instead.
const Hint = "the Otter.ai API is Enterprise-only: export your conversations as .txt files from Otter and import them with --from file"

// Connector is the Otter.ai placeholder.
type Connector struct{}

// New returns the placeholder; cfg is ignored.
func New(core.Config) (*Connector, error) { return &Connector{}, nil }

// Name returns "otter".
func (*Connector) Name() string { return Name }

// List returns ErrUnsupported.
func (*Connector) List(context.Context, time.Time) ([]core.Ref, error) {
	return nil, fmt.Errorf("%s: %w: %s", Name, core.ErrUnsupported, Hint)
}

// Fetch returns ErrUnsupported.
func (*Connector) Fetch(context.Context, core.Ref) (*format.Transcript, error) {
	return nil, fmt.Errorf("%s: %w: %s", Name, core.ErrUnsupported, Hint)
}

var _ core.Connector = (*Connector)(nil)
