package tuisubmit

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"time"
)

// Only the serial transcript reader writes readAt and closes ready. The
// submitter checks read at the short deadline without taking the reader lock.
type firstOutput struct {
	marker string
	read   atomic.Bool
	readAt time.Time
	ready  chan struct{}
}

func (t *Translator) observePrompt(line []byte, r *tuiRow) {
	p := t.pending.Load()
	if p == nil || p.read.Load() || r.Meta {
		return
	}
	var row tuiDeliveryRow
	if json.Unmarshal(line, &row) == nil && row.modelLine(p.marker) != "" {
		p.readAt = row.Timestamp
		p.read.Store(true)
	}
}

func (t *Translator) releasePrompt(at time.Time) {
	p := t.pending.Load()
	if p == nil || !p.read.Load() || (!at.IsZero() && at.Before(p.readAt)) {
		return
	}
	if t.pending.CompareAndSwap(p, nil) {
		close(p.ready)
	}
}

func (t *Translator) waitForOutput(ctx context.Context, confirmed time.Time) {
	p := t.pending.Load()
	if p == nil {
		return
	}
	// Give the watcher one confirmation window (12 polls) to find the
	// matching prompt. A resumed or rewritten file can hide it entirely.
	timer := time.NewTimer(time.Until(confirmed.Add(defaultConfig().window)))
	defer timer.Stop()
	select {
	case <-p.ready:
		return
	case <-ctx.Done():
		return
	case <-timer.C:
	}
	if p.read.Load() {
		// A known model read can be followed by a long thinking step.
		// Both bounds run from confirmation, even if the next input arrives late.
		timer.Reset(time.Until(confirmed.Add(30 * time.Second)))
		select {
		case <-p.ready:
			return
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
	t.pending.CompareAndSwap(p, nil)
}
