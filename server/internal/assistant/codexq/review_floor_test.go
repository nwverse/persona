package codexq

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type fakeReviewTx struct {
	pgx.Tx
	exec *fakeReviewExec
}

func (t *fakeReviewTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	t.exec.sql = sql
	t.exec.args = append([]any(nil), args...)
	if t.exec.err != nil {
		return pgconn.CommandTag{}, t.exec.err
	}
	return pgconn.NewCommandTag("UPDATE " + string(rune('0'+t.exec.affected))), nil
}

type fakeReviewExec struct {
	sql      string
	args     []any
	affected int64
	txCalls  int
	txErr    error
	err      error
}

func (*fakeReviewExec) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("direct Exec must not be called; expected db.FencedWriteTx")
}

func (*fakeReviewExec) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unused")
}

func (*fakeReviewExec) QueryRow(context.Context, string, ...any) pgx.Row { return nil }
func (*fakeReviewExec) Transaction(context.Context, func(pgx.Tx) error) error {
	return errors.New("unused")
}
func (f *fakeReviewExec) TransactionContext(ctx context.Context, fn func(context.Context, pgx.Tx) error) error {
	f.txCalls++
	if f.txErr != nil {
		return f.txErr
	}
	return fn(ctx, &fakeReviewTx{exec: f})
}
func (*fakeReviewExec) ReadSnapshot(context.Context, func(pgx.Tx) error) error {
	return errors.New("unused")
}
func (*fakeReviewExec) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults { return nil }

func TestSetInteractionRequiresReviewWithExecutor(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 123456789, time.UTC)
	ix := proto.Interaction{
		ID:             "ix_exec_1",
		MachineID:      "mac",
		SessionID:      "sess-1",
		CreatedAt:      now,
		RequiresReview: true,
	}

	if err := SetInteractionRequiresReviewWithExecutor(t.Context(), nil, ix); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("nil executor err = %v, want ErrNilExecutor", err)
	}
	if err := SetInteractionRequiresReviewWithExecutor(t.Context(), db.NewExecutor(nil), ix); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("nil DB handle err = %v, want ErrNilExecutor", err)
	}
	if err := SetInteractionRequiresReviewWithExecutor(t.Context(), db.NewExecutor(&db.DB{}), ix); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("detached DB handle err = %v, want ErrNilExecutor", err)
	}

	exec := &fakeReviewExec{affected: 1}
	if err := SetInteractionRequiresReviewWithExecutor(t.Context(), exec, ix); err != nil {
		t.Fatalf("SetInteractionRequiresReviewWithExecutor: %v", err)
	}
	if exec.txCalls != 1 {
		t.Fatalf("txCalls = %d, want 1 (must route through db.FencedWriteTx)", exec.txCalls)
	}
	if !strings.Contains(exec.sql, "UPDATE interactions SET payload = payload || $5::jsonb") ||
		!strings.Contains(exec.sql, "status = 'pending'") {
		t.Fatalf("unexpected SQL: %s", exec.sql)
	}
	if len(exec.args) != 5 || exec.args[0] != "ix_exec_1" || exec.args[1] != "mac" || exec.args[2] != "sess-1" ||
		exec.args[3] != now.Format(time.RFC3339Nano) || string(exec.args[4].([]byte)) != `{"requires_review":true}` {
		t.Fatalf("unexpected args: %#v", exec.args)
	}

	zeroExec := &fakeReviewExec{affected: 0}
	if err := SetInteractionRequiresReviewWithExecutor(t.Context(), zeroExec, ix); !errors.Is(err, ErrReviewFloorNotRecorded) {
		t.Fatalf("0 rows affected err = %v, want ErrReviewFloorNotRecorded", err)
	}

	fencedExec := &fakeReviewExec{txErr: db.ErrWriterLeaseLost}
	if err := SetInteractionRequiresReviewWithExecutor(t.Context(), fencedExec, ix); !errors.Is(err, db.ErrWriterLeaseLost) {
		t.Fatalf("fenced tx error = %v, want ErrWriterLeaseLost", err)
	}

	boom := errors.New("pg down")
	errExec := &fakeReviewExec{err: boom}
	if err := SetInteractionRequiresReviewWithExecutor(t.Context(), errExec, ix); !errors.Is(err, boom) {
		t.Fatalf("exec error = %v, want %v", err, boom)
	}
}

type slowBatchRecordStore struct {
	delay time.Duration
	calls atomic.Int32
}

func (s *slowBatchRecordStore) InteractionRecord(ctx context.Context, _ string) (*db.InteractionRecord, error) {
	s.calls.Add(1)
	timer := time.NewTimer(s.delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, nil
	}
}

func TestRecordLoaderSharesOneTimeoutBudget(t *testing.T) {
	if loader := RecordLoader(struct{}{}, func() context.Context { return t.Context() }, time.Second); loader != nil {
		t.Fatal("non-RecordStore must return nil loader")
	}

	store := &slowBatchRecordStore{delay: 45 * time.Millisecond}
	loader := RecordLoader(store, func() context.Context { return t.Context() }, 80*time.Millisecond)

	start := time.Now()
	var succeeded, timedOut int
	for i := range 6 {
		_, err := loader("ix_" + string(rune('a'+i)))
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, context.DeadlineExceeded):
			timedOut++
		default:
			t.Fatalf("unexpected err: %v", err)
		}
	}
	elapsed := time.Since(start)
	if succeeded < 1 || timedOut == 0 {
		t.Fatalf("expected early success and shared-budget timeouts, got succeeded=%d timedOut=%d", succeeded, timedOut)
	}
	if elapsed > 250*time.Millisecond {
		t.Fatalf("batch took %v; expected one shared ~80ms budget rather than per-card timeout accumulation", elapsed)
	}
}

// fakeReviewUpdater fails each update with err, unless it is ErrReviewFloorNotRecorded and insert saved the card.
type fakeReviewUpdater struct {
	err      error
	row      *db.InteractionRecord
	readErr  error
	inserted []proto.Interaction
}

func (f *fakeReviewUpdater) SetInteractionRequiresReview(context.Context, proto.Interaction) error {
	if errors.Is(f.err, ErrReviewFloorNotRecorded) && len(f.inserted) > 0 {
		return nil
	}
	return f.err
}

func (f *fakeReviewUpdater) InteractionRecord(context.Context, string) (*db.InteractionRecord, error) {
	return f.row, f.readErr
}

func (f *fakeReviewUpdater) InsertInteraction(_ context.Context, ix proto.Interaction) error {
	f.inserted = append(f.inserted, ix)
	return nil
}

func TestRecordRequiresReviewSavesAMissingRowFirst(t *testing.T) {
	at := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	ix := proto.Interaction{ID: "ix_1", MachineID: "mac", SessionID: "s1", CreatedAt: at, RequiresReview: true}
	older := ix
	older.CreatedAt = at.Add(-time.Minute)
	resumable := ix
	resumable.Resumable = true
	ended := func(status string, res *proto.Resolution) fakeReviewUpdater {
		return fakeReviewUpdater{err: ErrReviewFloorNotRecorded, row: &db.InteractionRecord{Interaction: ix, Status: status, Resolution: res}}
	}
	down := errors.New("db down")
	for _, tc := range []struct {
		name     string
		card     proto.Interaction
		updater  fakeReviewUpdater
		want     error
		inserted int
	}{
		{"row updated", ix, fakeReviewUpdater{}, nil, 0},
		{"no row: its first save failed", ix, fakeReviewUpdater{err: ErrReviewFloorNotRecorded}, nil, 1},
		{"only an older occurrence's row", ix, fakeReviewUpdater{err: ErrReviewFloorNotRecorded, row: &db.InteractionRecord{Interaction: older, Status: "pending"}}, nil, 1},
		{"cancelled at startup", ix, ended("cancelled", nil), nil, 1},
		{"cancelled at startup, but resumable", resumable, ended("cancelled", nil), ErrReviewFloorNotRecorded, 0},
		{"cancelled with a resolution", ix, ended("cancelled", &proto.Resolution{Dismiss: true}), ErrReviewFloorNotRecorded, 0},
		{"resolved", ix, ended("resolved", nil), ErrReviewFloorNotRecorded, 0},
		{"expired", ix, ended("expired", nil), ErrReviewFloorNotRecorded, 0},
		{"row unreadable", ix, fakeReviewUpdater{err: ErrReviewFloorNotRecorded, readErr: down}, down, 0},
		{"store down", ix, fakeReviewUpdater{err: down}, down, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := RecordRequiresReview(t.Context(), &tc.updater, tc.card); !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if len(tc.updater.inserted) != tc.inserted || tc.inserted == 1 && !tc.updater.inserted[0].RequiresReview {
				t.Fatalf("inserted = %+v, want %d with RequiresReview", tc.updater.inserted, tc.inserted)
			}
		})
	}
}

func TestFinishJoinedReview(t *testing.T) {
	dismissed := func(status string) string { return "dismissed:" + status }
	errNotPending := errors.New("not pending")
	ix := proto.Interaction{ID: "ix_1", RequiresReview: true}

	t.Run("real_write_error_keeps_admission_unreleased_and_does_not_show", func(t *testing.T) {
		boom := errors.New("db write fail")
		released, shown := false, false
		_, done, _, err := FinishJoinedReview(
			t.Context(), ix, true, true, false, &fakeReviewUpdater{err: boom}, time.Second, errNotPending, dismissed,
			func() (bool, bool, bool) { return false, false, false },
			func() (proto.Interaction, bool, bool, bool, bool, bool) {
				t.Fatal("confirm must not run on write failure")
				return proto.Interaction{}, false, false, false, false, false
			},
			func() { released = true },
			func(proto.Interaction) { shown = true },
			func() (proto.Resolution, error) { return proto.Resolution{}, nil },
		)
		if !done || !errors.Is(err, boom) || released || shown {
			t.Fatalf("unexpected result: done=%v err=%v released=%v shown=%v", done, err, released, shown)
		}
	})

	t.Run("write_error_when_already_answered_awaits_without_show", func(t *testing.T) {
		released, shown, awaited := false, false, false
		yes := true
		_, done, res, err := FinishJoinedReview(
			t.Context(), ix, true, true, false, &fakeReviewUpdater{err: ErrReviewFloorNotRecorded, row: &db.InteractionRecord{Interaction: ix, Status: "resolved"}}, time.Second, errNotPending, dismissed,
			func() (bool, bool, bool) { return true, false, false },
			func() (proto.Interaction, bool, bool, bool, bool, bool) {
				return proto.Interaction{}, false, false, false, false, false
			},
			func() { released = true },
			func(proto.Interaction) { shown = true },
			func() (proto.Resolution, error) {
				awaited = true
				return proto.Resolution{Allow: &yes}, nil
			},
		)
		if !done || !awaited || err != nil || res.Allow == nil || !*res.Allow || !released || shown {
			t.Fatalf("unexpected result: done=%v awaited=%v res=%+v err=%v released=%v shown=%v", done, awaited, res, err, released, shown)
		}
	})

	t.Run("confirm_claimed_end_session_returns_dismiss_without_show", func(t *testing.T) {
		released, shown := false, false
		_, done, res, err := FinishJoinedReview(
			t.Context(), ix, true, true, false, &fakeReviewUpdater{}, time.Second, errNotPending, dismissed,
			func() (bool, bool, bool) { return false, false, false },
			func() (proto.Interaction, bool, bool, bool, bool, bool) {
				return proto.Interaction{}, false, false, true, false, false
			},
			func() { released = true },
			func(proto.Interaction) { shown = true },
			func() (proto.Resolution, error) { return proto.Resolution{}, nil },
		)
		if !done || err != nil || !res.Dismiss || res.Reason != "dismissed:cancelled" || !released || shown {
			t.Fatalf("unexpected result: done=%v res=%+v err=%v released=%v shown=%v", done, res, err, released, shown)
		}
	})
}
