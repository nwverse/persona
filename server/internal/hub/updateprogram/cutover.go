package updateprogram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/secretkey"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

const defaultControlledQuiesceWait = 2 * time.Minute

type prepareControlledDeps struct {
	Dir           string
	Now           func() time.Time
	Logf          func(string, ...any)
	ClearProgress func()
	Progress      func(candidate installupgrade.CandidateID, id installupgrade.AttemptID, phase proto.HubUpgradePhase, percent *int)
}

// PrepareControlledDeps configures PrepareControlled.
type PrepareControlledDeps = prepareControlledDeps

// PrepareControlled journals a controlled switch intent and binds the pending and development-adoption markers
// to the resulting attempt ID before any program is replaced.
func PrepareControlled(d PrepareControlledDeps, p *update.Pending, plan installupgrade.CutoverPlan) error {
	now := d.Now
	if now == nil {
		now = time.Now
	}
	state := InstallState(d.Dir)
	candidate := installupgrade.NewCandidateID()
	previous := []string{p.Prev}
	for _, program := range p.Programs {
		if program.Prev != "" {
			previous = append(previous, program.Prev)
		}
	}
	intent, err := installupgrade.NewSwitchIntent(candidate, state.BackupPath(candidate, now()), plan.Parts(), previous)
	if err != nil {
		return err
	}
	intent = intent.WithCutover(plan, p.ToBuild)
	id, err := state.BeginCutover(intent, func(id installupgrade.AttemptID) error {
		p.ControlledAttempt = id.String()
		if p.Development != nil {
			path := update.DevelopmentAdoptionPath(d.Dir)
			if err := update.Save(path, p); err != nil {
				return err
			}
			if err := secretkey.SyncDir(filepath.Dir(path)); err != nil {
				return err
			}
		}
		if err := update.Save(update.PendingPath(d.Dir), p); err != nil {
			return err
		}
		return secretkey.SyncDir(d.Dir)
	})
	if err != nil {
		if p.ControlledAttempt != "" {
			status, inspectErr := state.Inspect()
			if inspectErr == nil && status.Phase() == installupgrade.NoAttempt() {
				ClearFailedControlled(d.Dir, d.Logf, d.ClearProgress)
				update.ClearDevelopmentAdoption(d.Dir, *p)
			}
			return errors.Join(err, inspectErr)
		}
		return err
	}
	if d.Progress != nil {
		d.Progress(candidate, id, proto.HubUpgradePhaseBackingUp, new(0))
	}
	return nil
}

// ClearFailedControlled removes an uncommitted pending.json controlled marker and clears live progress.
func ClearFailedControlled(dir string, logf func(string, ...any), clearProgress func()) {
	if err := os.Remove(update.PendingPath(dir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		if logf != nil {
			logf("update: remove pending controlled marker: %v", err)
		}
	} else if err := secretkey.SyncDir(dir); err != nil {
		if logf != nil {
			logf("update: sync removal of the controlled marker: %v", err)
		}
	}
	if clearProgress != nil {
		clearProgress()
	}
}

type switchControlledDeps struct {
	Dir              string
	StorePending     func(*update.Pending)
	HasSlot          bool
	SlotSwitch       func(ctx context.Context, runPath string, build int64, requireIdle bool) error
	ForceRequested   func() bool
	RequestStop      func()
	StartWatch       func(prev, pendingPath string) error
	VerifyIdleRoster func() error
	BusyErr          error
}

// SwitchControlledDeps configures SwitchControlled.
type SwitchControlledDeps = switchControlledDeps

// SwitchControlled arms controlled shutdown handover on either an Edge-managed slot or a direct Hub process.
func SwitchControlled(d SwitchControlledDeps, p update.Pending) error {
	// The initiating HTTP handler may still hold a writer turn. The installer has its own lifetime, including
	// after the Edge releases the old slot and closes that HTTP connection.
	ctx := context.Background()
	storePending := func(pending *update.Pending) {
		if d.StorePending != nil {
			d.StorePending(pending)
		}
	}
	forced := d.ForceRequested != nil && d.ForceRequested()
	storePending(&p)
	if d.HasSlot {
		if d.SlotSwitch == nil {
			storePending(nil)
			return errors.New("controlled slot switch handler is unavailable")
		}
		err := d.SlotSwitch(ctx, p.RunPath(), p.ToBuild, !forced)
		if err != nil {
			storePending(nil)
		}
		return err
	}
	if d.RequestStop == nil {
		storePending(nil)
		return errors.New("controlled update needs a running Hub to stop")
	}
	if d.StartWatch == nil {
		storePending(nil)
		return errors.New("controlled update watchdog handler is unavailable")
	}
	if err := d.StartWatch(p.Prev, update.PendingPath(d.Dir)); err != nil {
		storePending(nil)
		return err
	}
	if !forced && d.VerifyIdleRoster != nil && d.VerifyIdleRoster() != nil {
		storePending(nil)
		if d.BusyErr != nil {
			return d.BusyErr
		}
		return errors.New("hub is busy")
	}
	d.RequestStop()
	return nil
}

type controlledShutdownDeps struct {
	Rollback RollbackDeps
	Lang     func() i18n.Lang
	HasSlot  bool
}

// ControlledShutdownDeps configures FinishControlledShutdown.
type ControlledShutdownDeps = controlledShutdownDeps

// FinishControlledShutdown runs after the previous Hub's last DB writes and pool close. The standby can
// read its configuration beforehand, but the durable writer acknowledgement is required before any dump.
func FinishControlledShutdown(d ControlledShutdownDeps, p update.Pending, stopped error) error {
	id, err := installupgrade.ParseAttemptID(p.ControlledAttempt)
	if err == nil {
		err = stopped
	}
	if err == nil {
		err = InstallState(d.Rollback.Dir).MarkQuiesced(id)
	}
	if d.HasSlot {
		return err // the Edge waits for process exit before activating the candidate
	}
	if err == nil {
		if d.Rollback.Exec == nil {
			err = errors.New("controlled shutdown exec handler is unavailable")
		} else if err = d.Rollback.Exec(p.RunPath()); err == nil {
			return nil
		}
	}
	lang := i18n.Default
	if d.Lang != nil {
		lang = d.Lang()
	}
	return errors.Join(err, Rollback(d.Rollback, p, updateText(lang, "reason_went_back")))
}

type executeControlledDeps struct {
	Dir            string
	ConfigDir      string
	DatabaseURL    string
	Topology       AssistantTopologyConfig
	Lang           i18n.Lang
	QuiesceWait    time.Duration
	Registry       func() installupgrade.Registry
	Policy         func() (json.RawMessage, error)
	Compatibility  func(db.MigrationTrack) db.CompatibilityPolicy
	Logf           func(string, ...any)
	Progress       func(candidate installupgrade.CandidateID, id installupgrade.AttemptID, phase proto.HubUpgradePhase, percent *int)
	NewBackup      func(cfgDir, fromVersion, toVersion string, builtin bool, lang i18n.Lang) (backup.ControlledBackup, error)
	DatabaseTarget func(part string) (backup.Target, error)
}

// ExecuteControlledDeps configures ExecuteControlled.
type ExecuteControlledDeps = executeControlledDeps

// ExecuteControlled verifies that the previous Hub quiesced, backs up and migrates the declared tracks,
// and returns a replay closure that publishes progress once the new Hub's event log is loaded.
func ExecuteControlled(ctx context.Context, d ExecuteControlledDeps, p update.Pending) (func(), error) {
	ctx, cancel := context.WithTimeout(ctx, hubedge.ControlledActivateWait-installupgrade.CutoverStartupReserve)
	defer cancel()
	lang := d.Lang
	if lang == "" {
		lang = i18n.Default
	}
	logf := d.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	state := InstallState(d.Dir).InLanguage(lang)
	status, err := state.Inspect()
	if err != nil {
		return nil, err
	}
	if !MatchesAttempt(status, p) || status.Phase() != installupgrade.Quiesced() {
		return nil, errors.New("previous Hub did not confirm that its database writers stopped")
	}
	if d.Topology.ServiceBound {
		quiesceWait := d.QuiesceWait
		if quiesceWait <= 0 {
			quiesceWait = defaultControlledQuiesceWait
		}
		stopCtx, stop := context.WithTimeout(ctx, quiesceWait)
		err := state.WaitBuiltinStopped(stopCtx)
		stop()
		if err != nil {
			return nil, fmt.Errorf("stop the built-in manager before backing up: %w", err)
		}
	}
	builtin := d.Topology.StartsBuiltin || d.Topology.ServiceBound || slices.Contains(status.Intent().Cutover().Parts(), "manager")
	newBackup := d.NewBackup
	if newBackup == nil {
		newBackup = backup.NewHubControlledBackup
	}
	archive, err := newBackup(d.ConfigDir, p.FromVersion, p.ToVersion, builtin, lang)
	if err != nil {
		return nil, err
	}
	parts := []string{db.HubMigrationTrack().String()}
	if builtin {
		parts = append(parts, db.ManagerMigrationTrack().String())
	}
	targetOf := d.DatabaseTarget
	if targetOf == nil {
		targetOf = func(part string) (backup.Target, error) {
			return ControlledDatabaseTarget(d.DatabaseURL, d.ConfigDir, d.Topology, part)
		}
	}
	var targets []backup.Target
	for _, part := range parts {
		target, err := targetOf(part)
		if err != nil {
			return nil, err
		}
		targets = append(targets, target)
	}
	// There are no HTTP listeners during the stopped backup. Replay the safe progress after loading the old
	// Hub's event log, so clients that were disconnected can see the completed backup and the new phase.
	var progress []int
	programs := append([]update.Swapped{{Target: p.Target, Prev: p.Prev}}, p.Programs...)
	var registry installupgrade.Registry
	if d.Registry != nil {
		registry = d.Registry()
	}
	err = state.ExecuteCutover(ctx, status.AttemptID(), registry, d.Policy, d.Compatibility, targets, archive, programs, func(percent int) {
		progress = append(progress, percent)
	}, nil, logf)
	if err != nil {
		return nil, err
	}
	candidate, attempt := status.CandidateID(), status.AttemptID()
	return func() {
		if d.Progress == nil {
			return
		}
		for _, percent := range progress {
			d.Progress(candidate, attempt, proto.HubUpgradePhaseBackingUp, &percent)
		}
		d.Progress(candidate, attempt, proto.HubUpgradePhaseSwitching, nil)
		d.Progress(candidate, attempt, proto.HubUpgradePhaseMayCommit, nil)
		d.Progress(candidate, attempt, proto.HubUpgradePhaseConfirming, nil)
	}, nil
}

// ConfirmControlled validates a committed cutover attempt and returns its resolution callback.
func ConfirmControlled(dir string, build int64, p update.Pending) (func() error, error) {
	store := InstallState(dir)
	status, err := store.Inspect()
	if err != nil {
		return nil, err
	}
	if p.ControlledAttempt == "" && status.Phase() == installupgrade.NoAttempt() {
		return nil, nil
	}
	if status.Phase() != installupgrade.Committed() || !MatchesCutoverCandidate(status, p) || p.ToBuild != build {
		return nil, installupgrade.ErrInstallState
	}
	return func() error { return store.Resolve(status.AttemptID()) }, nil
}
