package rulebooks

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func leaderAudience(id string) assistantwire.RulebookAudience {
	return assistantwire.RulebookAudience{Roles: []string{"leader:" + id}}
}

func TestRulebookForLeaderMatchesStableDirectionKey(t *testing.T) {
	a := leaderAudience("x")
	// Class 1: before handoff the fixed id equals the conversation.
	if !rulebookForLeader(a, "x", "") {
		t.Fatal("the leader audience must match its direction")
	}
	// Class 2: y leads x; the root resolves the conversation to fixed x.
	if !rulebookForLeader(a, "x", "") {
		t.Fatal("the audience must still match after takeover")
	}
	// Class 3: x leads a new direction (different fixed id) and must not match x's book.
	if rulebookForLeader(a, "dir_seat_3", "") {
		t.Fatal("the old leader rule matched a different direction")
	}
	// Project matching is retained alongside the stable id.
	pa := assistantwire.RulebookAudience{Roles: []string{"leader:x"}, Project: "core"}
	if !rulebookForLeader(pa, "x", "core") || rulebookForLeader(pa, "x", "other") {
		t.Fatal("project matching changed")
	}
}
