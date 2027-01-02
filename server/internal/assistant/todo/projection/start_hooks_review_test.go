package projection

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A start in flight that waits for its owner to review Codex's hooks says so on its starting line, and the wait counts
// from the review card; every projection path agrees, and without the card the line stays as it was.
func TestStartWaitingForHooksReviewSaysSo(t *testing.T) {
	now := time.Date(2026, 12, 27, 19, 0, 0, 0, time.UTC)
	updated, asked := now.Add(-4*time.Minute), now.Add(-3*time.Minute)
	base := Facts{ID: "todo_hooks", Title: "Slow launch", CreatedAt: updated, UpdatedAt: updated, StartInFlight: true, StartHooksReviewAt: asked}
	for name, canonical := range map[string]*assistantwire.TodoDisplayState{
		"legacy": nil,
		"queued": {Lifecycle: "open", ExecutionState: "queued", Section: "todo"},
		"idle":   {Lifecycle: "open", ExecutionState: "idle", Section: "todo"},
	} {
		t.Run(name, func(t *testing.T) {
			f := base
			f.Canonical = canonical
			v := View(f, now)
			if v.Phase != assistantwire.TodoPhaseWorking || v.Reason != assistantwire.TodoReasonStarting || v.Line == nil ||
				!v.Line.HasKey(assistantwire.TodoLineKeyStarting) || v.Line.Args["on"] != proto.StartReasonHooksReview || !v.Since.Equal(asked) {
				t.Fatalf("view = %+v line=%+v, want starting on hooks_review since the card", v, v.Line)
			}
			f.StartHooksReviewAt = time.Time{}
			if v := View(f, now); v.Line == nil || v.Line.Args["on"] != "" || !v.Since.Equal(updated) {
				t.Fatalf("plain start view = %+v line=%+v", v, v.Line)
			}
		})
	}
}
