package tuisubmit

import (
	"context"
	"encoding/json"
	"time"
)

// The submitter publishes a fresh latch before typing. Only the serial
// transcript reader touches read and closes ready. Enqueue alone is not a
// model read: output from the turn ahead of that prompt must not release it.
type firstOutput struct {
	marker string
	read   bool
	ready  chan struct{}
}

func (t *Translator) observePrompt(line []byte, r *tuiRow) {
	p := t.pending.Load()
	if p == nil || p.read || r.Meta {
		return
	}
	if p.marker == "" && r.Type == "user" {
		p.read = true
		return
	}
	var row tuiDeliveryRow
	if json.Unmarshal(line, &row) == nil && row.modelLine(p.marker) != "" {
		p.read = true
	}
}

func (t *Translator) releasePrompt() {
	if p := t.pending.Load(); p != nil && p.read && t.pending.CompareAndSwap(p, nil) {
		close(p.ready)
	}
}

func (t *Translator) waitForOutput(ctx context.Context, deadline time.Time) {
	p := t.pending.Load()
	if p == nil {
		return
	}
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case <-p.ready:
	case <-ctx.Done():
	case <-timer.C:
		t.pending.CompareAndSwap(p, nil)
	}
}
