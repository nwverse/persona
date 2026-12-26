package updateprogram

import (
	"context"
	"os"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// MaxStarts is how many times a newly installed build may start before the watchdog rolls it back.
const MaxStarts = 3

// bootOptions configures a Boot lifecycle controller. Pre-Hub callers provide Dir, Build, Logf, and Exec and leave
// ConfigDir, Lang, MirrorSent, OnInstallStateErr, and MustConfirm unset so startup recovery never depends on a
// half-initialized Hub, Config, database, or push handle.
type bootOptions struct {
	Dir               string
	Build             int64
	ConfigDir         string
	Lang              func() i18n.Lang
	Logf              func(string, ...any)
	Exec              func(path string) error
	MirrorSent        func(context.Context) error
	OnInstallStateErr func(update.Pending)
	MustConfirm       func()
}

// BootOptions configures NewBoot.
type BootOptions = bootOptions

// Boot owns pre-Hub startup recovery and pre-commit controlled-start rollback without requiring a Hub, Config,
// database, or push handle.
type Boot struct {
	dir            string
	build          int64
	lang           func() i18n.Lang
	rollback       RollbackDeps
	mustConfirm    func()
	controlledBoot *update.Pending
}

// NewBoot constructs a startup update lifecycle controller for one process boot.
func NewBoot(opts BootOptions) *Boot {
	return &Boot{
		dir:   opts.Dir,
		build: opts.Build,
		lang:  opts.Lang,
		rollback: RollbackDeps{
			Dir:               opts.Dir,
			ConfigDir:         opts.ConfigDir,
			Logf:              opts.Logf,
			Exec:              opts.Exec,
			MirrorSent:        opts.MirrorSent,
			OnInstallStateErr: opts.OnInstallStateErr,
		},
		mustConfirm: opts.MustConfirm,
	}
}

// ControlledBoot returns the controlled cutover candidate selected during Recover, or nil for an ordinary start.
func (b *Boot) ControlledBoot() *update.Pending { return b.controlledBoot }

// FailedControlledStart rolls back a controlled candidate that failed to start before crossing the commit fence.
func (b *Boot) FailedControlledStart(p update.Pending, cause error) error {
	return FailedControlledStart(b.rollback, p, cause, b.text("reason_went_back"))
}

func (b *Boot) text(name string, args ...i18n.Args) string {
	lang := i18n.Default
	if b.lang != nil {
		lang = b.lang()
	}
	return updateText(lang, name, args...)
}

// Recover runs once, first thing when the hub starts, before config or database work. It says whether this
// process has an update of its own to confirm. Recovery failures stop startup before config/database work.
func (b *Boot) Recover() (bool, error) {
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
