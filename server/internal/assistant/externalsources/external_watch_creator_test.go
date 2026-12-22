package externalsources

import (
	"testing"
)

// Creating a watch records the creator's non-owner/visitor role on the rule, server-derived from the calling
// conversation rather than the client arguments. The stored input is what the store persists and the wake replays.
func TestWatchSourceCreateRecordsCreatorRole(t *testing.T) {
	args := `{"action":"create","external_ref":{"provider":"lark","container":{"kind":"chat","id":"oc_group"}},"on_match":"wake","new_conversation":true,"user_requested":true}`

	t.Run("visitor tree", func(t *testing.T) {
		store := newWatchFakeStore()
		h := newWatchHost(t, store)
		h.fleetOK = true
		h.creatorVisitor = true
		h.creatorDM = "visitor-full-session"

		res := runWatchTool(t, h, args)
		if res.IsError {
			t.Fatalf("create failed: %+v", res)
		}
		if len(store.created) != 1 {
			t.Fatalf("created %d rules, want 1", len(store.created))
		}
		got := store.created[0]
		if !got.CreatorVisitor || got.CreatorDMVisitor != "visitor-full-session" {
			t.Fatalf("stored creator mark = (%v, %q), want (true, visitor-full-session)", got.CreatorVisitor, got.CreatorDMVisitor)
		}
	})

	t.Run("owner", func(t *testing.T) {
		store := newWatchFakeStore()
		h := newWatchHost(t, store)
		h.fleetOK = true // CreatorRole defaults to the owner zero pair.

		res := runWatchTool(t, h, args)
		if res.IsError {
			t.Fatalf("create failed: %+v", res)
		}
		if len(store.created) != 1 {
			t.Fatalf("created %d rules, want 1", len(store.created))
		}
		got := store.created[0]
		if got.CreatorVisitor || got.CreatorDMVisitor != "" {
			t.Fatalf("owner stored creator mark = (%v, %q), want zero", got.CreatorVisitor, got.CreatorDMVisitor)
		}
	})
}
