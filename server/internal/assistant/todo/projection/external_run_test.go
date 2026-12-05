package projection

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestExternalRunProjection(t *testing.T) {
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		status  assistantwire.TodoExternalRunStatus
		todosV2 bool
		phase   assistantwire.TodoPhase
		section assistantwire.TodoListSection
	}{
		{"running", assistantwire.TodoExternalRunStatusRunning, true, assistantwire.TodoPhaseWorking, assistantwire.TodoListSectionWorking},
		{"waiting", assistantwire.TodoExternalRunStatusWaiting, true, assistantwire.TodoPhaseNeedsYou, assistantwire.TodoListSectionNeedsYou},
		{"done", assistantwire.TodoExternalRunStatusDone, true, assistantwire.TodoPhaseReady, assistantwire.TodoListSectionJustFinished},
		{"failed", assistantwire.TodoExternalRunStatusFailed, true, assistantwire.TodoPhaseTodo, assistantwire.TodoListSectionTodo},
		{"cancelled", assistantwire.TodoExternalRunStatusCancelled, true, assistantwire.TodoPhaseTodo, assistantwire.TodoListSectionTodo},
		{"feature off", assistantwire.TodoExternalRunStatusRunning, false, assistantwire.TodoPhaseTodo, assistantwire.TodoListSectionTodo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := Facts{
				ID: "todo_external", Title: "Release", CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour),
				TodosV2: tc.todosV2,
				ExternalRun: &assistantwire.TodoExternalRun{
					Source: "workflow", RunID: "run-1", Status: tc.status, Summary: "Checks", UpdatedAt: now.Add(-time.Minute),
				},
			}
			got := View(f, now)
			if got.Phase != tc.phase || got.Section != tc.section {
				t.Fatalf("view = %+v, want phase=%s section=%s", got, tc.phase, tc.section)
			}
		})
	}
}

// externalLine checks a row's line key and its arguments exactly.
func externalLine(t *testing.T, name string, got *assistantwire.TodoLine, key assistantwire.TodoLineKey, args map[string]string) {
	t.Helper()
	if got == nil || got.Key != string(key) || len(got.Args) != len(args) {
		t.Fatalf("%s: line = %+v, want %s %v", name, got, key, args)
	}
	for k, v := range args {
		if got.Args[k] != v {
			t.Fatalf("%s: line = %+v, want %s %v", name, got, key, args)
		}
	}
}

func TestExternalRunWaitingAndEndLines(t *testing.T) {
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	updated := now.Add(-time.Minute)
	canonicalIdle := func() *assistantwire.TodoDisplayState {
		return &assistantwire.TodoDisplayState{Section: "todo", Lifecycle: "open", ExecutionState: "idle"}
	}
	for _, tc := range []struct {
		name    string
		status  assistantwire.TodoExternalRunStatus
		summary string
		reason  assistantwire.TodoReason
		key     assistantwire.TodoLineKey
		args    map[string]string
	}{
		{"waiting with summary", assistantwire.TodoExternalRunStatusWaiting, "Approve the file write?", assistantwire.TodoReasonAgentAsks,
			assistantwire.TodoLineKeyAgentAsks, map[string]string{"run": "muse", "text": "Approve the file write?"}},
		{"waiting without summary", assistantwire.TodoExternalRunStatusWaiting, "", assistantwire.TodoReasonAgentAsks,
			assistantwire.TodoLineKeyAgentAsks, map[string]string{"run": "muse", "text": "waiting"}},
		{"running unchanged", assistantwire.TodoExternalRunStatusRunning, "Writing tests", assistantwire.TodoReasonAgentRunning,
			assistantwire.TodoLineKeyWorking, map[string]string{"run": "muse", "text": "Writing tests"}},
		{"failed with reason", assistantwire.TodoExternalRunStatusFailed, "额度用尽", assistantwire.TodoReasonRest,
			assistantwire.TodoLineKeyFinished, map[string]string{"run": "muse", "reason": "额度用尽"}},
		{"cancelled with reason", assistantwire.TodoExternalRunStatusCancelled, "电脑离线", assistantwire.TodoReasonRest,
			assistantwire.TodoLineKeyFinished, map[string]string{"run": "muse", "reason": "电脑离线"}},
		{"failed without reason", assistantwire.TodoExternalRunStatusFailed, "", assistantwire.TodoReasonRest,
			assistantwire.TodoLineKeyFinished, map[string]string{"run": "muse"}},
	} {
		for _, canonical := range []bool{false, true} {
			name := tc.name + " legacy"
			f := Facts{
				ID: "todo_external", Title: "Ensemble", CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour), TodosV2: true,
				ExternalRun: &assistantwire.TodoExternalRun{Source: "muse", RunID: "run-1", Status: tc.status, Summary: tc.summary, UpdatedAt: updated},
			}
			if canonical {
				name = tc.name + " canonical"
				f.Canonical = canonicalIdle()
			}
			got := View(f, now)
			if got.Reason != tc.reason {
				t.Fatalf("%s: reason = %q, want %q (view %+v)", name, got.Reason, tc.reason, got)
			}
			if tc.status == assistantwire.TodoExternalRunStatusWaiting {
				if got.Phase != assistantwire.TodoPhaseNeedsYou || got.Section != assistantwire.TodoListSectionNeedsYou || len(got.Asks) != 0 {
					t.Fatalf("%s: view = %+v, want needs_you with no asks", name, got)
				}
			}
			externalLine(t, name, got.Line, tc.key, tc.args)
			if !got.Since.Equal(updated) {
				t.Fatalf("%s: since = %v, want %v", name, got.Since, updated)
			}
		}
	}
}

// A waiting external run only reads for an open, idle local axis: a local run or a close keeps its canonical section.
func TestExternalRunWaitingKeepsCanonicalLocalState(t *testing.T) {
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	f := Facts{
		ID: "todo_external", Title: "Ensemble", CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour), TodosV2: true,
		Canonical:   &assistantwire.TodoDisplayState{Section: "working", Lifecycle: "open", ExecutionState: "running"},
		ExternalRun: &assistantwire.TodoExternalRun{Source: "muse", RunID: "run-1", Status: assistantwire.TodoExternalRunStatusWaiting, UpdatedAt: now},
	}
	if got := View(f, now); got.Section != assistantwire.TodoListSectionWorking {
		t.Fatalf("running local axis: view = %+v, want working", got)
	}
}
