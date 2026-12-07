package assistant

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTerminalReclaimProtectsTaskAndAttention(t *testing.T) {
	now := time.Now()
	ft, _, row := idleArchiveTestSetup(t, now, nil)
	q := assistantwire.TerminalReclaimQuery{SessionID: row.SessionID, GraceSeconds: 600}
	row.UpdatedAt = now.Add(-time.Hour)
	ft.d.setSessions("mac", []proto.Session{row})
	allowed := func() bool {
		return ft.s.terminalReclaimAllowed(t.Context(), "mac", q, now)
	}
	if !allowed() {
		t.Fatal("old session without a task or pending interaction must be eligible")
	}
	row.State = proto.StateNeedsYou
	ft.d.setSessions("mac", []proto.Session{row})
	if allowed() {
		t.Fatal("needs-you session was eligible")
	}
	row.State = proto.StateUnknown
	ft.d.setSessions("mac", []proto.Session{row})
	task := &Todo{ID: "review", Agents: []TodoAgent{{MachineID: "mac", SessionID: row.SessionID}}}
	ft.s.todos.todos = map[string]*Todo{task.ID: task}
	if allowed() {
		t.Fatal("session linked to an open task was eligible")
	}
	task.DoneAt = &now
	if allowed() {
		t.Fatal("recently completed task's session was eligible")
	}
	old := now.Add(-time.Hour)
	task.DoneAt = &old
	if !allowed() {
		t.Fatal("session from a completed task past the grace period must be eligible")
	}
}

func TestTerminalReclaimAfterOrdinaryArchive(t *testing.T) {
	ft, row := closeTestService(t, func(s *proto.Session) {
		s.UpdatedAt = time.Now().Add(-time.Hour)
	})
	q := assistantwire.TerminalReclaimQuery{SessionID: row.SessionID, GraceSeconds: 600}
	ctx := t.Context()
	archived, err := ft.s.setAgentArchive(ctx, "mac", row.SessionID, true)
	if err != nil || archived.ArchiveChangedAt == nil {
		t.Fatalf("archive did not record its time: %v", err)
	}
	if ft.s.terminalReclaimAllowed(ctx, "mac", q, archived.ArchiveChangedAt.Add(time.Minute)) {
		t.Fatal("recently archived session was eligible")
	}
	if !ft.s.terminalReclaimAllowed(ctx, "mac", q, archived.ArchiveChangedAt.Add(time.Hour)) {
		t.Fatal("archived session past the grace period must be eligible")
	}
}
