// Package steerrest holds the settled-state predicate for an interrupt/steer of
// a root-node agent turn. It is a leaf package so the root internal/node package
// keeps its size ratchet; the state set mirrors the runtime rest states.
//
//persona:layer library
package steerrest

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// AtRest reports whether a runtime status is a settled state after an
// interrupt: idle, done, explicitly interrupted, or offline. An interrupted
// request is settled even before the process busy flag is cleared (#33479).
func AtRest(status string) bool {
	switch status {
	case proto.StatusIdle, proto.StatusDone, proto.StatusInterrupted, proto.StatusOffline:
		return true
	default:
		return false
	}
}

// InterruptedResult reports whether a stream-json result text says the turn was
// stopped by the user (or by Persona on their behalf). The interactive TUI
// bridge translates "[Request interrupted by user]" into exactly this result,
// which is the authoritative settlement evidence for a Claude running in the
// bridge's private tmux pane (it is absent from n.agents) (#33624 review P1-2).
func InterruptedResult(result string) bool {
	t := strings.ToLower(strings.TrimSpace(result))
	for _, word := range []string{"interrupted by user", "request was aborted", "aborted by user", "user aborted"} {
		if strings.Contains(t, word) {
			return true
		}
	}
	return false
}

// InterruptEvidenceFresh reports whether an interrupted result observed at
// evidenceAt settles the interrupt issued at issuedAt (a zero evidence time or
// an older result from a previous turn does not count).
func InterruptEvidenceFresh(evidenceAt, issuedAt time.Time) bool {
	return !evidenceAt.IsZero() && !evidenceAt.Before(issuedAt)
}

// Settled is the steer settlement predicate. busy is the process busy flag;
// interruptedAt is the authoritative interrupted-result time the bridge/proc
// observed for this turn; issuedAt is when this steer's Esc/interrupt was sent;
// paneLive/paneStatus are the host-agent pane evidence (absent for the
// interactive TUI's private tmux pane, which reports via interruptedAt).
func Settled(busy bool, interruptedAt, issuedAt time.Time, paneLive bool, paneStatus string) bool {
	if !busy {
		return true
	}
	if InterruptEvidenceFresh(interruptedAt, issuedAt) {
		return true
	}
	return paneLive && AtRest(paneStatus)
}
