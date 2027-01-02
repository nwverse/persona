package mentions

import (
	"testing"
	"time"
)

func TestLedgerChatSnapshotExpiresAndBelongsToPair(t *testing.T) {
	state := NewLedger()
	now := time.Now()
	owner := Owner{id: "ou_me", pairedAt: now.Add(-time.Hour)}
	state.RememberChats("cli_test", owner, []Chat{
		{id: "oc_ask", name: "", ownerID: ""}, {id: "invalid", name: "", ownerID: ""},
	}, now)
	state.RememberChats("cli_test", owner, nil, now.Add(-time.Second))
	if chats := state.PriorChats("cli_test", owner, now.Add(44*time.Second)); !chats["oc_ask"] || len(chats) != 1 {
		t.Fatalf("recent snapshot = %v", chats)
	}
	if chats := state.PriorChats("cli_test", owner, now.Add(45*time.Second)); chats != nil {
		t.Fatalf("expired snapshot = %v", chats)
	}
	if chats := state.PriorChats("cli_other", owner, now); chats != nil {
		t.Fatalf("snapshot belonging to a different app = %v", chats)
	}
	if chats := state.PriorChats("cli_test", Owner{id: owner.id, pairedAt: now}, now); chats != nil {
		t.Fatalf("snapshot from a previous pairing = %v", chats)
	}
}

func TestClaimBlocksSyntheticAnchorAfterNativeOfficialEvent(t *testing.T) {
	now := time.Now()
	owner := Owner{id: "ou_me", chatID: "oc_p2p", pairedAt: now}
	key := NewKey("cli_test", owner, "oc_ask", "check", nil)

	// The official native event arrives first and is recorded by Observe.
	state := NewLedger()
	if state.Observe(key, Anchor{id: "om_native", at: now, native: true}, now) {
		t.Fatal("first observation must not be a duplicate")
	}

	// The connector then claims the same wake with a synthetic bw_ source; it must be rejected.
	synthetic := SyntheticID(key, "local-1")
	if claimed := state.Claim(key, "local-1", Anchor{id: synthetic, at: now.Add(100 * time.Millisecond)}, now); claimed {
		t.Fatal("synthetic claim after a native official event must be blocked")
	}
	if len(state.entries) != 1 {
		t.Fatalf("a rejected claim added an entry: %d", len(state.entries))
	}
}

func TestClaimAllowsSyntheticAnchorWithoutNativeEvent(t *testing.T) {
	now := time.Now()
	owner := Owner{id: "ou_me", chatID: "oc_p2p", pairedAt: now}
	key := NewKey("cli_test", owner, "oc_ask", "check", nil)
	state := NewLedger()
	synthetic := SyntheticID(key, "local-1")
	if !state.Claim(key, "local-1", Anchor{id: synthetic, at: now}, now) {
		t.Fatal("synthetic claim without a native anchor must be accepted")
	}
}
