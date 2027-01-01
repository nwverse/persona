package codexspare

import "testing"

func TestBeforeColdStartDropsRecycledAdoptedSpare(t *testing.T) {
	got, abandoned := BeforeColdStart(false, "codex", "spare-id")
	if got != "" {
		t.Fatalf("BeforeColdStart returned %q, want an empty id", got)
	}
	if abandoned != "spare-id" {
		t.Fatalf("abandoned = %v, want [spare-id]", abandoned)
	}
}

func TestBeforeColdStartKeepsResumeAndOtherAgents(t *testing.T) {
	for _, tt := range []struct {
		resume bool
		agent  string
		id     string
	}{
		{resume: true, agent: "codex", id: "spare-id"},
		{resume: false, agent: "claude", id: "spare-id"},
		{resume: false, agent: "codex", id: ""},
	} {
		got, abandoned := BeforeColdStart(tt.resume, tt.agent, tt.id)
		if got != tt.id {
			t.Fatalf("BeforeColdStart(%v, %q, %q) = %q, want %q", tt.resume, tt.agent, tt.id, got, tt.id)
		}
		if len(abandoned) != 0 {
			t.Fatalf("BeforeColdStart(%v, %q, %q) abandoned %v", tt.resume, tt.agent, tt.id, abandoned)
		}
	}
}

func TestLockForTakesTheFinalConversationLock(t *testing.T) {
	if !NeedsFinalLock("spare-id", "new-id") {
		t.Fatal("missing lock for new-id")
	}
	if NeedsFinalLock("same-id", "same-id") {
		t.Fatal("would take the same lock twice")
	}
}

// TestFreshSendAfterRecycledAdoptedSpare models the full path: the send holds
// the adopted spare's id and its lifecycle lock, the spare is recycled, the
// fresh start drops the never-run id, and the final lock names the new id.
func TestFreshSendAfterRecycledAdoptedSpare(t *testing.T) {

	const spareID = "spare-id"
	const newID = "new-id"
	lockedID := spareID

	id, abandoned := BeforeColdStart(false, "codex", spareID)
	if id != "" {
		t.Fatalf("recycled spare id survived the fresh-start guard: %q", id)
	}
	id = newID
	if abandoned != spareID {
		t.Fatalf("abandoned = %v, want %s", abandoned, spareID)
	}
	if !NeedsFinalLock(lockedID, id) {
		t.Fatalf("missing final lock for %s", id)
	}
}
