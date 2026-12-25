package sessionexec

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
)

// A search scoped to one session reads only that session, however many newer ones also match, and asks for the
// larger hit cap search in chat lists.
func TestScanScopedToOneSession(t *testing.T) {
	now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	src := &rapidSearchSource{
		cands: []SearchCandidate{
			{ID: "newer", Harness: "claude", Mtime: now},
			{ID: "wanted", Harness: "claude", Mtime: now.Add(-time.Hour)},
			{ID: "older", Harness: "codex", Mtime: now.Add(-2 * time.Hour)},
		},
		hitByID: map[string]int{"newer": 10, "wanted": 10, "older": 10},
	}
	p := devicewire.SessionsSearchParams{Query: "w", SessionID: "wanted"}
	reply := Scan(context.Background(), src, []string{"w"}, p, 1)
	if len(reply.Sessions) != 1 || reply.Sessions[0].SessionID != "wanted" {
		t.Fatalf("scoped scan answered %+v, want only the session asked for", reply.Sessions)
	}
	if !reply.Scoped || len(reply.Uncovered) != 0 {
		t.Fatalf("scoped scan: scoped=%v uncovered=%v", reply.Scoped, reply.Uncovered)
	}
	if got := MaxHitsFor(p); got != SearchMaxHitsScoped {
		t.Fatalf("scoped hit cap = %d, want %d", got, SearchMaxHitsScoped)
	}
	if got := MaxHitsFor(devicewire.SessionsSearchParams{Query: "w"}); got != SearchMaxHitsPerSession {
		t.Fatalf("cross-session hit cap = %d, want %d", got, SearchMaxHitsPerSession)
	}
	if none := Scan(context.Background(), src, []string{"w"}, devicewire.SessionsSearchParams{Query: "w", SessionID: "absent"}, 5); len(none.Sessions) != 0 || none.Uncovered["session"] != 1 {
		t.Fatalf("a session this node does not have answered %+v", none.Sessions)
	}
}
