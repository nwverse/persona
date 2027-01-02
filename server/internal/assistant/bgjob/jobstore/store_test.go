package jobstore_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/assistant/bgjob/jobstore"
	"github.com/nwverse/persona/server/internal/bgjobwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/wireids"
)

// TestMain gives this package an isolated database so concurrent server test lanes do not share state.
func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func connectTestDB(t testing.TB) *db.DB {
	t.Helper()
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " not set")
	}
	d, err := db.Open(context.Background(), url, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	return d
}

func openTestDB(t testing.TB) *db.DB {
	t.Helper()
	d := connectTestDB(t)
	if err := d.TruncateForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	return d
}

func openSupervisedJobsStore(t *testing.T) (*jobstore.Store, *db.DB) {
	t.Helper()
	d := openTestDB(t)
	ctx := t.Context()
	lease, err := d.AcquireManagerWriterLease(ctx, "supervised-jobs-test", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	d.SetWriterLease(lease)
	return jobstore.New(d), d
}

func historyJobForTest(id, source, dedup string, now time.Time) bgjobwire.Job {
	return bgjobwire.Job{
		ID: bgjobwire.JobID(id), SupervisorID: "supervisor", Title: "Synthetic history source",
		ProbeKind: "builtin", ProbeTarget: "kb_history", ProbeSpec: bgjobwire.ProbeSpec{Source: source},
		PollIntervalSec: 60, StepTimeoutSec: 900, MaxRestSec: 86400, EscalateAfterSec: 1800,
		RequireCursorMove: true, Enabled: true, DedupKey: dedup, ObservedState: bgjobwire.StateUnknown,
		AlertState: "healthy", NextPollAt: now, CreatedAt: now, UpdatedAt: now,
	}
}

func TestStoreZeroAndNilFailClosed(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		store *jobstore.Store
	}{
		{"nil_store", nil},
		{"zero_store", &jobstore.Store{}},
		{"nil_db", jobstore.New(nil)},
		{"nil_exec", jobstore.NewWithExecutor(nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.store.SupervisedJobsByProbe(ctx, "builtin", "kb_history"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("SupervisedJobsByProbe() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.SupervisorJobs(ctx, "alpha"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("SupervisorJobs() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.SupervisedJob(ctx, "job-1"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("SupervisedJob() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.SupervisedJobByDedupKey(ctx, "k"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("SupervisedJobByDedupKey() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.DueSupervisedJobs(ctx, time.Now().UTC(), "", "", ""); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("DueSupervisedJobs() err = %v, want ErrNilExecutor", err)
			}
			if err := tc.store.SupervisedJobsWritable(ctx); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("SupervisedJobsWritable() err = %v, want ErrNilExecutor", err)
			}
			if err := tc.store.SaveSupervisedJob(ctx, bgjobwire.Job{ID: "job-1"}); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("SaveSupervisedJob() err = %v, want ErrNilExecutor", err)
			}
			if err := tc.store.WakeSupervisedJobs(ctx, bgjobwire.JobHint{ExtensionID: "demo", JobKey: "one"}); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("WakeSupervisedJobs() err = %v, want ErrNilExecutor", err)
			}
		})
	}
}

func TestSupervisedJobsEpochAndUniqueSource(t *testing.T) {
	d := openTestDB(t)
	st := jobstore.New(d)
	ctx := t.Context()
	now := time.Now().UTC()
	if err := st.SupervisedJobsWritable(ctx); !errors.Is(err, db.ErrWriterLeaseLost) {
		t.Fatalf("unleased SupervisedJobsWritable = %v, want ErrWriterLeaseLost", err)
	}
	lease, err := d.AcquireManagerWriterLease(ctx, "writer", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	d.SetWriterLease(lease)
	if err := st.SupervisedJobsWritable(ctx); err != nil {
		t.Fatalf("leased SupervisedJobsWritable = %v, want nil", err)
	}
	j := bgjobwire.Job{ID: "first", SupervisorID: "alpha", Enabled: true, ProbeKind: "builtin", ProbeTarget: "kb_history", ProbeSpec: bgjobwire.ProbeSpec{Source: "demo"}, DedupKey: "builtin|kb_history||demo|", PollIntervalSec: 60, StepTimeoutSec: 900, MaxRestSec: 86400, EscalateAfterSec: 1800, NextPollAt: now, CreatedAt: now, UpdatedAt: now, ObservedState: "unknown", AlertState: "healthy"}
	if err = st.SaveSupervisedJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	if jobs, err := st.SupervisorJobs(ctx, "beta"); err != nil || len(jobs) != 0 {
		t.Fatal("cross-supervisor inventory", jobs, err)
	}
	if jobs, err := st.SupervisorJobs(ctx, "alpha"); err != nil || len(jobs) != 1 || jobs[0].ID != j.ID {
		t.Fatal("lost job", jobs, err)
	}
	other := j
	other.ID, other.SupervisorID = "second", "beta"
	if err = st.SaveSupervisedJob(ctx, other); err == nil {
		t.Fatal("duplicate source across supervisors")
	}
	jobs, err := st.DueSupervisedJobs(ctx, now.Add(time.Second), "builtin", "kb_history", "demo")
	if err != nil || len(jobs) != 1 || jobs[0].Revision != 1 {
		t.Fatalf("%+v %v", jobs, err)
	}
	j = jobs[0]
	j.ObservedState = "completed"
	j.CompletedNotifiedAt = bgjobwire.TimeAt(now)
	if err = st.SaveSupervisedJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	if err = st.SaveSupervisedJob(ctx, j); !errors.Is(err, jobstore.ErrJobChanged) {
		t.Fatal(err)
	}
	if err = st.SaveSupervisedJob(ctx, other); err != nil {
		t.Fatal(err)
	}
	ext := other
	ext.ID, ext.ProbeKind, ext.ProbeTarget, ext.ProbeSpec, ext.DedupKey = "ext", "extension_rpc", "demo", bgjobwire.ProbeSpec{JobKey: "one"}, "extension_rpc|demo|one||"
	ext.NextPollAt = now.Add(time.Hour)
	if err = st.SaveSupervisedJob(ctx, ext); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"other", "demo"} {
		if err = st.WakeSupervisedJobs(ctx, bgjobwire.JobHint{ExtensionID: wireids.ExtensionID(id), JobKey: "one"}); err != nil {
			t.Fatal(err)
		}
		got, err := st.SupervisedJob(ctx, ext.ID)
		if err != nil || got.ObservedState != "unknown" || got.NextPollAt.After(time.Now().Add(time.Minute)) != (id == "other") {
			t.Fatal(got, err)
		}
	}
	if _, err = connectTestDB(t).TakeoverManagerWriterLease(ctx, "next", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err = st.SaveSupervisedJob(ctx, other); !errors.Is(err, db.ErrWriterLeaseLost) {
		t.Fatal(err)
	}
}

func TestSupervisedJobManagementAndStoppedAtRoundTrip(t *testing.T) {
	st, _ := openSupervisedJobsStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	stoppedAt := now.Add(-5 * time.Minute)
	j := historyJobForTest("managed-stop", "source-a", "builtin|kb_history||source-a|", now)
	j.StoppedAt = bgjobwire.TimeAt(stoppedAt)
	j.ManagementMode = "managed"
	j.ConfigRevision = "synthetic-revision-7"
	j.ReconcileSuspended = true
	j.OwnerBinding = "explicit-supervisor"
	if err := st.SaveSupervisedJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	got, err := st.SupervisedJob(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.StoppedAt.Equal(stoppedAt) {
		t.Fatalf("stopped_at = %v, want %v", got.StoppedAt, stoppedAt)
	}
	if got.ManagementMode != "managed" || got.ConfigRevision != "synthetic-revision-7" ||
		!got.ReconcileSuspended || got.OwnerBinding != "explicit-supervisor" {
		t.Fatalf("management metadata did not round-trip: %+v", got)
	}

	got.ObservedState = bgjobwire.StateRunning
	got.StoppedAt = bgjobwire.OptionalTime{}
	got.ReconcileSuspended = false
	got.OwnerBinding = ""
	if err := st.SaveSupervisedJob(ctx, got); err != nil {
		t.Fatal(err)
	}
	updated, err := st.SupervisedJob(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.StoppedAt.IsSet() || updated.ReconcileSuspended || updated.OwnerBinding != "" {
		t.Fatalf("recovery/update did not persist: %+v", updated)
	}
	if updated.Revision != 2 {
		t.Fatalf("revision = %d, want 2", updated.Revision)
	}
}

func TestSupervisedJobsByProbeIncludesDisabledAndCompletedAndUniqueActiveIdentity(t *testing.T) {
	st, _ := openSupervisedJobsStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	dedup := "builtin|kb_history||source-b|"
	active := historyJobForTest("active", "source-b", dedup, now)
	active.ObservedState = bgjobwire.StateFailed
	disabled := historyJobForTest("disabled", "source-b", dedup, now)
	disabled.Enabled = false
	disabled.ObservedState = bgjobwire.StatePaused
	completed := historyJobForTest("completed", "source-b", dedup, now)
	completed.ObservedState = bgjobwire.StateCompleted
	for _, j := range []bgjobwire.Job{active, disabled, completed} {
		if err := st.SaveSupervisedJob(ctx, j); err != nil {
			t.Fatalf("save %s: %v", j.ID, err)
		}
	}
	jobs, err := st.SupervisedJobsByProbe(ctx, "builtin", "kb_history")
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 3 {
		t.Fatalf("history inventory returned %d rows, want active+disabled+completed: %+v", len(jobs), jobs)
	}

	duplicate := historyJobForTest("duplicate-active", "source-b", dedup, now)
	duplicate.ObservedState = bgjobwire.StateFailed
	err = st.SaveSupervisedJob(ctx, duplicate)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("second enabled incomplete identity should hit the partial unique index: %v", err)
	}
}

func TestSupervisedJobLatestReasonRoundTripAndMatterHealth(t *testing.T) {
	st, d := openSupervisedJobsStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	j := historyJobForTest("latest-reason", "source-latest", "builtin|kb_history||source-latest|", now)
	j.AlertState = "stalled"
	j.ReasonCode = "stalled"
	j.LatestReasonCode = "extension_unavailable"
	if err := st.SaveSupervisedJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	got, err := st.SupervisedJob(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LatestReasonCode != "extension_unavailable" || got.ReasonCode != "stalled" {
		t.Fatalf("initial reasons did not round-trip: episode=%q latest=%q", got.ReasonCode, got.LatestReasonCode)
	}
	got.LatestReasonCode = "driver_self_stop:asked"
	if err := st.SaveSupervisedJob(ctx, got); err != nil {
		t.Fatal(err)
	}
	updated, err := st.SupervisedJob(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.LatestReasonCode != "driver_self_stop:asked" || updated.ReasonCode != "stalled" {
		t.Fatalf("updated reasons: episode=%q latest=%q", updated.ReasonCode, updated.LatestReasonCode)
	}
	health, err := d.MatterHealth(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range health {
		if row.Kind == "job" && row.ID == string(j.ID) {
			if row.Reason != updated.LatestReasonCode {
				t.Fatalf("MatterHealth reason=%q, want latest diagnostic %q", row.Reason, updated.LatestReasonCode)
			}
			return
		}
	}
	t.Fatalf("job %q missing from MatterHealth: %+v", j.ID, health)
}

func TestSupervisedJobsQueryFiltersOwnerAndDueSource(t *testing.T) {
	st, _ := openSupervisedJobsStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	j := historyJobForTest("owner-query", "source-c", "builtin|kb_history||source-c|", now)
	j.SupervisorID = "owner-a"
	if err := st.SaveSupervisedJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	if rows, err := st.SupervisorJobs(ctx, "owner-a"); err != nil || len(rows) != 1 {
		t.Fatalf("owner query: rows=%+v err=%v", rows, err)
	}
	if rows, err := st.SupervisorJobs(ctx, "owner-b"); err != nil || len(rows) != 0 {
		t.Fatalf("cross-owner query: rows=%+v err=%v", rows, err)
	}
	due, err := st.DueSupervisedJobs(ctx, now.Add(time.Second), "builtin", "kb_history", "source-c")
	if err != nil || len(due) != 1 || due[0].ID != j.ID {
		t.Fatalf("source due query: rows=%+v err=%v", due, err)
	}
}

// TestSupervisedJobsQueriesAreParameterizedByProbeIdentity proves the store
// serves any registered source kind/target: a fictional identity is
// filtered without editing SQL or adding a source-specific method.
func TestSupervisedJobsQueriesAreParameterizedByProbeIdentity(t *testing.T) {
	st, _ := openSupervisedJobsStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	fiction := bgjobwire.Job{
		ID: "fiction-1", SupervisorID: "supervisor", Title: "Fiction line alpha",
		ProbeKind: "builtin", ProbeTarget: "fiction_line", ProbeSpec: bgjobwire.ProbeSpec{Source: "alpha"},
		PollIntervalSec: 60, StepTimeoutSec: 900, MaxRestSec: 86400, EscalateAfterSec: 1800,
		RequireCursorMove: true, Enabled: true, DedupKey: "builtin|fiction_line||alpha|",
		ObservedState: bgjobwire.StateUnknown, AlertState: "healthy",
		NextPollAt: now, CreatedAt: now, UpdatedAt: now,
	}
	other := historyJobForTest("history-other", "alpha", "builtin|kb_history||alpha|", now)
	for _, j := range []bgjobwire.Job{fiction, other} {
		if err := st.SaveSupervisedJob(ctx, j); err != nil {
			t.Fatal(err)
		}
	}

	rows, err := st.SupervisedJobsByProbe(ctx, "builtin", "fiction_line")
	if err != nil || len(rows) != 1 || rows[0].ID != fiction.ID {
		t.Fatalf("fictional probe inventory: rows=%+v err=%v", rows, err)
	}
	if rows, err := st.SupervisedJobsByProbe(ctx, "builtin", "kb_history"); err != nil || len(rows) != 1 || rows[0].ID != other.ID {
		t.Fatalf("history inventory leaked across target: rows=%+v err=%v", rows, err)
	}

	due, err := st.DueSupervisedJobs(ctx, now.Add(time.Second), "builtin", "fiction_line", "alpha")
	if err != nil || len(due) != 1 || due[0].ID != fiction.ID {
		t.Fatalf("fictional scoped due query: rows=%+v err=%v", due, err)
	}
	due, err = st.DueSupervisedJobs(ctx, now.Add(time.Second), "builtin", "fiction_line", "missing")
	if err != nil || len(due) != 0 {
		t.Fatalf("unknown source key matched rows: rows=%+v err=%v", due, err)
	}
}
