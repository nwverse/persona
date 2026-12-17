package ownership

import (
	"context"
	"testing"
)

// The mark is set only for a conversation that is not the owner's, and only the tools that read it are marked.
func TestMark(t *testing.T) {
	ctx := context.Background()
	if NotOwner(ctx) || NotOwner(With(ctx, false)) || !NotOwner(With(ctx, true)) {
		t.Fatal("With does not set the mark as asked")
	}
	for _, tool := range []string{"kb_update", "conversation_new", "schedule_routine", "schedule_followup"} {
		if !Marks(tool) {
			t.Errorf("%s is not marked", tool)
		}
	}
	if Marks("kb_get") || Marks("") {
		t.Error("a tool that does not read the mark is marked")
	}
}
