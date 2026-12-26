package updateprogram

import (
	"context"
	"errors"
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
	Standby           bool // the previous Hub still serves while this one starts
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
	standby        bool
	lang           func() i18n.Lang
	rollback       RollbackDeps
	mustConfirm    func()
	controlledBoot *update.Pending
}

// NewBoot constructs a startup update lifecycle controller for one process boot.
func NewBoot(opts BootOptions) *Boot {
	return &Boot{
		dir:     opts.Dir,
		build:   opts.Build,
		standby: opts.Standby,
		lang:    opts.Lang,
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
// decideRecovery picks the step; this reads the records and carries the step out.
func (b *Boot) Recover() (bool, error) {
	b.controlledBoot = nil
	logf := b.rollback.logf()
	status, err := InstallState(b.dir).Inspect()
	if err != nil {
		return false, err
	}
	// Restore a claimed pending.json.watch before reading the records: a power loss can leave the claim behind, also
	// after Committed, and resuming confirmation needs pending.json.
	if err := update.Unclaim(update.PendingPath(b.dir)); err != nil {
		logf("update: put back the claim on the pending marker: %v", err)
	}
	f, loadErr := readRecoveryFacts(b.dir, status)
	f.event, f.build = hubStarted, b.build
	if b.standby {
		f.role = standbyRole
	}
	d := decideRecovery(f)
	p, wentBack := d.record, b.text("reason_went_back")
	switch d.step {
	case stepContinue:
		return false, nil
	case stepConfirm:
		b.awaitConfirmation()
		return true, nil // the committed candidate resumes at confirmation
	case stepCleanResidue:
		_, err := installupgrade.ReconcileNoAttemptPending(status, b.dir, p, loadErr, b.build)
		return false, err
	case stepDropReserve:
		update.ClearDevelopmentAdoption(b.dir, p)
		return false, nil
	case stepRollBack:
		return true, Rollback(b.rollback, p, wentBack)
	case stepRecoverInstall:
		return RecoverInterruptedInstall(b.rollback, b.build, p, wentBack)
	case stepFinishRollback:
		return false, FinishPreCutoverRollback(b.rollback, p, wentBack)
	case stepRecordRollback:
		if p.RecoveryReady || p.Development != nil {
			if err := RestorePrograms(b.rollback, p); err != nil {
				logf("update: restore failed, recovery retained: %v", err)
				return false, err
			}
			update.ClearDevelopmentAdoption(b.dir, p)
		}
		MarkRolledBack(b.dir, p, wentBack, logf)
		return false, nil
	case stepSupersede:
		_ = os.Remove(update.PendingPath(b.dir)) // replaced by a build deployed straight from master: not a failure
		return false, nil
	case stepWait, stepActivate, stepTry, stepGiveUp:
		if !status.Intent().Cutover().Empty() {
			b.controlledBoot = &p
		}
		b.awaitConfirmation()
		return b.countStart(&p, d.step == stepGiveUp)
	}
	return false, installupgrade.ErrInstallState
}

func (b *Boot) awaitConfirmation() {
	if b.mustConfirm != nil {
		b.mustConfirm()
	}
}

// countStart records this start of the candidate and goes back when it was one too many.
func (b *Boot) countStart(p *update.Pending, tooMany bool) (bool, error) {
	logf := b.rollback.logf()
	// A fully installed marker written by an older Hub also gains the confirmation receipt upon claiming it.
	p.InstallComplete = true
	p.Starts++
	err := update.SaveExisting(update.PendingPath(b.dir), *p)
	if errors.Is(err, os.ErrNotExist) {
		// A supervisor claimed the marker after it was read and is going back. Writing the count would bring the marker
		// back and let this build confirm what is being undone. Without the marker it stays unconfirmed until replaced.
		logf("update: the pending marker was claimed for going back: this start is not counted")
		return true, nil
	}
	if err != nil {
		// Without the count on disk every restart reads the same Starts, so a build that keeps crashing would never
		// reach MaxStarts: go back to the version that ran before while this process still can.
		logf("update: save start count: %v", err)
		if err := Rollback(b.rollback, *p, b.text("reason_marker_unsaved")); err != nil {
			return false, err
		}
		return true, nil
	}
	if tooMany {
		if err := Rollback(b.rollback, *p, b.text("reason_no_start", i18n.Args{"count": p.Starts - 1})); err != nil {
			return false, err
		}
	}
	return true, nil
}
