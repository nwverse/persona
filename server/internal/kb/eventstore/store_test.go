package eventstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/kbwire"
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

func openEventStore(t testing.TB) (*Store, *db.DB) {
	t.Helper()
	d := connectTestDB(t)
	if err := d.TruncateForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.NewExecutor(d).Exec(context.Background(), `TRUNCATE kb_event_checkpoints, kb_source_events`); err != nil {
		t.Fatal(err)
	}
	return NewFromDB(d), d
}

func kbTestPage(stream kbwire.EventStreamID, from, n int, tag string) []kbwire.DurableEvent {
	at := time.Date(2026, 12, 2, 8, 0, 0, 123000, time.UTC)
	out := make([]kbwire.DurableEvent, n)
	for i := range out {
		pos := from + i
		out[i] = kbwire.DurableEvent{StreamID: stream, Position: kbwire.EventPosition(pos),
			EventID: kbwire.SourceEventID(fmt.Sprintf("ev_%s_%d", tag, pos)), Kind: kbwire.SourceCommitted, ObservedAt: at,
			SourceRefs: []kbwire.DurableSourceRef{{SourceID: "src", SourceRevision: kbwire.SourceRevision(fmt.Sprintf("rev_%s_%d", tag, pos)),
				SourceEpoch: "ep", ChatID: "chat", Digest: "dg_" + tag, ObservedAt: at}}}
	}
	return out
}

func TestStoreZeroAndNilFailClosed(t *testing.T) {
	ctx := context.Background()
	stream := kbwire.EventStreamID("stream_test")
	consumer := kbwire.EventConsumer("consumer_test")
	page := kbTestPage(stream, 1, 1, "a")
	progress := kbwire.RetainProgress{EventID: "ev_a_1", NextRef: 0}

	for _, tc := range []struct {
		name  string
		store *Store
	}{
		{"nil_store", nil},
		{"zero_store", &Store{}},
		{"nil_exec", New(nil)},
		{"nil_db", NewFromDB(nil)},
		{"detached_db", NewFromDB(&db.DB{})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.store.AppendKBDurableEvents(ctx, stream, page); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("AppendKBDurableEvents() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.KBDurableEventFrontier(ctx, stream); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("KBDurableEventFrontier() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.KBDurableEventsAfter(ctx, stream, 0, 10); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("KBDurableEventsAfter() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.KBEventCheckpoint(ctx, stream, consumer); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("KBEventCheckpoint() err = %v, want ErrNilExecutor", err)
			}
			if err := tc.store.AdvanceKBEventCheckpoint(ctx, stream, consumer, 1); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("AdvanceKBEventCheckpoint() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.KBRetainCheckpoint(ctx, stream, consumer); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("KBRetainCheckpoint() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.KBRetainPurgeCandidates(ctx, consumer, []string{"chat"}); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("KBRetainPurgeCandidates() err = %v, want ErrNilExecutor", err)
			}
			if err := tc.store.SaveKBRetainProgress(ctx, stream, consumer, kbwire.RetainCheckpoint{}, progress); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("SaveKBRetainProgress() err = %v, want ErrNilExecutor", err)
			}
			if err := tc.store.DiscardKBPurgeRetainProgress(ctx, "example", nil); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("DiscardKBPurgeRetainProgress() err = %v, want ErrNilExecutor", err)
			}
		})
	}
}

func TestStoreOf(t *testing.T) {
	if got := StoreOf(nil); got != nil {
		t.Fatalf("StoreOf(nil) = %v, want nil", got)
	}
	if got := StoreOf((*db.DB)(nil)); got != nil {
		t.Fatalf("StoreOf(typed nil *db.DB) = %v, want nil", got)
	}
	if got := StoreOf((*Store)(nil)); got != nil {
		t.Fatalf("StoreOf(typed nil *Store) = %v, want nil", got)
	}
	if got := StoreOf("unrelated"); got != nil {
		t.Fatalf("StoreOf(unrelated) = %v, want nil", got)
	}
	st := NewFromDB(&db.DB{})
	if got := StoreOf(st); got != st {
		t.Fatalf("StoreOf(*Store) = %v, want same instance", got)
	}
	if got := StoreOf(&db.DB{}); got == nil {
		t.Fatal("StoreOf(&db.DB{}) = nil, want non-nil adapted *Store")
	}
}

// A page is all or nothing: an identical replay succeeds without new rows, and one conflicting receipt fails the page
// with the position of the first conflict while none of the page's new positions stay behind.
func TestAppendKBDurableEventsReplayAndConflict(t *testing.T) {
	st, d := openEventStore(t)
	ctx := t.Context()
	const stream = kbwire.EventStreamID("stream_test")
	exec := db.NewExecutor(d)
	count := func() int {
		var n int
		if err := exec.QueryRow(ctx, `SELECT count(*) FROM kb_source_events WHERE stream_id = $1`, string(stream)).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	page := kbTestPage(stream, 1, 6, "a")
	if err := st.AppendKBDurableEvents(ctx, stream, page); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendKBDurableEvents(ctx, stream, page); err != nil {
		t.Fatalf("identical replay: %v", err)
	}
	if n := count(); n != 6 {
		t.Fatalf("rows after replay = %d, want 6", n)
	}
	// Two conflicts, a replay and new rows on both sides of the first conflict.
	mixed := kbTestPage(stream, 7, 1, "a")
	mixed = append(mixed, page[0])
	mixed = append(mixed, kbTestPage(stream, 3, 2, "b")...)
	mixed = append(mixed, kbTestPage(stream, 8, 2, "a")...)
	err := st.AppendKBDurableEvents(ctx, stream, mixed)
	if err == nil || err.Error() != "conflicting source event at position 3" {
		t.Fatalf("conflicting page: %v", err)
	}
	if n := count(); n != 6 {
		t.Fatalf("rows after conflicting page = %d, want 6", n)
	}
	// the same position twice in one page: identical is a replay, different is a conflict
	dup := append(kbTestPage(stream, 7, 1, "a"), kbTestPage(stream, 7, 1, "a")...)
	if err := st.AppendKBDurableEvents(ctx, stream, dup); err != nil {
		t.Fatalf("duplicate identical position: %v", err)
	}
	bad := append(kbTestPage(stream, 8, 1, "a"), kbTestPage(stream, 8, 1, "c")...)
	if err := st.AppendKBDurableEvents(ctx, stream, bad); err == nil || !strings.Contains(err.Error(), "position 8") {
		t.Fatalf("duplicate conflicting position: %v", err)
	}
	if n := count(); n != 7 {
		t.Fatalf("rows = %d, want 7", n)
	}
	// invalid input is rejected before anything is written
	inv := kbTestPage(stream, 20, 2, "a")
	inv[1].SourceRefs[0].Digest = ""
	if err := st.AppendKBDurableEvents(ctx, stream, inv); err == nil || err.Error() != "inconsistent source event references" {
		t.Fatalf("invalid page: %v", err)
	}
	// A different position with a reused event ID violates the unique index.
	reused := kbTestPage(stream, 20, 2, "a")
	reused[1].EventID = page[0].EventID
	var pgErr *pgconn.PgError
	err = st.AppendKBDurableEvents(ctx, stream, reused)
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("expected the original unique violation, got %v", err)
	}
	if n := count(); n != 7 {
		t.Fatalf("rows after invalid page = %d, want 7", n)
	}
}
