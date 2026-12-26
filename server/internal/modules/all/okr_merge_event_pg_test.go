//go:build !persona_without_task_workspace && !persona_core_only

package all

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

// pgMergeAdmission is the persisted merge-event admission projection used by
// the Postgres assertions. It mirrors the module's on-disk JSON shape.
type pgMergeAdmission struct {
	DirectionID string `json:"direction_id"`
	TenureID    string `json:"tenure_id"`
	EventKey    string `json:"event_key"`
	State       string `json:"state"`
	Reason      string `json:"reason"`
	RunID       string `json:"run_id"`
}

func (e *pgOkrEnv) mergeConfig() *pgOkrConfig {
	return e.host.todos.(*pgOkrTodos).config.(*pgOkrConfig)
}

func (e *pgOkrEnv) eventCallCount() int {
	e.schedules.mu.Lock()
	defer e.schedules.mu.Unlock()
	return e.schedules.eventCalls
}

func (e *pgOkrEnv) inspectCallCount() int {
	e.schedules.mu.Lock()
	defer e.schedules.mu.Unlock()
	return e.schedules.inspectCalls
}

// mergeAdmissions reads every persisted e/ admission from real Postgres,
// ordered by descending key.
func (e *pgOkrEnv) mergeAdmissions() []pgMergeAdmission {
	e.t.Helper()
	page, err := e.host.records.Scan(context.Background(), modapi.RecordScanQuery{
		Collection: modapi.RecordCollection("okr_state"),
		Order:      modapi.RecordScanSortDesc,
		Lower:      []byte("e/"),
		Limit:      modapi.RecordScanLimit,
	})
	if err != nil {
		e.t.Fatalf("scan merge admissions: %v", err)
	}
	var out []pgMergeAdmission
	for _, record := range page.Records {
		if !strings.HasPrefix(string(record.Key), "e/") {
			continue
		}
		var admission pgMergeAdmission
		if err := json.Unmarshal(record.Data, &admission); err != nil {
			e.t.Fatalf("decode merge admission %s: %v", record.Key, err)
		}
		out = append(out, admission)
	}
	return out
}

func (e *pgOkrEnv) collectionCount(collection string) int {
	e.t.Helper()
	page, err := e.host.records.Scan(context.Background(), modapi.RecordScanQuery{
		Collection: modapi.RecordCollection(collection),
		Order:      modapi.RecordScanSortDesc,
		Limit:      modapi.RecordScanLimit,
	})
	if err != nil {
		e.t.Fatalf("scan %s: %v", collection, err)
	}
	return len(page.Records)
}

// evidenceKeys lists the okr_evidence keys. Attribution evidence is under "e/"; since #41398 an ingested artifact
// also keeps its fact snapshot there ("f/", one per artifact) and one fact index per reading ("fi/").
func (e *pgOkrEnv) evidenceKeys() map[string]bool {
	e.t.Helper()
	page, err := e.host.records.Scan(context.Background(), modapi.RecordScanQuery{
		Collection: modapi.RecordCollection("okr_evidence"),
		Order:      modapi.RecordScanSortDesc,
		Limit:      modapi.RecordScanLimit,
	})
	if err != nil {
		e.t.Fatalf("scan okr_evidence: %v", err)
	}
	keys := make(map[string]bool, len(page.Records))
	for _, record := range page.Records {
		keys[string(record.Key)] = true
	}
	return keys
}

// addedEvidence counts the keys in after and not in before by prefix: attribution evidence, fact snapshots, fact
// indexes and any other key.
func addedEvidence(before, after map[string]bool) (attribution, facts, indexes, other int) {
	for key := range after {
		if before[key] {
			continue
		}
		switch {
		case strings.HasPrefix(key, "e/"):
			attribution++
		case strings.HasPrefix(key, "fi/"):
			indexes++
		case strings.HasPrefix(key, "f/"):
			facts++
		default:
			other++
		}
	}
	return attribution, facts, indexes, other
}

// sendMergeEventWith delivers a raw delivery payload so tests can craft
// ambiguous or mismatched lineage without touching the manager adapter.
func (e *pgOkrEnv) sendMergeEventWith(proof modapi.WorkspaceMergeProof, lineages ...modapi.WorkspaceMergeLineage) error {
	e.t.Helper()
	consumer := e.host.events.consumer(modapi.WorkspaceDeliveryMergedEvent)
	if consumer == nil {
		e.t.Fatal("workspace delivery event consumer was not registered")
	}
	if len(lineages) == 0 {
		lineages = []modapi.WorkspaceMergeLineage{{
			Direction: modapi.WorkspaceDirectionID(e.direction),
			Tenure:    modapi.WorkspaceTenureID(e.tenure),
		}}
	}
	return consumer.HandleEvent(context.Background(), modapi.Event{
		Name: modapi.WorkspaceDeliveryMergedEvent,
		WorkspaceMerge: &modapi.WorkspaceMergeDelivery{
			TodoID:  modapi.WorkspaceTaskID("todo-" + e.direction),
			Proof:   proof,
			Lineage: lineages,
		},
	})
}

func mergeEventAt(day int) time.Time {
	return time.Date(2026, 12, day, 10, 0, 0, 0, time.UTC)
}

func TestPostgresOkrMergeEventCommitDedupAndNoAttributionEvidence(t *testing.T) {
	env := newPgOkrEnv(t, "merge-commit")
	env.setupCycleAndArm()
	env.schedules.payload = env.benchmarkPayload()
	env.enableEventGrant(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))

	proof := env.mergeProof(mergeEventAt(22))
	beforeObservations := env.observationCount()
	beforeEvidence := env.evidenceKeys()

	if err := env.sendMergeEvent(proof); err != nil {
		t.Fatalf("merge event: %v", err)
	}
	if got := env.eventCallCount(); got != 1 {
		t.Fatalf("event dispatch calls = %d, want 1", got)
	}
	readings := env.observationCount() - beforeObservations
	if readings != 1 {
		t.Fatalf("observations delta = %d, want 1", readings)
	}
	// A merge never proves a contribution: no attribution evidence. The collection's artifact keeps one fact
	// snapshot and one fact index per reading, as every ingested artifact does since #41398.
	afterMerge := env.evidenceKeys()
	if attribution, facts, indexes, other := addedEvidence(beforeEvidence, afterMerge); attribution != 0 || facts != 1 || indexes != readings || other != 0 {
		t.Fatalf("merge wrote %d attribution evidence, %d fact snapshots, %d fact indexes and %d other keys; want 0, 1, %d and 0", attribution, facts, indexes, other, readings)
	}
	admissions := env.mergeAdmissions()
	if len(admissions) != 1 || admissions[0].State != modapi.ManualStateCommitted || admissions[0].RunID == "" {
		t.Fatalf("admissions = %+v", admissions)
	}

	// The same canonical change link and landing revision never runs again.
	if err := env.sendMergeEvent(proof); err != nil {
		t.Fatalf("duplicate merge event: %v", err)
	}
	if got := env.eventCallCount(); got != 1 {
		t.Fatalf("duplicate event started %d runs", got)
	}
	if got := env.observationCount() - beforeObservations; got != 1 {
		t.Fatalf("duplicate wrote %d observations", got)
	}
	if got := len(env.mergeAdmissions()); got != 1 {
		t.Fatalf("duplicate created %d admissions", got)
	}
	if attribution, facts, indexes, other := addedEvidence(afterMerge, env.evidenceKeys()); attribution+facts+indexes+other != 0 {
		t.Fatalf("duplicate wrote %d attribution evidence, %d fact snapshots, %d fact indexes and %d other keys", attribution, facts, indexes, other)
	}
}

// A collection run interrupted after its admission entered execution and before its artifact was booked (what a
// manager exit leaves) is resumed by the next copy of the same delivery under the same run id, and booked once; a
// copy after that runs nothing (#41476).
func TestPostgresOkrMergeEventResumesAnInterruptedRunOnce(t *testing.T) {
	env := newPgOkrEnv(t, "merge-resume")
	env.setupCycleAndArm()
	env.enableEventGrant(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	proof := env.mergeProof(mergeEventAt(22))
	before := env.observationCount()

	env.schedules.payload = nil // the run returns without an artifact: the admission stays in execution
	_ = env.sendMergeEvent(proof)
	interrupted := env.mergeAdmissions()
	if len(interrupted) != 1 || interrupted[0].State != modapi.ManualStateExecution || interrupted[0].RunID == "" {
		t.Fatalf("interrupted run left admissions %+v, want one in execution", interrupted)
	}
	if got := env.observationCount() - before; got != 0 {
		t.Fatalf("interrupted run booked %d observations", got)
	}

	env.schedules.payload = env.benchmarkPayload()
	if err := env.sendMergeEvent(proof); err != nil {
		t.Fatalf("resume: %v", err)
	}
	resumed := env.mergeAdmissions()
	if len(resumed) != 1 || resumed[0].State != modapi.ManualStateCommitted || resumed[0].RunID != interrupted[0].RunID {
		t.Fatalf("resume left admissions %+v, want one committed under run %s", resumed, interrupted[0].RunID)
	}
	if got := env.observationCount() - before; got != 1 {
		t.Fatalf("resume booked %d observations, want 1", got)
	}
	runs := env.eventCallCount()
	if err := env.sendMergeEvent(proof); err != nil {
		t.Fatalf("copy after the resume: %v", err)
	}
	if env.eventCallCount() != runs || env.observationCount()-before != 1 {
		t.Fatalf("a copy after the resume ran again or booked again")
	}
}

func TestPostgresOkrMergeEventConcurrentSameDelivery(t *testing.T) {
	env := newPgOkrEnv(t, "merge-same-id")
	env.setupCycleAndArm()
	env.schedules.payload = env.benchmarkPayload()
	env.enableEventGrant(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	proof := env.mergeProof(mergeEventAt(22))
	before := env.observationCount()

	const n = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			errs[i] = env.sendMergeEvent(proof)
		}(i)
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("goroutine %d: %v", i, err)
		}
	}

	if got := env.eventCallCount(); got != 1 {
		t.Fatalf("concurrent same delivery started %d runs, want 1", got)
	}
	if got := env.observationCount() - before; got != 1 {
		t.Fatalf("observations delta = %d, want 1", got)
	}
	admissions := env.mergeAdmissions()
	if len(admissions) != 1 || admissions[0].State != modapi.ManualStateCommitted {
		t.Fatalf("admissions = %+v", admissions)
	}
}

func TestPostgresOkrMergeEventUnknownReceiptNeverReplays(t *testing.T) {
	env := newPgOkrEnv(t, "merge-unknown")
	env.setupCycleAndArm()
	env.enableEventGrant(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	env.schedules.eventUnknown = true
	proof := env.mergeProof(mergeEventAt(22))
	before := env.observationCount()

	if err := env.sendMergeEvent(proof); err != nil {
		t.Fatalf("unknown merge event must be swallowed: %v", err)
	}
	if got := env.eventCallCount(); got != 1 {
		t.Fatalf("event calls = %d, want 1", got)
	}
	admissions := env.mergeAdmissions()
	if len(admissions) != 1 || admissions[0].State != modapi.ManualStateUnknown {
		t.Fatalf("admissions = %+v", admissions)
	}
	if got := env.observationCount() - before; got != 0 {
		t.Fatalf("lost receipt wrote %d observations", got)
	}

	// Re-observation of the same identity must not blind-replay the run.
	if err := env.sendMergeEvent(proof); err != nil {
		t.Fatalf("replay event: %v", err)
	}
	if got := env.eventCallCount(); got != 1 {
		t.Fatalf("unknown admission replayed: %d runs", got)
	}
	if admissions := env.mergeAdmissions(); len(admissions) != 1 || admissions[0].State != modapi.ManualStateUnknown {
		t.Fatalf("admissions after replay = %+v", admissions)
	}
}

func TestPostgresOkrMergeEventConflictingEvidenceRejectedAtDispatch(t *testing.T) {
	for _, tc := range []struct {
		name string
		mut  func(*pgOkrConfig, *modapi.WorkspaceMergeProof)
	}{
		{
			name: "missing persisted proof",
			mut:  func(c *pgOkrConfig, _ *modapi.WorkspaceMergeProof) { c.mergeMissing = true },
		},
		{
			name: "conflicting landing revision",
			mut: func(c *pgOkrConfig, proof *modapi.WorkspaceMergeProof) {
				changed := *proof
				changed.ResultOID = "3333333333333333333333333333333333333333"
				c.mergeProof = &changed
			},
		},
		{
			name: "changed authoritative lineage",
			mut: func(c *pgOkrConfig, _ *modapi.WorkspaceMergeProof) {
				c.mergeLineage = []modapi.WorkspaceMergeLineage{{
					Direction: "other-direction", Tenure: "other-term",
				}}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newPgOkrEnv(t, "merge-stale-"+strings.ReplaceAll(tc.name, " ", "-"))
			env.setupCycleAndArm()
			env.schedules.payload = env.benchmarkPayload()
			env.enableEventGrant(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
			proof := env.mergeProof(mergeEventAt(22))
			tc.mut(env.mergeConfig(), &proof)
			before := env.observationCount()

			if err := env.sendMergeEvent(proof); err != nil {
				t.Fatalf("ineligible event must be silent: %v", err)
			}
			if got := env.eventCallCount(); got != 1 {
				t.Fatalf("dispatch calls = %d, want 1 rejected attempt", got)
			}
			if got := env.mergeConfig().mergeConfirmCalls(); got != 1 {
				t.Fatalf("post-commit proof reads = %d, want 1", got)
			}
			if got := env.observationCount() - before; got != 0 {
				t.Fatalf("rejected dispatch wrote %d observations", got)
			}
			admissions := env.mergeAdmissions()
			if len(admissions) != 1 || admissions[0].State != modapi.ManualStateFailed ||
				admissions[0].Reason != "not_eligible" {
				t.Fatalf("admissions = %+v", admissions)
			}
		})
	}
}

func TestPostgresOkrMergeEventAmbiguousLineageNeverInspects(t *testing.T) {
	env := newPgOkrEnv(t, "merge-ambiguous")
	env.setupCycleAndArm()
	env.enableEventGrant(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	proof := env.mergeProof(mergeEventAt(22))
	before := env.inspectCallCount()

	err := env.sendMergeEventWith(proof,
		modapi.WorkspaceMergeLineage{
			Direction: modapi.WorkspaceDirectionID(env.direction),
			Tenure:    modapi.WorkspaceTenureID(env.tenure),
		},
		modapi.WorkspaceMergeLineage{Direction: "other-direction", Tenure: "other-term"},
	)
	if err != nil {
		t.Fatalf("ambiguous event must be silent: %v", err)
	}
	if got := env.inspectCallCount() - before; got != 0 {
		t.Fatalf("ambiguous lineage inspected schedule %d times", got)
	}
	if got := env.eventCallCount(); got != 0 {
		t.Fatalf("ambiguous lineage started %d runs", got)
	}
	if got := env.mergeAdmissions(); len(got) != 0 {
		t.Fatalf("ambiguous lineage wrote admissions: %+v", got)
	}
}

func TestPostgresOkrMergeEventManualApprovalDoesNotGrantEvent(t *testing.T) {
	env := newPgOkrEnv(t, "merge-manual-only")
	env.setupCycleAndArm()
	// The owner only approved the manual collector grant; GrantedEvent stays empty.
	proof := env.mergeProof(mergeEventAt(22))

	if err := env.sendMergeEvent(proof); err != nil {
		t.Fatalf("manual-only event must be silent: %v", err)
	}
	if got := env.eventCallCount(); got != 0 {
		t.Fatalf("manual-only approval started %d event runs", got)
	}
	if got := env.mergeAdmissions(); len(got) != 0 {
		t.Fatalf("manual-only event wrote admissions: %+v", got)
	}
}

func TestPostgresOkrMergeEventRevokedPermissionStopsBeforeRun(t *testing.T) {
	env := newPgOkrEnv(t, "merge-revoked")
	env.setupCycleAndArm()
	env.enableEventGrant(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	proof := env.mergeProof(mergeEventAt(22))

	if code, _ := env.raw(http.MethodPut, "/controls", okrwire.ControlsPatch{
		DirectionID:          okrwire.DirectionID(env.direction),
		TenureID:             okrwire.TenureID(env.tenure),
		CollectionAuthorized: okrBool(false),
	}); code != http.StatusOK {
		t.Fatalf("revoke controls status %d", code)
	}
	before := env.inspectCallCount()
	if err := env.sendMergeEvent(proof); err != nil {
		t.Fatalf("revoked event must be silent: %v", err)
	}
	if got := env.inspectCallCount() - before; got != 0 {
		t.Fatalf("revoked permission inspected schedule %d times", got)
	}
	if got := env.eventCallCount(); got != 0 {
		t.Fatalf("revoked permission started %d runs", got)
	}
}

func TestPostgresOkrMergeEventClosedWindowRejectsOldMerge(t *testing.T) {
	// The active cycle period is entirely before the merge; a later merge must
	// not be collected even though the event grant is enabled.
	env := newPgOkrEnv(t, "merge-closed-window")
	env.periodStart = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	env.periodEnd = time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	env.setupCycleAndArm()
	env.enableEventGrant(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	proof := env.mergeProof(mergeEventAt(22))

	if err := env.sendMergeEvent(proof); err != nil {
		t.Fatalf("closed-window event must be silent: %v", err)
	}
	if got := env.eventCallCount(); got != 0 {
		t.Fatalf("closed-window merge started %d runs", got)
	}
	if got := env.mergeAdmissions(); len(got) != 0 {
		t.Fatalf("closed-window merge wrote admissions: %+v", got)
	}
}

func TestPostgresOkrMergeEventBeforeEnabledPeriodRejected(t *testing.T) {
	env := newPgOkrEnv(t, "merge-before-since")
	env.setupCycleAndArm()
	// The event was enabled after the merge landed; disabled windows never replay.
	env.enableEventGrant(time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC))
	proof := env.mergeProof(mergeEventAt(22))

	if err := env.sendMergeEvent(proof); err != nil {
		t.Fatalf("old merge event must be silent: %v", err)
	}
	if got := env.eventCallCount(); got != 0 {
		t.Fatalf("pre-enable merge started %d runs", got)
	}
	if got := env.mergeAdmissions(); len(got) != 0 {
		t.Fatalf("pre-enable merge wrote admissions: %+v", got)
	}
}

func TestPostgresOkrMergeEventRevocationDuringExecutionBlocksCommit(t *testing.T) {
	env := newPgOkrEnv(t, "merge-revoke-late")
	env.setupCycleAndArm()
	env.schedules.payload = env.benchmarkPayload()
	env.enableEventGrant(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	proof := env.mergeProof(mergeEventAt(22))
	before := env.observationCount()

	entered := make(chan struct{})
	release := make(chan struct{})
	env.schedules.entered = entered
	env.schedules.release = release

	done := make(chan error, 1)
	go func() { done <- env.sendMergeEvent(proof) }()
	select {
	case <-entered:
	case <-time.After(30 * time.Second):
		t.Fatal("event run never reached execution")
	}

	if code, _ := env.raw(http.MethodPut, "/controls", okrwire.ControlsPatch{
		DirectionID:          okrwire.DirectionID(env.direction),
		TenureID:             okrwire.TenureID(env.tenure),
		CollectionAuthorized: okrBool(false),
	}); code != http.StatusOK {
		t.Fatalf("revoke controls status %d", code)
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("revoked event must be settled silently: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("held event run did not finish")
	}

	if got := env.observationCount() - before; got != 0 {
		t.Fatalf("revoked execution wrote %d observations", got)
	}
	if got := env.eventCallCount(); got != 1 {
		t.Fatalf("event calls = %d, want 1", got)
	}
	admissions := env.mergeAdmissions()
	if len(admissions) != 1 || admissions[0].State != modapi.ManualStateFailed ||
		admissions[0].Reason != "not_eligible" {
		t.Fatalf("admissions = %+v", admissions)
	}
}

func TestPostgresOkrMergeEventMissingCanonicalProofIgnored(t *testing.T) {
	env := newPgOkrEnv(t, "merge-malformed")
	env.setupCycleAndArm()
	env.enableEventGrant(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	proof := env.mergeProof(mergeEventAt(22))
	proof.ResultOID = ""

	if err := env.sendMergeEvent(proof); err != nil {
		t.Fatalf("malformed proof event: %v", err)
	}
	if got := env.eventCallCount(); got != 0 {
		t.Fatalf("malformed proof started %d runs", got)
	}
	if got := env.mergeConfig().mergeConfirmCalls(); got != 0 {
		t.Fatalf("malformed proof reached the proof store %d times", got)
	}
	if got := env.mergeAdmissions(); len(got) != 0 {
		t.Fatalf("malformed proof wrote admissions: %+v", got)
	}
}
