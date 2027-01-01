package codexspare

import (
	"reflect"
	"testing"
)

type fakePort struct {
	abandoned []string
}

func (f *fakePort) AbandonFreshStart(id string) { f.abandoned = append(f.abandoned, id) }

func TestBeforeColdStartDropsRecycledAdoptedSpare(t *testing.T) {
	f := &fakePort{}
	if got := BeforeColdStart(f, false, "codex", "spare-id"); got != "" {
		t.Fatalf("BeforeColdStart returned %q, want an empty id", got)
	}
	if !reflect.DeepEqual(f.abandoned, []string{"spare-id"}) {
		t.Fatalf("abandoned = %v, want [spare-id]", f.abandoned)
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
		f := &fakePort{}
		if got := BeforeColdStart(f, tt.resume, tt.agent, tt.id); got != tt.id {
			t.Fatalf("BeforeColdStart(%v, %q, %q) = %q, want %q", tt.resume, tt.agent, tt.id, got, tt.id)
		}
		if len(f.abandoned) != 0 {
			t.Fatalf("BeforeColdStart(%v, %q, %q) abandoned %v", tt.resume, tt.agent, tt.id, f.abandoned)
		}
	}
}

func TestFinalLockTargetIdentifiesMovedConversation(t *testing.T) {
	if target, ok := FinalLockTarget("spare-id", "new-id"); !ok || target != "new-id" {
		t.Fatalf("FinalLockTarget(spare-id, new-id) = (%q, %v), want (\"new-id\", true)", target, ok)
	}

	if target, ok := FinalLockTarget("same-id", "same-id"); ok || target != "" {
		t.Fatalf("FinalLockTarget(same-id, same-id) = (%q, %v), want (\"\", false)", target, ok)
	}
}

// TestFreshSendAfterRecycledAdoptedSpare models the full path: the send holds
// the adopted spare's id and its lifecycle lock, the spare is recycled, the
// fresh start drops the never-run id, and FinalLockTarget names the new id for
// the lock owner to acquire.
func TestFreshSendAfterRecycledAdoptedSpare(t *testing.T) {
	f := &fakePort{}
	const spareID = "spare-id"
	const newID = "new-id"
	lockedID := spareID

	id := BeforeColdStart(f, false, "codex", spareID)
	if id != "" {
		t.Fatalf("recycled spare id survived the fresh-start guard: %q", id)
	}
	id = newID
	target, ok := FinalLockTarget(lockedID, id)

	if !reflect.DeepEqual(f.abandoned, []string{spareID}) {
		t.Fatalf("abandoned = %v, want [%s]", f.abandoned, spareID)
	}
	if !ok || target != newID {
		t.Fatalf("FinalLockTarget(%q, %q) = (%q, %v), want (%q, true)", lockedID, id, target, ok, newID)
	}
}
