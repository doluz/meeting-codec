package codec

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/doluz/meeting-codec/store"
)

// MergePeople records an explicit identity merge (a and b are one person) or,
// with split set, detaches an alias from every earlier merge. People ids,
// people.tsv and every affected meeting are rewritten.
func (c *Codec) MergePeople(ctx context.Context, a, b, split string) error {
	s, err := c.begin(ctx, true)
	if err != nil {
		return err
	}
	n := 0
	for _, e := range s.events {
		if e.Type == store.EvMerge || e.Type == store.EvSplit {
			n++
		}
	}
	var ev store.Event
	if split != "" {
		data, _ := json.Marshal(map[string]string{"A": split})
		ev = store.Event{EID: fmt.Sprintf("split:%s:%d", split, n), Type: store.EvSplit, Data: data}
	} else {
		data, _ := json.Marshal(map[string]string{"A": a, "B": b})
		ev = store.Event{EID: fmt.Sprintf("merge:%s=%s:%d", a, b, n), Type: store.EvMerge, Data: data}
	}
	if err := s.appendEvents(ev); err != nil {
		s.abort()
		return err
	}
	return s.finish()
}
