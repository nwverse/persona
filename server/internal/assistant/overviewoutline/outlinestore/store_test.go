package outlinestore

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// TestMain gives this package an isolated database so concurrent server test lanes do not share state.
func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func connectTestDB(t testing.TB) *db.DB {
	t.Helper()
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " not set")
	}
	d, err := db.Open(context.Background(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	return d
}

func openStore(t testing.TB) *Store {
	t.Helper()
	d := connectTestDB(t)
	h := db.NewExecutor(d)
	if _, err := h.Exec(context.Background(), `TRUNCATE overview_outline_nodes, overview_outline_prompt_config CASCADE`); err != nil {
		t.Fatal(err)
	}
	return NewFromDB(d)
}

type outlineStoreProvider struct{ s *Store }

func (p outlineStoreProvider) OutlineStoreHandle() *Store { return p.s }

type customOutlineReader struct {
	called bool
}

func (c *customOutlineReader) GetOutlineNode(_ context.Context, id string) (OutlineNodeRow, error) {
	c.called = true
	return OutlineNodeRow{ID: id}, nil
}

func TestStoreOf(t *testing.T) {
	if got := StoreOf(nil); got != nil {
		t.Fatalf("StoreOf(nil) = %v, want nil", got)
	}
	var nilStore *Store
	if got := StoreOf(nilStore); got != nil {
		t.Fatalf("StoreOf((*Store)(nil)) = %v, want nil", got)
	}
	var nilDB *db.DB
	if got := StoreOf(nilDB); got != nil {
		t.Fatalf("StoreOf((*db.DB)(nil)) = %v, want nil", got)
	}
	var nilHandle *db.SQLHandle
	if got := StoreOf(nilHandle); got != nil {
		t.Fatalf("StoreOf((*db.SQLHandle)(nil)) = %v, want nil", got)
	}
	if got := StoreOf("unrelated"); got != nil {
		t.Fatalf("StoreOf(string) = %v, want nil", got)
	}

	s := New(db.NewExecutor(&db.DB{}))
	if got := StoreOf(s); got != s {
		t.Fatalf("StoreOf(*Store) = %p, want %p", got, s)
	}
	if got := StoreOf(outlineStoreProvider{s: s}); got != s {
		t.Fatalf("StoreOf(provider) = %p, want %p", got, s)
	}
	if got := StoreOf(&db.DB{}); got == nil {
		t.Fatal("StoreOf(&db.DB{}) = nil, want non-nil adapted *Store")
	}
	h := db.NewExecutor(&db.DB{})
	if got := StoreOf(h); got == nil {
		t.Fatal("StoreOf(db.SQLHandle) = nil, want non-nil adapted *Store")
	}
	if got := StoreOf(&h); got == nil {
		t.Fatal("StoreOf(*db.SQLHandle) = nil, want non-nil adapted *Store")
	}
}

func TestResolve(t *testing.T) {
	type getter interface {
		GetOutlineNode(context.Context, string) (OutlineNodeRow, error)
	}
	if _, ok := Resolve[getter](nil); ok {
		t.Fatal("Resolve(nil) succeeded, want false")
	}
	if _, ok := Resolve[getter]((*db.DB)(nil)); ok {
		t.Fatal("Resolve((*db.DB)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[getter]("unrelated"); ok {
		t.Fatal("Resolve(string) succeeded, want false")
	}
	if g, ok := Resolve[getter]((*Store)(nil)); ok {
		if _, err := g.GetOutlineNode(context.Background(), "n1"); !errors.Is(err, db.ErrNilExecutor) {
			t.Fatalf("Resolve((*Store)(nil)).GetOutlineNode err = %v, want db.ErrNilExecutor", err)
		}
	}
	custom := &customOutlineReader{}
	gotCustom, ok := Resolve[getter](custom)
	if !ok || gotCustom != custom {
		t.Fatalf("Resolve(custom) = (%v, %v), want (%p, true)", gotCustom, ok, custom)
	}
	if _, err := gotCustom.GetOutlineNode(context.Background(), "n1"); err != nil || !custom.called {
		t.Fatalf("custom getter err=%v called=%v", err, custom.called)
	}
	gotDB, ok := Resolve[getter](&db.DB{})
	if !ok || gotDB == nil {
		t.Fatalf("Resolve(&db.DB{}) = (%v, %v), want adapted *Store", gotDB, ok)
	}
	if _, err := gotDB.GetOutlineNode(context.Background(), "n1"); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted detached *db.DB GetOutlineNode err = %v, want db.ErrNilExecutor", err)
	}
}

func TestNilExecutorFailsClosed(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	dir := "dir-a"
	var nilHandle *db.SQLHandle

	cases := []struct {
		name string
		s    *Store
	}{
		{"nil store", nil},
		{"zero store", &Store{}},
		{"nil executor", New(nil)},
		{"typed-nil handle", New(nilHandle)},
		{"nil db", NewFromDB(nil)},
		{"detached db", NewFromDB(&db.DB{})},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.s
			if _, err := s.ListOutlineNodes(ctx, &dir); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("ListOutlineNodes err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.GetOutlineNode(ctx, "n1"); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("GetOutlineNode err = %v, want ErrNilExecutor", err)
			}
			if _, _, err := s.GetOutlineNodeBySourceKey(ctx, dir, "k1"); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("GetOutlineNodeBySourceKey err = %v, want ErrNilExecutor", err)
			}
			if err := s.InsertOutlineNode(ctx, OutlineNodeRow{ID: "n1"}); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("InsertOutlineNode err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.EditOutlineNode(ctx, "n1", func(*OutlineNodeRow) error { return nil }); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("EditOutlineNode err = %v, want ErrNilExecutor", err)
			}
			if err := s.UpdateOutlineNodeAuto(ctx, OutlineNodeRow{ID: "n1"}); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("UpdateOutlineNodeAuto err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.SetOutlineSubtreeCleared(ctx, "n1", &now, now); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("SetOutlineSubtreeCleared err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.ClearReadOutlineNodes(ctx, &dir, now); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("ClearReadOutlineNodes err = %v, want ErrNilExecutor", err)
			}
			if _, _, err := s.GetOutlinePromptConfig(ctx, "global"); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("GetOutlinePromptConfig err = %v, want ErrNilExecutor", err)
			}
			if err := s.PutOutlinePromptConfig(ctx, OutlinePromptConfigRow{Scope: "global"}); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("PutOutlinePromptConfig err = %v, want ErrNilExecutor", err)
			}
			if err := s.DeleteOutlinePromptConfig(ctx, "global"); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("DeleteOutlinePromptConfig err = %v, want ErrNilExecutor", err)
			}
		})
	}
}

func TestOutlineWriteErrMapping(t *testing.T) {
	if got := outlineWriteErr(nil); got != nil {
		t.Fatalf("outlineWriteErr(nil) = %v, want nil", got)
	}
	if got := outlineWriteErr(&pgconn.PgError{Code: "23503"}); !errors.Is(got, ErrOutlineNodeNotFound) {
		t.Fatalf("code 23503 = %v, want ErrOutlineNodeNotFound", got)
	}
	for _, code := range []string{"23514", "23505", "22007", "22008"} {
		if got := outlineWriteErr(&pgconn.PgError{Code: code}); !errors.Is(got, ErrInvalidOutlineNode) {
			t.Fatalf("code %s = %v, want ErrInvalidOutlineNode", code, got)
		}
	}
	other := &pgconn.PgError{Code: "40001"}
	if got := outlineWriteErr(other); got != other {
		t.Fatalf("code 40001 = %v, want original error", got)
	}
}

func TestOutlineNodesCRUDProtectionSubtreeAndCyclesPostgres(t *testing.T) {
	s := openStore(t)
	ctx := context.Background()
	day := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	t0 := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Minute)
	dirA := "dir-a"
	dirB := "dir-b"

	// Missing lookups return ErrOutlineNodeNotFound / found=false.
	if _, err := s.GetOutlineNode(ctx, "missing"); !errors.Is(err, ErrOutlineNodeNotFound) {
		t.Fatalf("GetOutlineNode(missing) = %v, want ErrOutlineNodeNotFound", err)
	}
	if _, found, err := s.GetOutlineNodeBySourceKey(ctx, dirA, "item:missing"); err != nil || found {
		t.Fatalf("GetOutlineNodeBySourceKey(missing) = (%v, %v), want (false, nil)", found, err)
	}

	// Insert top-level groups in two directions plus subgroup and leaves.
	gA := OutlineNodeRow{
		ID: "g-a", DirectionID: dirA, SortOrder: 0, ActivityDate: day,
		Kind: "group", SourceKind: "chat", Title: "Group A", Status: "in_progress",
		SourceKey: "group:a", Revision: 0, UpdatedAt: t0,
	}
	if err := s.InsertOutlineNode(ctx, gA); err != nil {
		t.Fatalf("InsertOutlineNode(gA): %v", err)
	}
	gB := OutlineNodeRow{
		ID: "g-b", DirectionID: dirB, SortOrder: 0, ActivityDate: day,
		Kind: "group", SourceKind: "chat", Title: "Group B", Status: "in_progress",
		Revision: 1, UserAdded: true, UserLocked: true, UpdatedAt: t0,
	}
	if err := s.InsertOutlineNode(ctx, gB); err != nil {
		t.Fatalf("InsertOutlineNode(gB): %v", err)
	}

	// Cross-direction parent is refused on insert with ErrOutlineNodeNotFound.
	cross := OutlineNodeRow{
		ID: "cross", DirectionID: dirA, ParentID: "g-b", SortOrder: 0, ActivityDate: day,
		Kind: "question", SourceKind: "chat", Title: "Cross", Status: "concluded",
		Revision: 1, UpdatedAt: t0,
	}
	if err := s.InsertOutlineNode(ctx, cross); !errors.Is(err, ErrOutlineNodeNotFound) {
		t.Fatalf("InsertOutlineNode(cross-direction) = %v, want ErrOutlineNodeNotFound", err)
	}

	subA := OutlineNodeRow{
		ID: "sub-a", DirectionID: dirA, ParentID: "g-a", SortOrder: 0, ActivityDate: day,
		Kind: "subgroup", SourceKind: "chat", Title: "Sub A", Status: "in_progress",
		Revision: 1, UpdatedAt: t0,
	}
	if err := s.InsertOutlineNode(ctx, subA); err != nil {
		t.Fatalf("InsertOutlineNode(subA): %v", err)
	}
	autoItem := OutlineNodeRow{
		ID: "item-auto", DirectionID: dirA, ParentID: "sub-a", SortOrder: 0, ActivityDate: day,
		Kind: "question", SourceKind: "chat", Title: "Auto question", Summary: "s1", Status: "concluded",
		SourceConversationID: "conv-1", SourceMessageAnchor: "msg-1", SourceKey: "item:q1",
		Revision: 1, UpdatedAt: t0,
	}
	if err := s.InsertOutlineNode(ctx, autoItem); err != nil {
		t.Fatalf("InsertOutlineNode(autoItem): %v", err)
	}
	ownerItem := OutlineNodeRow{
		ID: "item-owner", DirectionID: dirA, ParentID: "g-a", SortOrder: 1, ActivityDate: day,
		Kind: "task_ref", SourceKind: "task", Title: "Owner item", Status: "concluded",
		SourceTodoID: "todo-1", Revision: 1, UserAdded: true, UserLocked: true, UpdatedAt: t0,
	}
	if err := s.InsertOutlineNode(ctx, ownerItem); err != nil {
		t.Fatalf("InsertOutlineNode(ownerItem): %v", err)
	}

	// GREATEST(revision, 1) clamps 0 to 1 on insert.
	gotGA, err := s.GetOutlineNode(ctx, "g-a")
	if err != nil || gotGA.Revision != 1 {
		t.Fatalf("GetOutlineNode(g-a) = (%+v, %v), want revision 1", gotGA, err)
	}
	gotByKey, found, err := s.GetOutlineNodeBySourceKey(ctx, dirA, "item:q1")
	if err != nil || !found || gotByKey.ID != "item-auto" {
		t.Fatalf("GetOutlineNodeBySourceKey = (%+v, %v, %v)", gotByKey, found, err)
	}

	// ListOutlineNodes filters by direction or returns all when nil.
	rowsA, err := s.ListOutlineNodes(ctx, &dirA)
	if err != nil || len(rowsA) != 4 {
		t.Fatalf("ListOutlineNodes(dirA) len=%d err=%v, want 4", len(rowsA), err)
	}
	rowsAll, err := s.ListOutlineNodes(ctx, nil)
	if err != nil || len(rowsAll) != 5 {
		t.Fatalf("ListOutlineNodes(nil) len=%d err=%v, want 5", len(rowsAll), err)
	}

	// EditOutlineNode rejects self/descendant cycles, cross-direction parents, and rolls back on edit errors.
	if _, err := s.EditOutlineNode(ctx, "g-a", func(r *OutlineNodeRow) error {
		r.ParentID = "g-a"
		r.UpdatedAt = t1
		return nil
	}); !errors.Is(err, ErrInvalidOutlineNode) {
		t.Fatalf("EditOutlineNode(self parent) = %v, want ErrInvalidOutlineNode", err)
	}
	if _, err := s.EditOutlineNode(ctx, "g-a", func(r *OutlineNodeRow) error {
		r.ParentID = "sub-a"
		r.UpdatedAt = t1
		return nil
	}); !errors.Is(err, ErrInvalidOutlineNode) {
		t.Fatalf("EditOutlineNode(cycle to child) = %v, want ErrInvalidOutlineNode", err)
	}
	if _, err := s.EditOutlineNode(ctx, "g-a", func(r *OutlineNodeRow) error {
		r.ParentID = "item-auto"
		r.UpdatedAt = t1
		return nil
	}); !errors.Is(err, ErrInvalidOutlineNode) {
		t.Fatalf("EditOutlineNode(cycle to grandchild) = %v, want ErrInvalidOutlineNode", err)
	}
	if _, err := s.EditOutlineNode(ctx, "sub-a", func(r *OutlineNodeRow) error {
		r.ParentID = "g-b"
		r.UpdatedAt = t1
		return nil
	}); !errors.Is(err, ErrInvalidOutlineNode) {
		t.Fatalf("EditOutlineNode(cross-direction) = %v, want ErrInvalidOutlineNode", err)
	}
	sentinel := errors.New("abort edit")
	if _, err := s.EditOutlineNode(ctx, "g-a", func(r *OutlineNodeRow) error {
		r.Title = "Should not persist"
		return sentinel
	}); !errors.Is(err, sentinel) {
		t.Fatalf("EditOutlineNode(edit error) = %v, want sentinel", err)
	}
	if afterAbort, err := s.GetOutlineNode(ctx, "g-a"); err != nil || afterAbort.Title != "Group A" {
		t.Fatalf("after aborted edit g-a = (%+v, %v), want unchanged title", afterAbort, err)
	}
	if _, err := s.EditOutlineNode(ctx, "missing", func(*OutlineNodeRow) error { return nil }); !errors.Is(err, ErrOutlineNodeNotFound) {
		t.Fatalf("EditOutlineNode(missing) = %v, want ErrOutlineNodeNotFound", err)
	}

	// UpdateOutlineNodeAuto succeeds on unlocked node and refuses user_added/user_locked nodes.
	autoUpdate := gotByKey
	autoUpdate.Title = "Auto question v2"
	autoUpdate.Revision = 2
	autoUpdate.SourceConversationID = "" // COALESCE preserves existing source_conversation_id
	autoUpdate.UpdatedAt = t1
	if err := s.UpdateOutlineNodeAuto(ctx, autoUpdate); err != nil {
		t.Fatalf("UpdateOutlineNodeAuto(unlocked): %v", err)
	}
	reloaded, err := s.GetOutlineNode(ctx, "item-auto")
	if err != nil || reloaded.Title != "Auto question v2" || reloaded.SourceConversationID != "conv-1" || reloaded.Revision != 2 {
		t.Fatalf("reloaded auto item = (%+v, %v)", reloaded, err)
	}

	// Owner-added node is refused.
	ownerUpdate := ownerItem
	ownerUpdate.Title = "Overwrite attempt"
	ownerUpdate.UpdatedAt = t1
	if err := s.UpdateOutlineNodeAuto(ctx, ownerUpdate); !errors.Is(err, ErrOutlineNodeProtected) {
		t.Fatalf("UpdateOutlineNodeAuto(user_added) = %v, want ErrOutlineNodeProtected", err)
	}

	// Locking an automatic node via EditOutlineNode protects it from subsequent UpdateOutlineNodeAuto.
	ackAt := t1
	edited, err := s.EditOutlineNode(ctx, "item-auto", func(r *OutlineNodeRow) error {
		r.AckedAt = &ackAt
		r.AckedRevision = r.Revision
		r.UserLocked = true
		r.UpdatedAt = t1
		return nil
	})
	if err != nil || !edited.UserLocked || edited.AckedAt == nil || edited.AckedRevision != 2 {
		t.Fatalf("EditOutlineNode(lock+ack) = (%+v, %v)", edited, err)
	}
	autoUpdate.Title = "Should fail"
	if err := s.UpdateOutlineNodeAuto(ctx, autoUpdate); !errors.Is(err, ErrOutlineNodeProtected) {
		t.Fatalf("UpdateOutlineNodeAuto(user_locked) = %v, want ErrOutlineNodeProtected", err)
	}

	// ClearReadOutlineNodes clears read leaves in dir-a only (not groups, not unread ownerItem).
	clearedRead, err := s.ClearReadOutlineNodes(ctx, &dirA, t1)
	if err != nil || clearedRead != 1 {
		t.Fatalf("ClearReadOutlineNodes(dirA) = (%d, %v), want (1, nil)", clearedRead, err)
	}

	// SetOutlineSubtreeCleared updates all 4 rows in g-a's subtree (g-a, sub-a, item-owner were NULL; item-auto had t1 != clearTime).
	clearTime := t1.Add(time.Minute)
	changed, err := s.SetOutlineSubtreeCleared(ctx, "g-a", &clearTime, clearTime)
	if err != nil || changed != 4 {
		t.Fatalf("SetOutlineSubtreeCleared(clear) = (%d, %v), want (4, nil)", changed, err)
	}
	// Repeating clear with identical timestamp changes 0 rows and succeeds because g-a exists.
	changedAgain, err := s.SetOutlineSubtreeCleared(ctx, "g-a", &clearTime, clearTime)
	if err != nil || changedAgain != 0 {
		t.Fatalf("SetOutlineSubtreeCleared(idempotent) = (%d, %v), want (0, nil)", changedAgain, err)
	}
	// Missing id fails with ErrOutlineNodeNotFound.
	if _, err := s.SetOutlineSubtreeCleared(ctx, "missing", &clearTime, clearTime); !errors.Is(err, ErrOutlineNodeNotFound) {
		t.Fatalf("SetOutlineSubtreeCleared(missing) = %v, want ErrOutlineNodeNotFound", err)
	}
	// Restore subtree brings all 4 rows back.
	restored, err := s.SetOutlineSubtreeCleared(ctx, "g-a", nil, clearTime.Add(time.Minute))
	if err != nil || restored != 4 {
		t.Fatalf("SetOutlineSubtreeCleared(restore) = (%d, %v), want (4, nil)", restored, err)
	}
}

func TestOutlinePromptConfigPostgres(t *testing.T) {
	s := openStore(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Minute)

	if _, found, err := s.GetOutlinePromptConfig(ctx, "global"); err != nil || found {
		t.Fatalf("GetOutlinePromptConfig(missing) = (%v, %v), want (false, nil)", found, err)
	}
	if err := s.PutOutlinePromptConfig(ctx, OutlinePromptConfigRow{
		Scope: "global", CustomInstructions: "Be concise.", RequireExplicitSubject: true, UpdatedAt: t0,
	}); err != nil {
		t.Fatalf("PutOutlinePromptConfig(insert): %v", err)
	}
	got, found, err := s.GetOutlinePromptConfig(ctx, "global")
	if err != nil || !found || got.CustomInstructions != "Be concise." || !got.RequireExplicitSubject {
		t.Fatalf("GetOutlinePromptConfig = (%+v, %v, %v)", got, found, err)
	}
	if err := s.PutOutlinePromptConfig(ctx, OutlinePromptConfigRow{
		Scope: "global", CustomInstructions: "Group by topic.", RequireExplicitSubject: false, UpdatedAt: t1,
	}); err != nil {
		t.Fatalf("PutOutlinePromptConfig(update): %v", err)
	}
	got, found, err = s.GetOutlinePromptConfig(ctx, "global")
	if err != nil || !found || got.CustomInstructions != "Group by topic." || got.RequireExplicitSubject {
		t.Fatalf("GetOutlinePromptConfig(updated) = (%+v, %v, %v)", got, found, err)
	}
	if err := s.DeleteOutlinePromptConfig(ctx, "global"); err != nil {
		t.Fatalf("DeleteOutlinePromptConfig: %v", err)
	}
	if err := s.DeleteOutlinePromptConfig(ctx, "global"); err != nil {
		t.Fatalf("DeleteOutlinePromptConfig(missing): %v", err)
	}
	if _, found, err := s.GetOutlinePromptConfig(ctx, "global"); err != nil || found {
		t.Fatalf("GetOutlinePromptConfig(after delete) = (%v, %v), want (false, nil)", found, err)
	}
}
