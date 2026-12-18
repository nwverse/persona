package bgjob

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sort"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/bgjob/model"
	"github.com/nwverse/persona/server/internal/assistant/bgjob/model/modeladapt"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/bgjobwire"
)

const (
	// reconcileEvery is the low-frequency safety net. Startup and wake-driven
	// rounds converge sooner; this also retries after a transient read error.
	reconcileEvery = 2 * time.Minute
	// removedSourceGrace avoids retiring a registration during a short config
	// reload or a temporarily partial source enumeration.
	removedSourceGrace = time.Hour
)

// historyReconcileStore is optional so existing lightweight Store fixtures and
// older manager implementations keep their current behavior.
type historyReconcileStore interface {
	HistorySupervisedJobs(context.Context) ([]w.Job, error)
}

type ownerProfile struct {
	Main                 string `json:"main"`
	BackgroundSupervisor string `json:"background_supervisor"`
}

type reconcileCoverage struct {
	desired, registered, missing, disabled, duplicate, orphaned, unroutable int
}

// reconcileHistorySources converges configured history sources and their
// existing rows without probing or validating current availability. An
// unavailable first sample is therefore registrable. It never resets an
// incident, acknowledgement, cursor or operator-tuned threshold.
func (m *Module) reconcileHistorySources(ctx context.Context, st Store, now time.Time) {
	rs, ok := st.(historyReconcileStore)
	if !ok || !m.reconcileDue(now) {
		return
	}
	snapshots := m.snapshots(ctx)
	if snapshots == nil {
		return // A failed asset/extension read is not proof that sources vanished.
	}
	globalStop := len(snapshots) == 1 && snapshots[0].JobKey == "" &&
		snapshots[0].State == w.StateUnavailable && snapshots[0].Expected &&
		snapshots[0].ReasonCode == "intentional_stop"
	if len(snapshots) == 1 && snapshots[0].JobKey == "" && !globalStop {
		return // The provider could not enumerate the configured sources.
	}
	jobs, err := rs.HistorySupervisedJobs(ctx)
	if err != nil {
		m.host.Logf("background job reconcile: read registrations: %v", err)
		return
	}
	var profile ownerProfile
	if found, err := st.Setting(ctx, settings.ProfileKey, &profile); err != nil {
		m.host.Logf("background job reconcile: read ownership settings: %v", err)
		return
	} else if !found {
		profile = ownerProfile{}
	}
	main, _, _, _ := m.host.JobRoute(ctx, "")
	if profile.Main == "" {
		profile.Main = main
	}
	eligible := func(id string) bool {
		if id == "" {
			return false
		}
		if id == profile.Main {
			return true
		}
		_, _, private, _ := m.host.JobRoute(ctx, id)
		return !private
	}

	bySource := make(map[string][]w.Job)
	coverage := reconcileCoverage{registered: len(jobs)}
	for _, j := range jobs {
		bySource[j.ProbeSpec.Source] = append(bySource[j.ProbeSpec.Source], j)
		if !j.Enabled && j.ObservedState != w.StateCompleted {
			coverage.disabled++
		}
	}
	desired := make(map[string]w.JobSnapshot, len(snapshots))
	for _, s := range snapshots {
		if s.JobKey != "" {
			desired[s.JobKey] = s
		}
	}
	coverage.desired = len(desired)
	seen := make(map[string]bool, len(desired))

	for source := range desired {
		seen[source] = true
		candidates := bySource[source]
		active := make([]w.Job, 0, len(candidates))
		for _, j := range candidates {
			if j.ObservedState != w.StateCompleted {
				active = append(active, j)
			}
		}
		if len(active) > 1 {
			coverage.duplicate++
			continue
		}
		if len(candidates) == 0 {
			coverage.missing++
			owner := resolveJobOwner("", "managed", "", profile.BackgroundSupervisor, profile.Main, eligible)
			if owner == "" {
				coverage.unroutable++
				continue
			}
			if err := m.createHistoryJob(ctx, st, source, owner, now); err != nil {
				m.host.Logf("background job reconcile: create source registration: %v", err)
			}
			continue
		}
		j := newestJob(candidates)
		if len(active) == 1 {
			j = active[0]
		}
		if j.ObservedState == w.StateCompleted {
			continue // Keep the completed history; never create a fresh row on every pass.
		}
		mode := j.ManagementMode
		if mode == "" {
			mode = "adopted"
		}
		owner := resolveJobOwner(j.OwnerBinding, mode, string(j.SupervisorID),
			profile.BackgroundSupervisor, profile.Main, eligible)
		if owner == "" {
			coverage.unroutable++
			continue
		}
		changed := j.ManagementMode == "" || string(j.SupervisorID) != owner
		if string(j.SupervisorID) != owner {
			m.transferOwner(&j, w.SupervisorID(owner), now)
		}
		if !j.Enabled && j.ReconcileSuspended {
			j.Enabled = true
			j.ReconcileSuspended = false
			j.NextPollAt = now
			changed = true
		} else if j.Enabled && j.ReconcileSuspended {
			j.ReconcileSuspended = false
			changed = true
		}
		if changed {
			j.ManagementMode = mode
			if j.UpdatedAt.IsZero() {
				j.UpdatedAt = now
			}
			if err := st.SaveSupervisedJob(ctx, j); err != nil {
				m.host.Logf("background job reconcile: adopt source registration: %v", err)
			}
		}
	}

	for source, candidates := range bySource {
		if seen[source] {
			delete(m.missingSince, source)
			continue
		}
		for _, j := range candidates {
			if j.ManagementMode != "managed" || j.ObservedState == w.StateCompleted {
				if j.ManagementMode != "managed" && j.ObservedState != w.StateCompleted {
					coverage.orphaned++
				}
				continue
			}
			if globalStop {
				m.suspendHistoryJob(ctx, st, j, now)
				continue
			}
			first, ok := m.missingSince[source]
			if !ok {
				first = now
				if m.missingSince == nil {
					m.missingSince = map[string]time.Time{}
				}
				m.missingSince[source] = first
			}
			if now.Sub(first) >= removedSourceGrace {
				m.suspendHistoryJob(ctx, st, j, now)
			}
		}
	}
	m.logCoverage(coverage)
}

func (m *Module) reconcileDue(now time.Time) bool {
	if !m.reconcileLast.IsZero() && now.After(m.reconcileLast) && now.Sub(m.reconcileLast) < reconcileEvery {
		return false
	}
	m.reconcileLast = now
	return true
}

func resolveJobOwner(binding, mode, current, background, main string, eligible func(string) bool) string {
	if binding != "" && eligible(binding) {
		return binding
	}
	if mode == "managed" {
		switch {
		case eligible(background):
			return background
		case eligible(main):
			return main
		default:
			return ""
		}
	}
	if current != "" && eligible(current) {
		return current
	}
	if eligible(background) {
		return background
	}
	if eligible(main) {
		return main
	}
	return ""
}

func (m *Module) createHistoryJob(ctx context.Context, st Store, source, owner string, now time.Time) error {
	var raw [6]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return err
	}
	j := w.Job{
		ID: w.JobID("bgj_" + hex.EncodeToString(raw[:])), SupervisorID: w.SupervisorID(owner),
		Title: "History source " + source, ProbeKind: "builtin", ProbeTarget: "kb_history",
		ProbeSpec: w.ProbeSpec{Source: source}, PollIntervalSec: 60, StepTimeoutSec: 900,
		MaxRestSec: 86400, EscalateAfterSec: 1800, RequireCursorMove: true, Enabled: true,
		ObservedState: w.StateUnknown, AlertState: "healthy", NextPollAt: now,
		CreatedAt: now, UpdatedAt: now, ManagementMode: "managed",
	}
	j = modeladapt.Registration(j)
	return st.SaveSupervisedJob(ctx, j)
}

// transferOwner changes routing only. Incident key/sequence/opening time,
// acknowledgement fields and escalation time stay untouched. Resetting the
// reminder count makes the current episode due once to the new recipient; the
// durable digest key includes the recipient, so this is a handover notice, not
// a newly opened incident.
func (m *Module) transferOwner(j *w.Job, owner w.SupervisorID, now time.Time) {
	old := j.SupervisorID
	j.SupervisorID = owner
	j.UpdatedAt = now
	j.NextPollAt = now
	if j.IncidentOpenedAt != nil {
		j.NotifyCount = 0
		j.LastNotifiedAt = nil
	}
	m.host.Logf("background job reconcile: owner changed job=%s old=%s new=%s incident_seq=%d",
		j.ID, old, owner, j.IncidentSeq)
}

func (m *Module) suspendHistoryJob(ctx context.Context, st Store, j w.Job, now time.Time) {
	if !j.Enabled || j.ReconcileSuspended {
		return
	}
	j.Enabled = false
	j.ReconcileSuspended = true
	j.UpdatedAt = now
	if err := st.SaveSupervisedJob(ctx, j); err != nil {
		m.host.Logf("background job reconcile: suspend removed source registration: %v", err)
	}
}

func newestJob(jobs []w.Job) w.Job {
	out := jobs[0]
	for _, j := range jobs[1:] {
		if j.CreatedAt.After(out.CreatedAt) || j.CreatedAt.Equal(out.CreatedAt) && j.ID > out.ID {
			out = j
		}
	}
	return out
}

// historyCoverageReport is the main-only read-only coverage view. Source
// labels pass through the same credential/redaction parser as observations;
// no probe payloads, summaries or credentials are included.
type historyCoverageReport struct {
	Desired         int            `json:"desired"`
	Registered      int            `json:"registered"`
	HistoryDisabled bool           `json:"history_disabled,omitempty"`
	Missing         []string       `json:"missing,omitempty"`
	Disabled        int            `json:"disabled"`
	Suspended       int            `json:"reconcile_suspended"`
	Duplicates      []string       `json:"duplicates,omitempty"`
	Orphaned        []string       `json:"orphaned,omitempty"`
	Unroutable      []w.JobID      `json:"unroutable,omitempty"`
	Management      map[string]int `json:"management_mode"`
}

func (m Module) historyCoverage(ctx context.Context, st Store) (historyCoverageReport, error) {
	rs, ok := st.(historyReconcileStore)
	if !ok {
		return historyCoverageReport{}, errUnavailable
	}
	snapshots := m.snapshots(ctx)
	if snapshots == nil {
		return historyCoverageReport{}, errUnavailable
	}
	jobs, err := rs.HistorySupervisedJobs(ctx)
	if err != nil {
		return historyCoverageReport{}, err
	}
	r := historyCoverageReport{Registered: len(jobs), Management: map[string]int{}}
	desired := map[string]bool{}
	for _, s := range snapshots {
		if s.JobKey != "" {
			desired[s.JobKey] = true
		}
	}
	r.Desired = len(desired)
	r.HistoryDisabled = len(snapshots) == 1 && snapshots[0].JobKey == "" &&
		snapshots[0].Expected && snapshots[0].ReasonCode == "intentional_stop"
	bySource := map[string][]w.Job{}
	main, _, _, _ := m.host.JobRoute(ctx, "")
	routable := func(id w.SupervisorID) bool {
		if id == "" {
			return false
		}
		if string(id) == main {
			return true
		}
		_, _, private, _ := m.host.JobRoute(ctx, string(id))
		return !private
	}
	for _, j := range jobs {
		bySource[j.ProbeSpec.Source] = append(bySource[j.ProbeSpec.Source], j)
		mode := j.ManagementMode
		if mode == "" {
			mode = "manual"
		}
		r.Management[mode]++
		if !j.Enabled && j.ObservedState != w.StateCompleted {
			r.Disabled++
		}
		if j.ReconcileSuspended {
			r.Suspended++
		}
		if !routable(j.SupervisorID) {
			r.Unroutable = append(r.Unroutable, j.ID)
		}
	}
	orphans := map[string]bool{}
	for source, candidates := range bySource {
		active := 0
		for _, j := range candidates {
			if j.ObservedState != w.StateCompleted {
				active++
			}
		}
		if desired[source] && active > 1 {
			r.Duplicates = append(r.Duplicates, safeSourceLabel(source))
		}
		if !desired[source] && !r.HistoryDisabled {
			orphans[safeSourceLabel(source)] = true
		}
	}
	for source := range desired {
		if len(bySource[source]) == 0 {
			r.Missing = append(r.Missing, safeSourceLabel(source))
		}
	}
	for source := range orphans {
		r.Orphaned = append(r.Orphaned, source)
	}
	sort.Strings(r.Missing)
	sort.Strings(r.Duplicates)
	sort.Strings(r.Orphaned)
	sort.Slice(r.Unroutable, func(i, j int) bool { return r.Unroutable[i] < r.Unroutable[j] })
	return r, nil
}

func safeSourceLabel(source string) string {
	return model.ParseText(source).Wire()
}

func (m *Module) logCoverage(c reconcileCoverage) {
	text := "desired=" + strconv.Itoa(c.desired) + " registered=" + strconv.Itoa(c.registered) +
		" missing=" + strconv.Itoa(c.missing) + " disabled=" + strconv.Itoa(c.disabled) +
		" duplicate=" + strconv.Itoa(c.duplicate) + " orphaned=" + strconv.Itoa(c.orphaned) +
		" unroutable=" + strconv.Itoa(c.unroutable)
	if text == m.lastCoverage {
		return
	}
	m.lastCoverage = text
	if c.missing+c.duplicate+c.orphaned+c.unroutable == 0 {
		return
	}
	m.host.Logf("background job coverage: %s", text)
}
