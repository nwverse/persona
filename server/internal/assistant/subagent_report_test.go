//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
)

// A spawned subagent calling report_to_supervisor(done) while a primary agent is still active on the
// same task must be downgraded to progress so it never completes the parent task. Once no active
// primary agent remains (or when the primary agent itself reports done), done reports proceed normally.
func TestSpawnedSubagentDoneReportDowngradedWhilePrimaryActive(t *testing.T) {
	st := newFleetMem()
	e := newRouteEnv(t, st, true)
	now := time.Now().UTC()

	td := todobook.Todo{
		ID:          e.todo.ID,
		Title:       "Parent task",
		Supervision: &todobook.Supervision{Supervisor: "conv1"},
		Agents: []todobook.TodoAgent{
			{MachineID: "mac", SessionID: "worker-1", Title: "Primary"},
			{MachineID: "mac", SessionID: "sub-1", Title: "Subagent", Source: sourceSpawned, Via: "mac/worker-1"},
		},
	}

	if _, err := e.s.reportNow(context.Background(), td, "mac", "sub-1", supervisequeue.UpReportDone, "sub-part finished", nil, 0, 0, now, false); err != nil {
		t.Fatalf("reportNow for spawned subagent failed: %v", err)
	}
	if updated, ok := e.s.book().Now(e.todo.ID); ok && updated.Supervision != nil && updated.Supervision.Progress != nil && updated.Supervision.Progress.Kind == supervisequeue.UpReportDone {
		t.Fatalf("parent task progress was marked done by spawned subagent: %+v", updated.Supervision.Progress)
	}

	// Primary agent reporting done is NOT downgraded.
	if _, err := e.s.reportNow(context.Background(), td, "mac", "worker-1", supervisequeue.UpReportDone, "parent task complete", nil, 0, 0, now.Add(time.Second), false); err != nil {
		t.Fatalf("reportNow for primary agent failed: %v", err)
	}
	if updated, ok := e.s.book().Now(e.todo.ID); !ok || updated.Supervision == nil || updated.Supervision.Progress == nil || updated.Supervision.Progress.Kind != supervisequeue.UpReportDone {
		t.Fatalf("primary agent done report did not record done progress: %+v", updated.Supervision)
	}

	// If the primary agent is released, the spawned subagent's done report is not downgraded.
	releasedAt := now.Add(2 * time.Second)
	tdReleased := td
	tdReleased.Agents = []todobook.TodoAgent{
		{MachineID: "mac", SessionID: "worker-1", Title: "Primary", ReleasedAt: &releasedAt},
		{MachineID: "mac", SessionID: "sub-1", Title: "Subagent", Source: sourceSpawned, Via: "mac/worker-1"},
	}
	if _, err := e.s.reportNow(context.Background(), tdReleased, "mac", "sub-1", supervisequeue.UpReportDone, "remaining work finished", nil, 0, 0, now.Add(3*time.Second), false); err != nil {
		t.Fatalf("reportNow for solo spawned subagent failed: %v", err)
	}
	if p := todoNow(e.s, e.todo.ID).Supervision.Progress; p == nil || p.Kind != supervisequeue.UpReportDone || p.Text != "remaining work finished" {
		t.Fatalf("spawned subagent done report downgraded despite no active primary agent: %+v", p)
	}
}

func TestLastAgentPrefersPrimaryOverSpawnedSubagent(t *testing.T) {
	now := time.Now().UTC()
	if ag := todobook.LastAgent(todobook.Todo{}); ag.SessionID != "" {
		t.Fatalf("empty agents picked %+v, want zero", ag)
	}
	tdActivePrimary := todobook.Todo{
		Agents: []todobook.TodoAgent{
			{MachineID: "mac", SessionID: "worker-1", Title: "Primary"},
			{MachineID: "mac", SessionID: "sub-1", Title: "Subagent", Source: sourceSpawned, Via: "mac/worker-1"},
		},
	}
	if ag := todobook.LastAgent(tdActivePrimary); ag.SessionID != "worker-1" {
		t.Fatalf("lastAgent with active primary picked %q, want worker-1", ag.SessionID)
	}
	tdReleasedPrimary := todobook.Todo{
		Agents: []todobook.TodoAgent{
			{MachineID: "mac", SessionID: "worker-1", Title: "Primary", ReleasedAt: &now},
			{MachineID: "mac", SessionID: "sub-1", Title: "Subagent", Source: sourceSpawned, Via: "mac/worker-1"},
		},
	}
	if ag := todobook.LastAgent(tdReleasedPrimary); ag.SessionID != "worker-1" {
		t.Fatalf("lastAgent with released primary picked %q, want worker-1", ag.SessionID)
	}
	tdSubagentOnly := todobook.Todo{
		Agents: []todobook.TodoAgent{
			{MachineID: "mac", SessionID: "sub-1", Title: "Subagent", Source: sourceSpawned},
		},
	}
	if ag := todobook.LastAgent(tdSubagentOnly); ag.SessionID != "sub-1" {
		t.Fatalf("lastAgent with only spawned subagent picked %q, want sub-1", ag.SessionID)
	}
}
