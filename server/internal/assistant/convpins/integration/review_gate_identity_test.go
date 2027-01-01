package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/manualreview"
	"github.com/nwverse/persona/server/internal/directionid"
)

// reviewGateDS is the real store and the seat-backed identity directory the production gate uses.
type reviewGateDS struct {
	store *repositorystore.Store
	dir   supervisionstore.Directory
}

func reviewGate(t *testing.T) (*reviewGateDS, *pgx.Conn) {
	t.Helper()
	store, observer, _ := postgres(t)
	ds := &reviewGateDS{store: store, dir: supervisionstore.Open(store.DB, "main-1", "", nil)}
	return ds, observer
}

func (ds *reviewGateDS) save(t *testing.T, raw string) {
	t.Helper()
	if err := ds.store.PutSetting(context.Background(), manualreview.Key, json.RawMessage(raw)); err != nil {
		t.Fatal(err)
	}
}

func (ds *reviewGateDS) raw(t *testing.T) string {
	t.Helper()
	var raw json.RawMessage
	found, err := ds.store.Setting(context.Background(), manualreview.Key, &raw)
	if err != nil || !found {
		t.Fatalf("read review gate: found=%v err=%v", found, err)
	}
	return string(raw)
}

// freshDir drops the cache so seats written by another connection are read.
func (ds *reviewGateDS) freshDir() {
	ds.dir = supervisionstore.Open(ds.store.DB, "main-1", "", nil)
}

func (ds *reviewGateDS) resolver() manualreview.DirectionResolver {
	return func(ctx context.Context, id string) (directionid.ID, error) {
		ids, err := ds.dir.Identities(ctx, []string{id})
		if err != nil {
			return ids.Of(id), err
		}
		return ids.Of(id), nil
	}
}

func reviewGateEnforce(t *testing.T, ds *reviewGateDS, caller string, resolve manualreview.DirectionResolver) error {
	t.Helper()
	g := manualreview.NewGate(ds.store, func(context.Context, string, string) (book.Todo, error) {
		return book.Todo{}, nil
	}, t.Logf).
		WithParents(func(context.Context, string) (book.Todo, bool, error) { return book.Todo{}, false, nil },
			func() []book.Todo { return nil },
			func(context.Context, []string) (map[string][]repository.TaskRepository, error) {
				return map[string][]repository.TaskRepository{}, nil
			},
			func([]string) (map[string]bool, error) { return map[string]bool{}, nil }).
		WithDirectionResolver(resolve)
	task := manualreview.NewTask("review", "", "", "")
	_, err := g.Enforce(context.Background(), caller, []manualreview.Task{task}, false)
	return err
}

// reviewTakeover writes the handoff as the seat records do: x's seat ends, y begins in its place and the succession
// names the direction. Each extra newLead gets a bare seat beginning a direction of its own.
func reviewTakeover(t *testing.T, observer *pgx.Conn, from, to, direction string, newLead ...string) {
	t.Helper()
	ctx := context.Background()
	if _, err := observer.Exec(ctx, `INSERT INTO assistant_supervisors(conversation_id,scope) VALUES($1,'direction')`, from); err != nil {
		t.Fatal(err)
	}
	if _, err := observer.Exec(ctx, `WITH ended AS (
			UPDATE assistant_supervisors SET ended_at=now() WHERE conversation_id=$1 AND ended_at IS NULL RETURNING seat_id
		), began AS (
			INSERT INTO assistant_supervisors(conversation_id,scope) VALUES($2,'direction') RETURNING seat_id
		)
		INSERT INTO assistant_direction_successions(seat_id,from_seat_id,direction_id)
		SELECT began.seat_id, ended.seat_id, $3 FROM began, ended`, from, to, direction); err != nil {
		t.Fatal(err)
	}
	for _, c := range newLead {
		if _, err := observer.Exec(ctx, `INSERT INTO assistant_supervisors(conversation_id,scope) VALUES($1,'direction')`, c); err != nil {
			t.Fatal(err)
		}
	}
}

func insertReviewSeat(t *testing.T, observer *pgx.Conn, conversation string) {
	t.Helper()
	if _, err := observer.Exec(context.Background(), `INSERT INTO assistant_supervisors(conversation_id,scope) VALUES($1,'direction')`, conversation); err != nil {
		t.Fatal(err)
	}
}

func isEnforced(err error) bool {
	return err != nil && strings.Contains(err.Error(), "REVIEW_REQUIRES_PARENT_TODO")
}

func zeroDirectionID() directionid.ID {
	var zero directionid.ID
	return zero
}

// Class 1: without a handoff the stored document stays byte-identical and the caller's decision is the conversation key.
func TestReviewGateNoTakeoverUnchanged(t *testing.T) {
	ds, observer := reviewGate(t)
	insertReviewSeat(t, observer, "x")
	const raw = `{"mode":"off","directions":{"x":"enforce"}}`
	ds.save(t, raw)
	before := ds.raw(t)
	if err := reviewGateEnforce(t, ds, "x", ds.resolver()); !isEnforced(err) {
		t.Fatalf("x dispatch not enforced before takeover: %v", err)
	}
	if err := reviewGateEnforce(t, ds, "main", ds.resolver()); err != nil {
		t.Fatalf("main uses global off: %v", err)
	}
	if after := ds.raw(t); after != before {
		t.Fatalf("read paths rewrote the stored document: %q want %q", after, before)
	}
}

// Class 2: after x hands the direction to y, y's dispatch still meets the enforce entry under the fixed id.
func TestReviewGateEnforceSurvivesTakeover(t *testing.T) {
	ds, observer := reviewGate(t)
	reviewTakeover(t, observer, "x", "y", "x")
	ds.save(t, `{"mode":"off","directions":{"x":"enforce"}}`)
	ds.freshDir()
	if err := reviewGateEnforce(t, ds, "y", ds.resolver()); !isEnforced(err) {
		t.Fatalf("y dispatch after takeover not enforced: %v", err)
	}
}

// Class 3: x now leads a new direction of its own; dispatching as x must not hit the old direction's entry, while y
// still does.
func TestReviewGateSameNameDifferentDirection(t *testing.T) {
	ds, observer := reviewGate(t)
	reviewTakeover(t, observer, "x", "y", "x", "x")
	ds.save(t, `{"mode":"off","directions":{"x":"enforce"}}`)
	ds.freshDir()
	if err := reviewGateEnforce(t, ds, "x", ds.resolver()); err != nil {
		t.Fatalf("x leading a new direction fell under the old enforce entry: %v", err)
	}
	if err := reviewGateEnforce(t, ds, "y", ds.resolver()); !isEnforced(err) {
		t.Fatalf("y must stay enforced for the handed direction: %v", err)
	}
}

// A broken succession is a mapping read failure: the dispatch is refused, never evaluated under the global mode.
func TestReviewGateBrokenSuccessionRefusesDispatch(t *testing.T) {
	ds, observer := reviewGate(t)
	reviewTakeover(t, observer, "x", "y", "x")
	insertReviewSeat(t, observer, "o")
	if _, err := observer.Exec(context.Background(), `UPDATE assistant_direction_successions SET direction_id='o'`); err != nil {
		t.Fatal(err)
	}
	ds.save(t, `{"mode":"off","directions":{"x":"enforce"}}`)
	ds.freshDir()
	err := reviewGateEnforce(t, ds, "y", ds.resolver())
	if err == nil || !strings.Contains(err.Error(), "succession") {
		t.Fatalf("broken succession did not refuse dispatch: %v", err)
	}
}

// With no per-direction entries the identities are never read, so a mapping fault cannot block the global mode.
func TestReviewGateNoEntriesSkipsIdentities(t *testing.T) {
	ds, _ := reviewGate(t)
	ds.save(t, `"off"`)
	calls := 0
	resolve := func(context.Context, string) (directionid.ID, error) {
		calls++
		return zeroDirectionID(), errors.New("mapping must not be read")
	}
	if err := reviewGateEnforce(t, ds, "main", resolve); err != nil {
		t.Fatalf("global off dispatch blocked: %v", err)
	}
	if calls != 0 {
		t.Fatalf("identities read %d times without direction entries", calls)
	}
}

// Saving rewrites the caller's conversation keys to fixed ids; two keys resolving to one direction are refused.
func TestReviewGateSaveRewritesAndRejectsCollision(t *testing.T) {
	ds, observer := reviewGate(t)
	reviewTakeover(t, observer, "x", "y", "x")
	ctx := context.Background()
	ds.freshDir()
	resolve := ds.resolver()

	saved, err := manualreview.RewriteKeys(ctx, json.RawMessage(`{"mode":"off","directions":{"y":"enforce"}}`), resolve)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Directions map[string]string `json:"directions"`
	}
	if err := json.Unmarshal(saved, &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc.Directions["x"]; !ok || doc.Directions["y"] != "" {
		t.Fatalf("key y not rewritten to fixed x: %s", saved)
	}

	if _, err := manualreview.RewriteKeys(ctx, json.RawMessage(`{"mode":"off","directions":{"x":"enforce","y":"shadow"}}`), resolve); err == nil {
		t.Fatal("two keys for one direction were saved")
	}

	// A document whose keys are already fixed ids is stored byte-for-byte unchanged.
	const raw = `{"mode":"shadow","directions":{"x":"enforce"}}`
	kept, err := manualreview.RewriteKeys(ctx, json.RawMessage(raw), resolve)
	if err != nil {
		t.Fatal(err)
	}
	if string(kept) != raw {
		t.Fatalf("unchanged keys rewrote bytes: %s", kept)
	}
}
