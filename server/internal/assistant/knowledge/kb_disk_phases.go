package knowledge

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/heavydisk"
)

// diskRetryImmediately keeps host contention due, but paces failed full scans.
// Separate phase bookkeeping survives successful initial admission, deduplicating
// repeated scan failures without including private paths or remote details.
func (c *Component) diskRetryImmediately(ctx context.Context, step string, err error) bool {
	if errors.Is(err, heavydisk.ErrBusy) {
		c.heavyDisk.yield(c.kbLogf(), step, "lock_held")
		return true
	}
	if ctx.Err() != nil {
		return true
	}
	reason := "scan_failed"
	if errors.Is(err, context.DeadlineExceeded) {
		reason = "phase_timeout"
	} else if errors.Is(err, heavydisk.ErrPhase) {
		reason = "phase_deferred"
	}
	c.heavyDisk.yield(c.kbLogf(), step+"_phase", reason)
	return false
}

// Each startup pass rechecks host admission. Pure local passes retain a short
// cooperative disk phase; mixed passes release before any index callback.
func (c *Component) kbStartupPass(ctx context.Context, e *kb.Engine, step int) bool {
	session, ok := c.beginHeavyDisk(ctx, e, kbHeavyStartup, false)
	if !ok {
		return false
	}
	ctx = heavydisk.WithPhases(ctx, session)
	if step != 1 && step != 5 {
		phase, end, err := heavydisk.BeginPhase(ctx)
		if err != nil {
			c.diskRetryImmediately(ctx, kbHeavyStartup, err)
			return false
		}
		defer end()
		ctx = phase
	}
	switch step {
	case 0:
		// Projects from before keywords existed get them at their next rewrite: the active ones are rewritten now (a
		// few a run), so their Moments (company feed) posts can be found. Once: a marker in the data directory says it
		// ran, and later starts mark nothing (kb/moments_link.go).
		if n := e.SeedKeywords(60 * 24 * time.Hour); n > 0 {
			c.host.Logf("kb: %d project(s) to be rewritten for their keywords", n)
		}
	case 1:
		if n := e.IgnoreNoiseProjects(); n > 0 {
			c.host.Logf("kb: %d project(s) from notifications marked ignored", n)
		}
	case 2:
		if n := e.PruneProjectAliases(); n > 0 {
			c.host.Logf("kb: took %d alias(es) off projects: other projects' names, too generic, or past the bound", n)
		}
	case 3:
		if changed, err := e.WriteIndex(); err != nil {
			c.host.Logf("kb: refresh INDEX.md: %v", err)
		} else if changed {
			c.host.Logf("kb: refreshed INDEX.md")
		}
	case 4:
		if orphans := e.Store.OrphanChatDirs(); len(orphans) > 0 {
			c.host.Logf("kb: found %d orphan chat dir(s) without meta.json", len(orphans))
		}
	case 5:
		if n := e.DedupeLarkSyncChats(); n > 0 {
			c.host.Logf("kb: removed %d duplicate larksync message(s) already archived by the gateway", n)
		}
	case 6:
		scan, done := c.archiveControl.scan(ctx)
		defer done()
		if rep, err := e.ReconcileLegacyItemMetadata(scan); err != nil {
			if scan.Err() != nil {
				return false
			}
			c.host.Logf("kb: legacy item metadata reconciliation: %v", err)
		} else if rep.Writes > 0 {
			c.host.Logf("kb: reconciled legacy item metadata on %d item(s) (complete body %d, authored %d)",
				rep.Writes, rep.BodyStatesSet, rep.AuthoredAdded)
		}
	}
	return ctx.Err() == nil
}
