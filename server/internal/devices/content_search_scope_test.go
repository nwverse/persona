package devices

import (
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
)

// A node from before session_id answers a scoped search with every session it found: only the one asked for is
// kept, and its cross-session "more" is dropped. An unscoped reply passes through untouched.
func TestContentSearchScopedKeepsOnlyTheSessionAskedFor(t *testing.T) {
	reply := devicewire.SessionsSearchReply{Backend: "scan", More: true, Sessions: []devicewire.SearchSession{
		{SessionID: "other", Hits: []devicewire.SearchHit{{Snippet: "x"}}},
		{SessionID: "wanted", Hits: []devicewire.SearchHit{{ItemID: "line1#0", Seq: 1, Snippet: "y"}}},
	}}
	got := contentSearchScoped(reply, "wanted")
	if len(got.Sessions) != 1 || got.Sessions[0].SessionID != "wanted" || got.More || !got.Partial {
		t.Fatalf("scoped reply = %+v", got)
	}
	if len(reply.Sessions) != 2 {
		t.Fatalf("the node's own reply was changed: %+v", reply.Sessions)
	}
	reply.Scoped = true
	if honored := contentSearchScoped(reply, "wanted"); honored.Partial {
		t.Fatalf("a node that honored the scope was marked partial: %+v", honored)
	}
	reply.Scoped = false
	if same := contentSearchScoped(reply, ""); len(same.Sessions) != 2 || !same.More {
		t.Fatalf("unscoped reply = %+v", same)
	}
}
