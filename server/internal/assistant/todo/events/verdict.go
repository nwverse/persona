package events

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	verdictShown = iota
	verdictUntold
	verdictHidden
)

// decisionVerdict is the visibility verdict for a queued decision or leader report. Same-key ordering is owned by
// the outbox queue: an event behind a held event for the same key waits.
func (o *Outbox) decisionVerdict(n notice) int {
	if o == nil || o.host == nil {
		return verdictUntold
	}
	switch p := n.params.(type) {
	case assistantwire.TodoDecisionEvent:
		o.qmu.Lock()
		behind := slices.ContainsFunc(o.held, func(h notice) bool {
			d, ok := h.params.(assistantwire.TodoDecisionEvent)
			return ok && d.ID == p.ID
		})
		o.qmu.Unlock()
		if behind {
			return verdictUntold
		}
		ctx, cancel := context.WithTimeout(o.runCtx(), noticeTimeout)
		defer cancel()
		if err := o.host.EnsureLoaded(ctx); err != nil {
			return verdictUntold
		}
		id := p.ID.String()
		hidden, untold := o.host.Visibility(ctx, []string{id}, nil)
		switch {
		case hidden[id]:
			return verdictHidden
		case untold[id]:
			return verdictUntold
		default:
			return verdictShown
		}
	case assistantwire.LeaderReportEvent:
		o.qmu.Lock()
		behind := slices.ContainsFunc(o.held, func(h notice) bool {
			d, ok := h.params.(assistantwire.LeaderReportEvent)
			if !ok {
				return false
			}
			if p.Todo != "" {
				return d.Todo == p.Todo || (d.Todo == "" && p.Leader != "" && d.Leader == p.Leader)
			}
			return d.Todo == "" && p.Leader != "" && d.Leader == p.Leader
		})
		o.qmu.Unlock()
		if behind {
			return verdictUntold
		}
		ctx, cancel := context.WithTimeout(o.runCtx(), noticeTimeout)
		defer cancel()
		hidden, untold := o.host.LeaderVisibility(ctx, p)
		switch {
		case hidden:
			return verdictHidden
		case untold:
			return verdictUntold
		default:
			return verdictShown
		}
	default:
		return verdictShown
	}
}

const noticeTimeout = 10 * time.Second

func verdictFor(hidden, untold map[string]bool, id string) int {
	if hidden[id] {
		return verdictHidden
	}
	if untold[id] {
		return verdictUntold
	}
	return verdictShown
}
