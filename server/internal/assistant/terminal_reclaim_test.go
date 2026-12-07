package assistant

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestTerminalReclaimProtectsTaskAndAttention(t *testing.T) {
	now := time.Now()
	ft, _, row := idleArchiveTestSetup(t, now, nil)
	q := assistantwire.TerminalReclaimQuery{SessionID: wireids.SessionID(row.SessionID), GraceSeconds: 600}
	row.UpdatedAt = now.Add(-time.Hour)
	ft.d.setSessions("mac", []proto.Session{row})
	allowed := func() bool {
		raw, err := json.Marshal(q)
		if err != nil {
			t.Fatal(err)
		}
		out, handled, err := ft.s.NodeRequest(t.Context(), "mac", assistantwire.NodeTerminalReclaim, raw)
		reply, ok := out.(assistantwire.TerminalReclaimReply)
		if err != nil || !handled || !ok {
			t.Fatalf("reclaim request: handled=%v, reply=%v, err=%v", handled, out, err)
		}
		return reply.Allowed
	}
	if !allowed() {
		t.Fatal("old session without a task or pending interaction must be eligible")
	}
	row.State = proto.StateNeedsYou
	ft.d.setSessions("mac", []proto.Session{row})
	if allowed() {
		t.Fatal("needs-you session was eligible")
	}
	row.State = proto.StateWorking
	ft.d.setSessions("mac", []proto.Session{row})
	if allowed() {
		t.Fatal("working session was eligible")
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

func TestTerminalReclaimKeepsAgentAwaitingOwnerVerification(t *testing.T) {
	s, _, task := acceptedForUserCheck(t)
	if task.Supervision.state(task) != reviewUserCheck || len(task.Agents) == 0 {
		t.Fatal("fixture must be awaiting owner verification with a linked agent")
	}
	agent := task.Agents[0]
	q := assistantwire.TerminalReclaimQuery{SessionID: wireids.SessionID(agent.SessionID), GraceSeconds: 600}
	if s.terminalReclaimAllowed(t.Context(), agent.MachineID, q, time.Now().Add(time.Hour)) {
		t.Fatal("agent awaiting owner verification must stay past the grace period")
	}
}

func TestTerminalReclaimAfterOrdinaryArchive(t *testing.T) {
	ft, row := closeTestService(t, func(s *proto.Session) {
		s.UpdatedAt = time.Now().Add(-time.Hour)
	})
	q := assistantwire.TerminalReclaimQuery{SessionID: wireids.SessionID(row.SessionID), GraceSeconds: 600}
	ctx := t.Context()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/mac/"+row.SessionID+"/archive", nil).WithContext(ctx)
	req.Header.Set(RoleHeader, roleFull)
	res := httptest.NewRecorder()
	ft.s.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("archive failed: %d %s", res.Code, res.Body)
	}
	archived, found, err := ft.s.archivedRow(ctx, "mac", row.SessionID)
	if err != nil || !found || !archived.Archived || archived.ArchiveChangedAt == nil {
		t.Fatalf("archive did not record its time: %v", err)
	}
	if ft.s.terminalReclaimAllowed(ctx, "mac", q, archived.ArchiveChangedAt.Add(time.Minute)) {
		t.Fatal("recently archived session was eligible")
	}
	if !ft.s.terminalReclaimAllowed(ctx, "mac", q, archived.ArchiveChangedAt.Add(time.Hour)) {
		t.Fatal("archived session past the grace period must be eligible")
	}
}

func TestTerminalReclaimAfterTaskCancellation(t *testing.T) {
	ft, row := closeTestService(t, func(s *proto.Session) {
		s.UpdatedAt = time.Now().Add(-time.Hour)
	})
	s, ctx := ft.s, t.Context()
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
	task, err := s.createTodo(ctx, "Disposable task", "Check the result", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.linkTodoAgent(ctx, task.ID, "mac", row.SessionID, row.Title, "/code", "claude"); err != nil {
		t.Fatal(err)
	}
	if _, err := runJSON(t, s, "conv1", "task_review", map[string]any{
		"todo_id": task.ID, "verdict": "cancelled", "note": "No longer needed",
	}); err != nil {
		t.Fatal(err)
	}
	done := todoNow(s, task.ID).DoneAt
	if done == nil {
		t.Fatal("cancellation did not close the task")
	}
	q := assistantwire.TerminalReclaimQuery{SessionID: wireids.SessionID(row.SessionID), GraceSeconds: 600}
	if s.terminalReclaimAllowed(ctx, "mac", q, done.Add(time.Minute)) {
		t.Fatal("recently cancelled task's session was eligible")
	}
	if !s.terminalReclaimAllowed(ctx, "mac", q, done.Add(time.Hour)) {
		t.Fatal("session from a cancelled task past the grace period must be eligible")
	}
}
