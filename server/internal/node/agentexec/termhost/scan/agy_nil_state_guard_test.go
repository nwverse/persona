package scan

import "testing"

// A zero Node has no state store: mirror/resumeState must answer "no row", not panic on nil *record.Store (follow-up #35969; Refs #33387).
func TestNoteAgyConversationModeNilStateGuard(t *testing.T) {
	// The root fixture was a zero Node whose state store is nil; pass the same nil store to the owner rule.
	NoteAgyConversationMode(nil, "pane-1", "conv-1", "plan")
	if _, ok := ResumeState(nil, "pane-1"); ok {
		t.Fatal("resumeState on a Node without a state store must return ok=false")
	}
}
