package integration_test

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autopull"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
)

// fixedKey resolves a wire conversation id to its stored direction key through the real seat directory.
func fixedKey(t *testing.T, dir supervisionstore.Directory, id string) string {
	t.Helper()
	ids, err := dir.Identities(context.Background(), []string{id})
	if err != nil {
		t.Fatal(err)
	}
	return ids.Of(id).Wire()
}

func TestAutopullReplenishKeyStableAcrossTakeover(t *testing.T) {
	store, observer, _ := postgres(t)
	now := time.Now().UTC()
	logf := func(string, ...any) {}
	ctx := context.Background()

	ensureSeat(t, observer, "x")
	dir := supervisionstore.Open(store.DB, "main-1", "", nil)
	keyX := fixedKey(t, dir, "x")
	if keyX != "x" {
		t.Fatalf("before handoff key = %q, want x", keyX)
	}
	var book autopull.Book
	book.RecordReplenishWake(ctx, store, logf, keyX, now)
	if got := book.ReplenishLastWake(keyX); got.Before(now.Add(-time.Second)) {
		t.Fatalf("last wake not recorded: %v", got)
	}

	// x hands the direction to y and simultaneously begins a new direction of its own.
	handOverExisting(t, observer, "x", "y", "x", "x")
	dir = supervisionstore.Open(store.DB, "main-1", "", nil)
	keyY := fixedKey(t, dir, "y")
	if keyY != keyX {
		t.Fatalf("y key %q != fixed %q", keyY, keyX)
	}

	// The persisted state reloads under the same fixed key for the new lead.
	var restarted autopull.Book
	if !restarted.EnsureReplenishLoaded(ctx, store, logf) {
		t.Fatal("replenish state did not load")
	}
	if got := restarted.ReplenishLastWake(keyY); got.Before(now.Add(-time.Second)) {
		t.Fatalf("takeover lost replenish wake under %q: %v", keyY, got)
	}

	// x's new direction is a different key and its wake does not leak into y's bucket.
	newX := fixedKey(t, dir, "x")
	if newX == keyX || newX == "" {
		t.Fatalf("x's new direction key = %q, want a distinct id", newX)
	}
	book.RecordReplenishWake(ctx, store, logf, newX, now.Add(time.Minute))
	if got := book.ReplenishLastWake(keyX); got.After(now.Add(time.Second)) {
		t.Fatalf("new-direction wake leaked into the old bucket: %v", got)
	}
}
