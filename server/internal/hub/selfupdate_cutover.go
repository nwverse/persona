package hub

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/secretkey"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

var hubCutoverRegistry = installupgrade.HubMigrationRegistry

func (u *updater) loadStartupConfig() (*Config, error) {
	if u.controlledBoot != nil {
		return runningHubConfig()
	}
	return LoadConfig()
}

func (u *updater) prepareControlled(p *update.Pending, plan installupgrade.CutoverPlan) error {
	state := installState(u.dir)
	candidate := installupgrade.NewCandidateID()
	previous := []string{p.Prev}
	for _, program := range p.Programs {
		if program.Prev != "" {
			previous = append(previous, program.Prev)
		}
	}
	intent, err := installupgrade.NewSwitchIntent(candidate, state.BackupPath(candidate, time.Now()), plan.Parts(), previous)
	if err != nil {
		return err
	}
	intent = intent.WithCutover(plan, p.ToBuild)
	id, err := state.BeginCutover(intent, func(id installupgrade.AttemptID) error {
		p.ControlledAttempt = id.String()
		if err := update.Save(update.PendingPath(u.dir), p); err != nil {
			return err
		}
		return secretkey.SyncDir(u.dir)
	})
	if err != nil {
		if p.ControlledAttempt != "" {
			status, inspectErr := state.Inspect()
			if inspectErr == nil && status.Phase() == installupgrade.NoAttempt() {
				u.clearFailedControlled()
			}
			return errors.Join(err, inspectErr)
		}
		return err
	}
	u.controlledProgress(candidate, id, proto.HubUpgradePhaseBackingUp, new(0))
	return nil
}

func (u *updater) switchControlled(p update.Pending) error {
	// The initiating HTTP handler may still hold a writer turn. The installer has its own lifetime, including
	// after the Edge releases the old slot and closes that HTTP connection.
	ctx := context.Background()
	u.cutoverShutdown.Store(&p)
	if u.h.slot != nil {
		err := u.h.slot.SwitchControlled(ctx, p.RunPath(), p.ToBuild)
		if err != nil {
			u.cutoverShutdown.Store(nil)
		}
		return err
	}
	if u.requestCutoverStop == nil {
		u.cutoverShutdown.Store(nil)
		return errors.New("controlled update needs a running Hub to stop")
	}
	if err := u.startWatch(p.Prev, update.PendingPath(u.dir)); err != nil {
		u.cutoverShutdown.Store(nil)
		return err
	}
	u.requestCutoverStop()
	return nil
}

// finishControlledShutdown runs after the previous Hub's last DB writes and pool close. The standby can
// read its configuration beforehand, but the durable writer acknowledgement is required before any dump.
func (u *updater) finishControlledShutdown(p update.Pending, stopped error) error {
	id, err := installupgrade.ParseAttemptID(p.ControlledAttempt)
	if err == nil {
		err = stopped
	}
	if err == nil {
		err = installState(u.dir).MarkQuiesced(id)
	}
	if u.h.slot != nil {
		return err // the Edge waits for process exit before activating the candidate
	}
	if err == nil {
		err = u.exec(p.RunPath())
		if err == nil {
			return nil
		}
	}
	return errors.Join(err, u.rollback(p, su(u.h.userLang(), "reason_went_back")))
}

func (u *updater) finishPreCutoverRollback(p update.Pending) error {
	if err := u.restorePrograms(p); err != nil {
		return err
	}
	u.markRolledBack(p, su(u.h.userLang(), "reason_went_back"))
	update.ClearDevelopmentAdoption(u.dir, p)
	return nil
}

func (u *updater) failedControlledStart(p update.Pending, cause error) error {
	state, err := installState(u.dir).Inspect()
	if err == nil && matchesAttempt(state, p) && (state.Phase() == installupgrade.Prepared() || state.Phase() == installupgrade.Quiesced()) {
		return errors.Join(cause, u.rollback(p, su(u.h.userLang(), "reason_went_back")))
	}
	return errors.Join(installupgrade.ErrInstallState, cause, err)
}

func (u *updater) executeControlled(p update.Pending) (func(), error) {
	ctx, cancel := context.WithTimeout(context.Background(), hubedge.ControlledActivateWait-30*time.Second)
	defer cancel()
	state := installState(u.dir).InLanguage(u.h.userLang())
	status, err := state.Inspect()
	if err != nil {
		return nil, err
	}
	if !matchesAttempt(status, p) || status.Phase() != installupgrade.Quiesced() {
		return nil, errors.New("previous Hub did not confirm that its database writers stopped")
	}
	if u.h.cfg.Assistant.ServiceBound() {
		stopCtx, stop := context.WithTimeout(ctx, developmentQuiesceWait)
		err := state.WaitBuiltinStopped(stopCtx)
		stop()
		if err != nil {
			return nil, fmt.Errorf("stop the built-in manager before backing up: %w", err)
		}
	}
	archive, err := u.controlledArchive(p, status.Intent().Cutover())
	if err != nil {
		return nil, err
	}
	target := func(part string) (backup.Target, error) { return controlledDatabaseTarget(u.h.cfg, part) }
	// There are no HTTP listeners during the stopped backup. Replay the safe progress after loading the old
	// Hub's event log, so clients that were disconnected can see the completed backup and the new phase.
	var progress []int
	err = state.ExecuteCutover(ctx, status.AttemptID(), hubCutoverRegistry(), target, archive, func(percent int) {
		progress = append(progress, percent)
	}, nil, u.h.logf)
	if err != nil {
		return nil, err
	}
	candidate, attempt := status.CandidateID(), status.AttemptID()
	return func() {
		for _, percent := range progress {
			u.controlledProgress(candidate, attempt, proto.HubUpgradePhaseBackingUp, &percent)
		}
		u.controlledProgress(candidate, attempt, proto.HubUpgradePhaseSwitching, nil)
		u.controlledProgress(candidate, attempt, proto.HubUpgradePhaseMayCommit, nil)
		u.controlledProgress(candidate, attempt, proto.HubUpgradePhaseConfirming, nil)
	}, nil
}

func (u *updater) controlledArchive(p update.Pending, plan installupgrade.CutoverPlan) (backup.ControlledBackup, error) {
	home := u.h.cfg.dir
	files := []string{filepath.Join(home, "hub.json"), filepath.Join(home, "docker", "db-password")}
	keys := []string{filepath.Join(home, managerconf.SecretKey)}
	if u.h.cfg.Assistant.StartsBuiltin() || u.h.cfg.Assistant.ServiceBound() || slices.Contains(plan.Parts(), "manager") {
		files = append(files, managerconf.DefaultFile(home))
		for _, name := range managerconf.OwnFiles {
			files = append(files, filepath.Join(managerconf.DefaultDir(home), name), filepath.Join(home, name))
		}
		keys = append(keys, filepath.Join(managerconf.DefaultDir(home), managerconf.SecretKey))
	}
	for _, key := range keys {
		next, err := filepath.Glob(secretkey.NextGlob(key))
		if err != nil {
			return backup.ControlledBackup{}, err
		}
		files = append(files, key, secretkey.PrevPath(key))
		files = append(files, next...)
	}
	slices.Sort(files)
	return backup.NewControlledBackup(home, p.FromVersion, p.ToVersion, slices.Compact(files), u.h.userLang()), nil
}

func (u *updater) controlledProgress(candidate installupgrade.CandidateID, id installupgrade.AttemptID, phase proto.HubUpgradePhase, percent *int) {
	u.mu.Lock()
	var checks []proto.HubUpgradeCheck
	if u.upgradeStatus != nil {
		checks = u.upgradeStatus.Checks
	}
	u.setUpgradeStatusLocked(proto.HubUpgradeCandidateID(candidate.String()), checks,
		&proto.HubUpgradeAttempt{ID: proto.HubUpgradeAttemptID(id.String()), Phase: phase, Percent: percent})
	u.mu.Unlock()
	u.broadcastStatus()
}

func (u *updater) clearControlledProgress() {
	u.mu.Lock()
	u.setUpgradeStatusLocked("", nil, nil)
	u.mu.Unlock()
}

func (u *updater) clearFailedControlled() {
	if err := os.Remove(update.PendingPath(u.dir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		u.h.logf("update: remove pending controlled marker: %v", err)
	} else if err := secretkey.SyncDir(u.dir); err != nil {
		u.h.logf("update: sync removal of the controlled marker: %v", err)
	}
	u.clearControlledProgress()
}
