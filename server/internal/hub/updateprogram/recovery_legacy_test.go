package updateprogram

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// The two functions below are the startup recovery and the Edge restore exactly as they were before the shared
// recovery decision (#42316). They are the reference of TestRecoveryMatchesLegacy: do not edit them with the code.

func legacyRecover(b *Boot) (bool, error) {
	b.controlledBoot = nil
	logf := b.rollback.logf()
	store := InstallState(b.dir)
	status, err := store.Inspect()
	if err != nil {
		return false, err
	}
	phase := status.Phase()
	// Restore a watchdog-claimed pending.json.watch before the Committed branch: a power loss can leave the claim
	// behind after Committed, and that branch needs pending.json to resume confirmation.
	if err := update.Unclaim(update.PendingPath(b.dir)); err != nil {
		logf("update: put back the watchdog's claim on the pending marker: %v", err)
	}
	if phase == installupgrade.Committed() {
		if p, ok := CommittedHubCandidate(b.dir, status); ok && p.ToBuild == b.build {
			if b.mustConfirm != nil {
				b.mustConfirm()
			}
			return true, nil // the committed candidate resumes at confirmation
		}
		return false, installupgrade.ErrInstallState
	}
	adoption, adopting := LoadAdoption(b.dir)
	if adopting && adoption.InstallComplete && adoption.ToBuild == b.build {
		id, _ := installupgrade.ParseAttemptID(adoption.ControlledAttempt)
		switch {
		case status.Resolved(id), adoption.ControlledAttempt == "" && phase == installupgrade.NoAttempt():
			return false, nil
		default:
			return false, installupgrade.ErrInstallState
		}
	}
	switch phase {
	case installupgrade.NoAttempt(), installupgrade.Prepared(), installupgrade.Quiesced(), installupgrade.RollingBack():
	default:
		return false, installupgrade.ErrInstallState
	}
	var p update.Pending
	ok, err := update.Load(update.PendingPath(b.dir), &p)
	if !status.Intent().Cutover().Empty() {
		if err != nil || !ok || !MatchesCutoverCandidate(status, p) {
			return false, installupgrade.ErrInstallState
		}
		if b.build == p.FromBuild {
			return false, FinishPreCutoverRollback(b.rollback, p, b.text("reason_went_back"))
		}
		if b.build != p.ToBuild {
			return false, installupgrade.ErrInstallState
		}
		if phase == installupgrade.RollingBack() || !p.ControlledReady {
			return true, Rollback(b.rollback, p, b.text("reason_went_back"))
		}
		b.controlledBoot = &p
	} else if handled, reconcileErr := installupgrade.ReconcileNoAttemptPending(status, b.dir, p, err, b.build); handled {
		// Retired pre-commit rollback (strict evidence) or the historical unpublished reserve.
		return false, reconcileErr
	}
	if phase != installupgrade.NoAttempt() || p.ControlledAttempt != "" {
		if err != nil || !ok || !MatchesAttempt(status, p) || p.ToBuild != b.build {
			return false, installupgrade.ErrInstallState
		}
		if phase == installupgrade.RollingBack() {
			return true, Rollback(b.rollback, p, b.text("reason_went_back"))
		}
	}
	if err != nil {
		return false, nil
	}
	if !ok {
		// The adoption journal is durable before the first replacement. A
		// crash before pending.json must restore the whole transaction too.
		if adopting && adoption.RecoveryReady && !adoption.InstallComplete &&
			(b.build == adoption.FromBuild || b.build == adoption.ToBuild) {
			if adoption.ControlledAttempt != "" && phase == installupgrade.NoAttempt() && b.build == adoption.FromBuild {
				// An unpublished intent or a completed pre-commit rollback left only its adoption record.
				update.ClearDevelopmentAdoption(b.dir, adoption)
				return false, nil
			}
			return RecoverInterruptedInstall(b.rollback, b.build, adoption, b.text("reason_went_back"))
		}
		return false, nil
	}
	if p.Development == nil && p.ControlledAttempt == "" && p.RecoveryReady && !p.InstallComplete &&
		(b.build == p.FromBuild || b.build == p.ToBuild) {
		return RecoverInterruptedInstall(b.rollback, b.build, p, b.text("reason_went_back"))
	}
	if p.ToBuild != b.build {
		if b.build == p.FromBuild {
			if p.RecoveryReady || p.Development != nil {
				if err := RestorePrograms(b.rollback, p); err != nil {
					logf("update: restore failed, recovery retained: %v", err)
					return false, err
				}
				update.ClearDevelopmentAdoption(b.dir, p)
			}
			MarkRolledBack(b.dir, p, b.text("reason_went_back"), logf)
		} else {
			_ = os.Remove(update.PendingPath(b.dir)) // replaced by a build deployed straight from master: not a failure
		}
		return false, nil
	}
	if b.mustConfirm != nil {
		b.mustConfirm()
	}
	// A fully installed marker written by an older Hub also gains the confirmation receipt upon claiming it.
	p.InstallComplete = true
	p.Starts++
	if err := update.Save(update.PendingPath(b.dir), p); err != nil {
		// Without the count on disk every restart reads the same Starts, so a build that keeps crashing would never
		// reach MaxStarts: go back to the version that ran before while this process still can.
		logf("update: save start count: %v", err)
		if err := Rollback(b.rollback, p, b.text("reason_marker_unsaved")); err != nil {
			return false, err
		}
		return true, nil
	}
	if p.Starts > MaxStarts {
		if err := Rollback(b.rollback, p, b.text("reason_no_start", i18n.Args{"count": p.Starts - 1})); err != nil {
			return false, err
		}
	}
	return true, nil
}

func legacyRestoreEdgeUpdate(dir string, build int64, cause error, logf func(string, ...any)) (string, bool, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	var p update.Pending
	ok, err := update.Load(update.PendingPath(dir), &p)
	store := InstallState(dir)
	if err != nil || !ok || (build != 0 && p.ToBuild != build) {
		status, inspectErr := store.Inspect()
		// Confirmation retires pending before resolving the attempt. The serving build still owns the commit.
		if err == nil && !ok && inspectErr == nil && build != 0 && status.Phase() == installupgrade.Committed() &&
			status.Intent().IsCutoverBuild(build) {
			return "", false, fmt.Errorf("%w: %w", hubedge.ErrUpdateCommitted, installupgrade.ErrInstallState)
		}
		if inspectErr != nil || status.Phase() != installupgrade.NoAttempt() {
			return "", false, errors.Join(installupgrade.ErrInstallState, inspectErr)
		}
		return "", false, err
	}
	if err := store.RollbackPrograms(p.ControlledAttempt, func() error { return update.RestoreAll(p) }); err != nil {
		if p.ControlledAttempt != "" && errors.Is(err, installupgrade.ErrInstallState) {
			if status, inspectErr := store.Inspect(); inspectErr == nil {
				id, _ := installupgrade.ParseAttemptID(p.ControlledAttempt)
				if status.Resolved(id) {
					return "", false, nil
				}
				if MatchesAttempt(status, p) && status.Phase() == installupgrade.Committed() {
					return "", false, fmt.Errorf("%w: %w", hubedge.ErrUpdateCommitted, err)
				}
			}
		}
		logf("hub edge: restore %s: %v", p.Prev, err)
		return "", false, err
	}
	l := i18n.Default
	reason := i18n.T(l, "hub-selfupdate.reason_not_confirmed")
	if cause != nil {
		reason = i18n.T(l, "hub-selfupdate.reason_no_takeover", i18n.Args{"error": cause.Error()})
	}
	if err := update.Save(update.RolledBackPath(dir), update.RolledBack{FromVersion: p.FromVersion, ToVersion: p.ToVersion,
		ToBuild: p.ToBuild, Started: p.Started, At: time.Now(), Reason: reason, Auto: p.Auto, Development: p.Development, Backup: p.Backup}); err != nil {
		logf("hub edge: save rollback marker: %v", err)
		return "", false, err
	}
	if err := os.Remove(update.PendingPath(dir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", false, err
	}
	update.ClearDevelopmentAdoption(dir, p)
	return p.RunPath(), true, nil
}
