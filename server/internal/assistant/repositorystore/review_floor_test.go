package repositorystore

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRepositoryStoreReviewFloorFailClosed(t *testing.T) {
	var _ codexq.ReviewFloorUpdater = (*Store)(nil)

	ix := proto.Interaction{
		ID:             "ix_repo_nil",
		MachineID:      "mac",
		SessionID:      "sess-1",
		Kind:           proto.IxPermission,
		RequiresReview: true,
		CreatedAt:      time.Now().UTC().Truncate(time.Millisecond),
	}

	for _, tc := range []struct {
		name  string
		store *Store
	}{
		{name: "typed_nil_store", store: nil},
		{name: "nil_embedded_db", store: &Store{}},
		{name: "detached_embedded_db", store: &Store{DB: &db.DB{}}},
		{name: "new_detached_db", store: New(&db.DB{})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.store.SetInteractionRequiresReview(t.Context(), ix); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("SetInteractionRequiresReview() = %v, want ErrNilExecutor", err)
			}
			if err := codexq.PersistRequiresReview(t.Context(), time.Second, tc.store, ix); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("codexq.PersistRequiresReview() = %v, want ErrNilExecutor", err)
			}
		})
	}
}

func TestRepositoryStoreSetInteractionRequiresReviewPostgresAndWriterFence(t *testing.T) {
	st := open(t)
	peer := openExisting(t, os.Getenv(dbtest.Env))
	ctx := t.Context()

	created := time.Now().UTC().Truncate(time.Microsecond)
	ix := proto.Interaction{
		ID:             "ix_repo_pg_1",
		MachineID:      "mac",
		SessionID:      "sess-1",
		Kind:           proto.IxPermission,
		ToolName:       "Lark",
		OutwardWrite:   true,
		RequiresReview: false,
		CreatedAt:      created,
		ExpiresAt:      created.Add(10 * time.Minute),
	}
	if err := st.InsertInteraction(ctx, ix); err != nil {
		t.Fatalf("InsertInteraction: %v", err)
	}

	// Unleased DB updates the exact pending occurrence with zero writer-fence checks.
	tight := ix
	tight.RequiresReview = true
	if err := st.SetInteractionRequiresReview(ctx, tight); err != nil {
		t.Fatalf("SetInteractionRequiresReview(unleased): %v", err)
	}
	if got := st.DB.WriterFenceStats().CheckedTotal; got != 0 {
		t.Fatalf("unleased CheckedTotal = %d, want 0", got)
	}
	rec, err := st.InteractionRecord(ctx, ix.ID)
	if err != nil || rec == nil || rec.Status != "pending" || !rec.Interaction.RequiresReview {
		t.Fatalf("InteractionRecord after tighten = (%+v, %v), want pending RequiresReview=true", rec, err)
	}

	// Mismatched occurrence timestamp must not match.
	wrongTime := tight
	wrongTime.CreatedAt = created.Add(time.Second)
	if err := st.SetInteractionRequiresReview(ctx, wrongTime); !errors.Is(err, codexq.ErrReviewFloorNotRecorded) {
		t.Fatalf("wrong occurrence err = %v, want ErrReviewFloorNotRecorded", err)
	}

	// A card whose first save failed has no row: it is saved with its floor.
	unsaved := tight
	unsaved.ID = "ix_repo_pg_unsaved"
	if err := codexq.PersistRequiresReview(ctx, time.Second*5, st, unsaved); err != nil {
		t.Fatalf("PersistRequiresReview without a row: %v", err)
	}
	if rec, err := st.InteractionRecord(ctx, unsaved.ID); err != nil || rec == nil || rec.Status != "pending" || !rec.Interaction.RequiresReview {
		t.Fatalf("InteractionRecord of the card saved late = (%+v, %v), want pending RequiresReview=true", rec, err)
	}

	// Active writer lease runs through db.FencedWriteTx and increments CheckedTotal.
	l1, err := st.DB.AcquireManagerWriterLease(ctx, "review-floor-1", time.Minute)
	if err != nil {
		t.Fatalf("AcquireManagerWriterLease: %v", err)
	}
	st.DB.SetWriterLease(l1)
	if err := st.SetInteractionRequiresReview(ctx, tight); err != nil {
		t.Fatalf("SetInteractionRequiresReview(active lease): %v", err)
	}
	if got := st.DB.WriterFenceStats().CheckedTotal; got == 0 {
		t.Fatalf("active lease CheckedTotal = %d, want >= 1", got)
	}

	// Supersede lease from peer DB: observe mode records ObservedStaleTotal; enforce mode fails closed.
	if _, err := peer.DB.TakeoverManagerWriterLease(ctx, "review-floor-2", time.Minute); err != nil {
		t.Fatalf("TakeoverManagerWriterLease: %v", err)
	}
	st.DB.SetWriterFenceMode(db.WriterFenceModeObserve)
	st.DB.SetWriterFenceLogf(func(string, ...any) {})
	if err := st.SetInteractionRequiresReview(ctx, tight); err != nil {
		t.Fatalf("observe-mode stale SetInteractionRequiresReview = %v, want nil", err)
	}
	if got := st.DB.WriterFenceStats().ObservedStaleTotal; got != 1 {
		t.Fatalf("ObservedStaleTotal = %d, want 1", got)
	}

	st.DB.SetWriterFenceMode(db.WriterFenceModeEnforce)
	if err := st.SetInteractionRequiresReview(ctx, tight); !errors.Is(err, db.ErrWriterLeaseLost) {
		t.Fatalf("enforce-mode stale SetInteractionRequiresReview = %v, want ErrWriterLeaseLost", err)
	}
	if got := st.DB.WriterFenceStats().EnforcedStaleTotal; got != 1 {
		t.Fatalf("EnforcedStaleTotal = %d, want 1", got)
	}

	// Resolved row must not be updated.
	yes := true
	if err := peer.FinishInteraction(ctx, ix.ID, "resolved", &proto.Resolution{Allow: &yes}); err != nil {
		t.Fatalf("FinishInteraction: %v", err)
	}
	if err := peer.SetInteractionRequiresReview(ctx, tight); !errors.Is(err, codexq.ErrReviewFloorNotRecorded) {
		t.Fatalf("resolved row err = %v, want ErrReviewFloorNotRecorded", err)
	}
	if err := codexq.PersistRequiresReview(ctx, time.Second*5, peer, tight); !errors.Is(err, codexq.ErrReviewFloorNotRecorded) {
		t.Fatalf("PersistRequiresReview of a resolved row = %v, want ErrReviewFloorNotRecorded", err)
	}
	if status, _, err := peer.InteractionOutcome(ctx, ix.ID); err != nil || status != "resolved" {
		t.Fatalf("the resolved row was reopened: %q %v", status, err)
	}
}
