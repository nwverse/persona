package handover

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/sessionhost"
)

// RunnerRecovery supplies the resident's record and logging hooks and the
// stdio-only coordinator for a second take back without terminal panes.
type RunnerRecovery struct {
	Host   sessionhost.Host
	Logf   func(string, ...any)
	Short  func(string) string
	Retire func(string)
	Retry  func() (*Coordinator, error)
}

// Adopt verifies the reserved generation and returns the streams to install.
func (n RunnerRecovery) Adopt(ctx context.Context, store Store, snap sessionhost.Snapshot, resume, unpublished bool, version string, hosts []sessionhost.Host, spawner Spawner, locker Locker) (sessionhost.Report, []sessionhost.Attached, sessionhost.Snapshot, error) {
	report := sessionhost.Report{Update: snap.Update, Generation: snap.Generation, Outcome: sessionhost.OutcomeRefused}
	opts := []Option{WithInstance(version)}
	if verify := VerifyFaultHook(); verify != nil { // fault injection for drills and tests; nil unless the explicit env is set
		opts = append(opts, WithVerify(verify))
	}
	var attached []sessionhost.Attached
	c, err := New(store, hosts, spawner, locker, opts...)
	if err == nil && unpublished {
		snap, err = store.RecoverPending(snap.Generation - 1)
	}
	if err == nil {
		if resume {
			report, attached, err = c.Resume(ctx, snap.Generation)
		} else {
			report, attached, err = c.TakeBack(ctx, snap.Generation)
			if err != nil && !errors.Is(err, ErrCommit) {
				report, attached, snap, err = n.salvageRunnerHandover(ctx, c, store, n.Host, snap, report, err)
			}
		}
	}
	return report, attached, snap, err
}

// salvageRunnerHandover finishes a take back that failed: it is final, so the sessions it could not account for are
// released, the others are written as the same generation again and taken back once more. When it named none, or the
// second take back fails too, every session of the generation is released and the generation closed.
func (n RunnerRecovery) salvageRunnerHandover(ctx context.Context, c *Coordinator, store Store, host sessionhost.Host, snap sessionhost.Snapshot, report sessionhost.Report, cause error) (sessionhost.Report, []sessionhost.Attached, sessionhost.Snapshot, error) {
	n.Logf("runner handover: take back of generation %d failed: %v; keeping what can be kept", snap.Generation, cause)
	lost := map[sessionhost.ConvID]bool{}
	panes := map[sessionhost.ConvID]bool{} // herdr panes: herdr keeps them, so they are never released here
	for _, e := range append(slices.Clone(snap.Entries), snap.Companions...) {
		if e.HostImpl.Kind() == sessionhost.KindPTY {
			panes[e.Conv] = true
		}
	}
	// With herdr panes in the take back an unexpected entry may be a pane herdr holds: only the runners the stdio host
	// lists are released.
	runners := map[sessionhost.ConvID]bool{}
	if len(panes) > 0 {
		if listed, lerr := host.List(ctx); lerr == nil {
			for _, h := range listed {
				runners[h.Conv] = true
			}
		}
	}
	for i, conv := range append(slices.Clone(report.Missing), report.Unexpected...) {
		lost[conv] = true
		if panes[conv] || (len(panes) > 0 && i >= len(report.Missing) && !runners[conv]) {
			continue
		}
		n.Retire(string(conv))
		if err := host.Release(ctx, sessionhost.Ref{Conv: conv, Impl: sessionhost.ImplNodeRunner}, "not accounted for"); err != nil {
			n.Logf("runner conv=%s: release: %v", n.Short(string(conv)), err)
		}
	}
	// Only a take back that named what it could not account for is worth another try without those sessions; one that
	// failed otherwise (a digest or generation mismatch, a host that could not be listed) would fail the same way again.
	err := errors.New("nothing to leave out, so not tried again")
	if len(lost) > 0 {
		// The second try takes back the headless sessions alone: a herdr pane needs nothing taken back, and one the first
		// try could not account for may still be listed by herdr, which would fail the second try the same way.
		drop := func(e sessionhost.Hosted) bool { return lost[e.Conv] || panes[e.Conv] }
		again := snap
		again.Entries = slices.DeleteFunc(slices.Clone(snap.Entries), drop)
		again.Companions = slices.DeleteFunc(slices.Clone(snap.Companions), drop)
		retry := c
		err = nil
		if len(panes) > 0 {
			retry, err = n.Retry()
		}
		var written sessionhost.Snapshot
		if err == nil {
			written, err = store.Write(again)
			if err != nil {
				// Failed to publish the reduced set. The surviving readers
				// still belong to the pending generation.
				return report, nil, snap, fmt.Errorf("%w: %w", ErrPublish, err)
			}
		}
		if err == nil {
			var retried sessionhost.Report
			var attached []sessionhost.Attached
			retried, attached, err = retry.TakeBack(ctx, written.Generation)
			if errors.Is(err, ErrCommit) {
				return report, nil, written, err
			}
			if err == nil {
				retried.Missing = append(retried.Missing, report.Missing...)
				retried.Unexpected = append(retried.Unexpected, report.Unexpected...)
				retried.Before = report.Before
				retried.Cause = cause.Error()
				return retried, attached, written, nil
			}
		}
	}
	for _, e := range append(slices.Clone(snap.Entries), snap.Companions...) {
		if panes[e.Conv] {
			continue
		}
		n.Retire(string(e.Conv))
		if rerr := host.Release(ctx, e.Ref(), "take back failed"); rerr != nil {
			n.Logf("runner conv=%s: release: %v", n.Short(string(e.Conv)), rerr)
		}
	}
	if cerr := store.Commit(snap.Generation); cerr != nil {
		n.Logf("runner handover: close generation %d: %v", snap.Generation, cerr)
	}
	return report, nil, snap, fmt.Errorf("%w; taking back the rest: %w", cause, err)
}
