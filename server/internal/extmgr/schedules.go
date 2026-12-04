// The extension scheduler's arm/pause loop (#13402, design sections 7.1, 7.2 and 12).
//
// One scheduler lives on the extension Manager. It keeps the rows of the `extension_schedules` table in step with
// the registry: a declared job is armed when its extension is installed and on, its manifest speaks the protocol and
// the job's own contribution switch is on; it is paused (row and run history kept) when the extension is disabled,
// cannot run on this hub, is dormant because its module is off, the job's contribution is switched off, or an
// upgrade drops the job. A job that comes back, or whose timing changed, is armed again from the current instant with
// no catch-up; a reinstall with a new installed_at resets the history; an uninstall or a rename deletes the rows.
//
// This slice adds only the loop skeleton and the reconcile transitions. It never claims a row and never calls
// `schedule.run`: claiming under the database lease and dispatching runs are the next slice (schedules_run.go). The
// loop wakes immediately on a registry change (schedulesChanged) and otherwise reconciles every scheduleTick (30 s);
// its sleep is the earliest due time capped to that tick. A mesh member reconciles the same way and only skips
// claims later (design 7.8).
package extmgr

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/cronrule"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
)

// scheduleStore is the subset of *db.DB the scheduler uses. The signatures are exactly those of the package db
// methods (server/internal/db/extension_schedules.go); tests supply memScheduleStore.
type scheduleStore interface {
	ExtensionSchedules(ctx context.Context, extension string) ([]db.ExtensionScheduleRow, error)
	ArmExtensionSchedule(ctx context.Context, row db.ExtensionScheduleRow) error
	PauseExtensionSchedule(ctx context.Context, key db.ExtensionScheduleKey, at time.Time) error
	DeleteExtensionSchedules(ctx context.Context, extension string) error
	ClaimExtensionSchedule(ctx context.Context, key db.ExtensionScheduleKey, token string, lease time.Duration,
		decide func(now time.Time, row db.ExtensionScheduleRow) (db.ExtensionScheduleClaim, bool)) (db.ExtensionScheduleRow, bool, error)
	StartExtensionScheduleRun(ctx context.Context, key db.ExtensionScheduleKey, token string, at time.Time) (bool, error)
	FinishExtensionScheduleRun(ctx context.Context, key db.ExtensionScheduleKey, token string,
		record json.RawMessage, retryAt time.Time) (bool, error)
}

var _ scheduleStore = (*db.DB)(nil)

// scheduler reconciles declared extension jobs with their stored rows. It owns no process and dispatches nothing in
// this slice; the runner added by T9 uses jobs and the same store.
type scheduler struct {
	h     *Manager
	store scheduleStore
	// wake is a one-slot kick delivered by every registry change; a non-blocking send coalesces bursts.
	wake chan struct{}
	// now is the clock for arming and pause stamps (time.Now in production; tests inject a fixed clock).
	now func() time.Time

	mu   sync.Mutex
	jobs map[db.ExtensionScheduleKey]scheduleJob
}

// scheduleJob is one runnable declared job as of the last reconcile, kept for the runner.
type scheduleJob struct {
	trigger     scheduleTrigger
	installedAt time.Time
	ext         string
	item        wire.ScheduleItem
}

// newScheduler builds the Manager's scheduler with its wake channel and clock. The store is resolved when the loop
// starts (the Manager's store is the database in production; tests inject an in-memory store).
func newScheduler(h *Manager) *scheduler {
	return &scheduler{
		h:    h,
		wake: make(chan struct{}, 1),
		now:  time.Now,
		jobs: map[db.ExtensionScheduleKey]scheduleJob{},
	}
}

// scheduleLoop is the scheduler's background loop. It starts only after Run has loaded the extensions and closed
// h.started, so the first reconcile sees the full registry. A Manager whose store has no schedule table (a test
// store, or a build without the migration) logs once and idles; nothing else in the manager depends on it.
func (h *Manager) scheduleLoop(ctx context.Context) {
	select {
	case <-h.started:
	case <-ctx.Done():
		return
	}
	s := h.schedules
	if s == nil {
		return
	}
	if s.store == nil {
		ss, ok := h.store.(scheduleStore)
		if !ok {
			h.logf("extension schedules: the manager store does not keep extension_schedules; the scheduler is idle")
			return
		}
		s.store = ss
	}
	for {
		s.reconcile(ctx)
		wait := scheduleTick
		if rows, err := s.store.ExtensionSchedules(ctx, ""); err != nil {
			h.logf("extension schedules: list rows for the next wait: %v", err)
		} else {
			wait = scheduleWait(s.now(), rows)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-s.wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// scheduleWait is the sleep until the next reconcile: the earliest wake of a non-paused row — its next_due, or its
// lease_until while an occurrence is leased (so a crashed run is claimed at lease expiry) — minus now, capped to
// scheduleTick so the loop still reconciles on the 30 s beat, and floored at one second. Rows with neither a due
// nor a lease wait the full tick.
func scheduleWait(now time.Time, rows []db.ExtensionScheduleRow) time.Duration {
	var earliest time.Time
	for _, row := range rows {
		if !row.PausedAt.IsZero() {
			continue
		}
		var wake time.Time
		switch {
		case row.LeaseToken != "" && !row.LeaseUntil.IsZero():
			wake = row.LeaseUntil
		case !row.NextDue.IsZero():
			wake = row.NextDue
		}
		if wake.IsZero() {
			continue
		}
		if earliest.IsZero() || wake.Before(earliest) {
			earliest = wake
		}
	}
	if earliest.IsZero() {
		return scheduleTick
	}
	d := earliest.Sub(now)
	if d > scheduleTick {
		return scheduleTick
	}
	if d < time.Second {
		return time.Second
	}
	return d
}

// schedulesChanged kicks the scheduler after a registry change (install, upgrade, remove, enable/disable or
// contribution switch). The send is non-blocking: a pending kick already wakes the loop and the next reconcile reads
// the whole registry, so coalescing loses no transition.
func (h *Manager) schedulesChanged() {
	s := h.schedules
	if s == nil || s.wake == nil {
		return
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// deleteExtensionSchedules removes every schedule row of one extension (uninstall or a rename's old id). It uses the
// scheduler's injected store in tests and otherwise the Manager's database store; a store without the table is a
// no-op. A failure is logged with ids only, never the row contents.
func (h *Manager) deleteExtensionSchedules(ctx context.Context, id string) {
	s := h.schedules
	var ss scheduleStore
	switch {
	case s != nil && s.store != nil:
		ss = s.store
	case h.store != nil:
		if candidate, ok := h.store.(scheduleStore); ok {
			ss = candidate
		}
	}
	if ss == nil {
		return
	}
	if err := ss.DeleteExtensionSchedules(ctx, id); err != nil {
		h.logf("extension schedules: delete rows for extension %q: %v", id, err)
	}
}

// reconcile brings every stored row in line with the registry once. It builds the wanted jobs from the effective
// manifests (the manifest with switched-off contributions removed), arms missing/changed/paused rows from now, and
// pauses rows whose job is no longer wanted. Registry or store errors are logged and leave the next tick to retry.
func (s *scheduler) reconcile(ctx context.Context) {
	ps := s.h.extensions
	if ps == nil || ps.reg == nil || s.store == nil {
		return
	}
	now := s.now()
	loc := s.h.userLocation()

	jobs := make(map[db.ExtensionScheduleKey]scheduleJob)
	wanted := make(map[db.ExtensionScheduleKey]struct{})
	for _, p := range ps.reg.List() {
		// Runnable per design 7.1: listed by the registry, enabled, without a compatibility/package problem and
		// speaking the process protocol. p.Manifest is the effective manifest (switched-off items removed).
		if !p.Record.Enabled || p.Problem != "" || p.Manifest == nil || !p.Manifest.Runtime.SpeaksRPC() {
			continue
		}
		extID := p.Record.ID
		for _, item := range p.Manifest.Schedules() {
			trigger, err := scheduleTriggerFromItem(item)
			if err != nil {
				// Validation rejects unparsable rules at install/upgrade; a rule that still fails here is skipped
				// and logged rather than arming a row the planner could not evaluate.
				s.h.logf("extension schedules: %s job %q skipped: %v", extID, item.ID, err)
				continue
			}
			key := db.ExtensionScheduleKey{Extension: extID, Contribution: item.ID.String()}
			jobs[key] = scheduleJob{trigger: trigger, installedAt: p.Record.InstalledAt, ext: extID, item: item}
			wanted[key] = struct{}{}
		}
	}

	rows, err := s.store.ExtensionSchedules(ctx, "")
	if err != nil {
		s.h.logf("extension schedules: list rows: %v", err)
		return
	}
	byKey := make(map[db.ExtensionScheduleKey]db.ExtensionScheduleRow, len(rows))
	for _, row := range rows {
		byKey[row.ExtensionScheduleKey] = row
	}

	for key, job := range jobs {
		row, exists := byKey[key]
		switch {
		case !exists:
			// No row: arm with the first occurrence after now.
			s.arm(ctx, key, job, now, loc)
		case !row.InstalledAt.Equal(job.installedAt):
			// A reinstall under the same id: Arm resets the run history because installed_at changed.
			s.arm(ctx, key, job, now, loc)
		case row.Trigger != job.trigger.canonical():
			// The timing rule changed: re-arm from now; Arm keeps the history (installed_at unchanged).
			s.arm(ctx, key, job, now, loc)
		case !row.PausedAt.IsZero():
			// The job was paused and is runnable again: re-arm from now with no catch-up.
			s.arm(ctx, key, job, now, loc)
		}
	}

	for _, row := range rows {
		key := row.ExtensionScheduleKey
		if _, ok := wanted[key]; ok || !row.PausedAt.IsZero() {
			continue
		}
		// The job is gone from the effective registry (extension disabled or has a problem, the contribution
		// switched off, the module dormant, or the upgrade dropped it): pause once, keeping the row and history.
		if err := s.store.PauseExtensionSchedule(ctx, key, now); err != nil {
			s.h.logf("extension schedules: pause %s/%s: %v", key.Extension, key.Contribution, err)
		}
	}

	s.mu.Lock()
	s.jobs = jobs
	s.mu.Unlock()
}

// arm writes the row for a wanted job with its trigger identity and first due time. The store's Arm is an upsert
// that clears the pause mark and applies the reinstall/lease history rules.
func (s *scheduler) arm(ctx context.Context, key db.ExtensionScheduleKey, job scheduleJob, now time.Time, loc *time.Location) {
	row := db.ExtensionScheduleRow{
		ExtensionScheduleKey: key,
		InstalledAt:          job.installedAt,
		Trigger:              job.trigger.canonical(),
		NextDue:              job.trigger.first(now, loc),
	}
	if err := s.store.ArmExtensionSchedule(ctx, row); err != nil {
		s.h.logf("extension schedules: arm %s/%s: %v", key.Extension, key.Contribution, err)
	}
}

// scheduleTriggerFromItem builds the parsed trigger for one manifest item. Exactly one timing is present by
// validation; an interval keeps its minutes, a cron expression is parsed with the same minimum gap as the manifest
// validation and the assistant's Scheduled tasks.
func scheduleTriggerFromItem(item wire.ScheduleItem) (scheduleTrigger, error) {
	trig := scheduleTrigger{durable: item.Durable}
	if item.EveryMinutes > 0 {
		trig.every = item.EveryMinutes
		return trig, nil
	}
	rule, err := cronrule.Parse(item.Cron, extension.ScheduleMinMinutes)
	if err != nil {
		return scheduleTrigger{}, err
	}
	trig.cron = rule
	trig.isCron = true
	return trig, nil
}
