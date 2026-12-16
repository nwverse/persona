package models

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Sorting's operations and Sorting's error-rate circuit (PurposeHealthBook). Before the operations were split off
// (triage_operations.go) their calls were Sorting's own, so one window saw them all and opened for all of them at
// once. Each operation keeps a window of its own now, for what is its alone (an answer cut short, a request the
// provider refuses as it is), but while it runs on Sorting's own connection and model (the owner gave it none of its
// own):
//
//   - Sorting's open circuit holds for it too: its calls go to Sorting's fallbacks, or fail fast or pass through as
//     Sorting's own calls do, until Sorting's open time is over;
//   - its successes, and its failures that say something about the provider (an upstream error, a timeout, a refused
//     key, a rate limit), count in Sorting's window as well, so an outage opens Sorting's circuit, and with it every
//     operation's, after as many failures as before the split;
//   - once Sorting's open time is over, its call is the probe Sorting's next call would have been: a success closes
//     Sorting's circuit, a failure opens it again.

// sortingCircuitKey is the key of Sorting's circuit that a call of operation id on binding b, with circuit key key,
// shares: true when id is one of Sorting's operations and b is on Sorting's own provider and model.
func (s *Component) sortingCircuitKey(ctx context.Context, id string, b assistantwire.ModelBinding, key PurposeHealthKey) (PurposeHealthKey, bool) {
	if !TriageOperation(id) {
		return PurposeHealthKey{}, false
	}
	sorting, err := s.ResolveModel(ctx, "inbox.triage")
	if err != nil || sorting.Provider != b.Provider || sorting.Model != b.Model {
		return PurposeHealthKey{}, false
	}
	return PurposeHealthKey{Purpose: "inbox.triage", Provider: key.Provider, Model: key.Model}, true
}

// providerFailure says whether err, a failed call, says something about the provider and model rather than about
// the request: what one operation's failure tells Sorting's window (purposeFailureKindFor).
func providerFailure(err error) bool {
	switch purposeFailureKind(err) {
	case assistantwire.PurposeFailureTimeout, assistantwire.PurposeFailureRateLimit, assistantwire.PurposeFailureAuth,
		assistantwire.PurposeFailureUpstream:
		return true
	}
	return false
}

// recordShared counts one of Sorting's operations' calls in Sorting's window, key, as well: its success, or a failure
// that says something about the provider. While Sorting's open time is over, the call is Sorting's probe.
func (b *PurposeHealthBook) recordShared(key PurposeHealthKey, err error, logf func(string, ...any)) {
	if err != nil && !providerFailure(err) {
		return
	}
	if err != nil && b.reopenExpired(key, err, logf) {
		return
	}
	b.Record(key, err, false, 0, false, logf)
}

// reopenExpired opens key's circuit again for err, as a failed probe would, when its open time is over and no probe
// of its own is out; false when it is not in that state.
func (b *PurposeHealthBook) reopenExpired(key PurposeHealthKey, err error, logf func(string, ...any)) bool {
	b.Mu.Lock()
	now := b.clock()
	e := b.Entries[key]
	if e == nil || e.State != assistantwire.PurposeCircuitOpen || now.Before(e.OpenUntil) || e.Probing {
		b.Mu.Unlock()
		return false
	}
	e.totalCalls++
	e.push(true)
	e.totalFailures++
	e.lastFailedAt, e.lastFailure, e.lastFailureKind = now, purposeFailureReason(err), purposeFailureKind(err)
	e.OpenUntil = now.Add(b.openDuration())
	e.TripCount++
	alert, hook := b.emitAlertLocked(key, e, now)
	b.Mu.Unlock()
	b.announce(key, false, alert, hook, logf)
	return true
}
