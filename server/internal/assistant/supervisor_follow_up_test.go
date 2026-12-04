package assistant

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSupervisorFollowUpSurvivesUserCheckAndRestart(t *testing.T) {
	now := time.Now().UTC()
	assigned := now.Add(-20 * time.Minute)
	for _, state := range []string{"", reviewUserCheck, reviewPending} {
		t.Run(state, func(t *testing.T) {
			v := &Supervision{State: state, Supervisor: "parent", Reviews: []TaskReview{{At: assigned.Add(-time.Hour), Verdict: reviewAccepted, UserCheck: true}}}
			v.recordAssignment("box", "worker", assigned)
			todo := Todo{ID: "todo_followup", Supervision: v, Agents: []TodoAgent{{MachineID: "box", SessionID: "worker"}}}
			// Round-trip through the actual persistence adapter, with no in-memory send-wait tracker or report.
			todo.Supervision = supervisionFromRow(v.row(todo.ID))
			worker := proto.Session{MachineID: "box", SessionID: "worker", Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: assigned.Add(time.Minute), LastText: "Waiting for the supervisor to decide."}
			for _, g := range watchSignals(todo, []proto.Session{worker}, assigned.Add(15*time.Minute)) {
				if strings.HasPrefix(g.Key, "supervisor-follow-up:") {
					t.Fatalf("early wake: %+v", g)
				}
			}
			signals := watchSignals(todo, []proto.Session{worker}, now)
			if len(signals) != 1 || signals[0].Kind != sigIdle {
				t.Fatalf("missing decision wake: %+v", signals)
			}
			if supervisionTriageEligible(signals[0]) || !supervisionBatchImmediate(signals[0]) || turnSignalKind(signals[0]) {
				t.Fatal("decision backstop treated as routine or a judged turn")
			}
			if routineSupervisionSuppressed(todo, signals[0], now) {
				t.Fatal("follow-up wake muted")
			}
			if todo.Supervision.State != state {
				t.Fatal("owner verification changed")
			}
			worker.Status = proto.StatusWorking
			for _, g := range watchSignals(todo, []proto.Session{worker}, now) {
				if strings.HasPrefix(g.Key, "supervisor-follow-up:") {
					t.Fatal("woke active worker")
				}
			}
		})
	}
}

func TestSupervisorFollowUpDoesNotNagReviewedWork(t *testing.T) {
	now := time.Now().UTC()
	v := &Supervision{State: reviewUserCheck, Reviews: []TaskReview{{At: now.Add(-time.Hour), UserCheck: true}}}
	v.recordAssignment("box", "worker", now.Add(-2*time.Hour))
	todo := Todo{ID: "todo_reviewed", Supervision: v, Agents: []TodoAgent{{MachineID: "box", SessionID: "worker"}}}
	worker := proto.Session{MachineID: "box", SessionID: "worker", Status: proto.StatusDone, UpdatedAt: now.Add(-90 * time.Minute), LastText: "Waiting for supervisor"}
	if signals := watchSignals(todo, []proto.Session{worker}, now); len(signals) != 0 {
		t.Fatalf("reviewed owner wait woke: %+v", signals)
	}
}

func TestProposalAcceptanceReceiptRemindsFollowThrough(t *testing.T) {
	s, f, todo, _, _ := conclusionServiceOn(t, nil, false)
	waitsForReview(t, s, f, todo.ID, "A proposal is ready to inspect.")
	receipt := reviewTask(t, s, todo.ID, map[string]any{"verdict": "accepted", "user_check": true, "note": "Proposal reviewed", "checks": completeReviewChecks(todoNow(s, todo.ID))})
	if !strings.Contains(receipt, "落地") && !strings.Contains(receipt, "implementation child") && !strings.Contains(receipt, "実装") {
		t.Fatalf("acceptance omitted follow-through: %s", receipt)
	}
	todo = todoNow(s, todo.ID)
	if todo.Supervision.State != reviewUserCheck {
		t.Fatal("acceptance changed")
	}
	for _, language := range []string{"English", "日本語", ""} {
		if text := prompts.RenderProposalAcceptance(language); strings.TrimSpace(text) == "" {
			t.Fatal("missing proposal reminder")
		}
	}
}

func TestFreshUserCheckJudgmentStillWakesSupervisor(t *testing.T) {
	s, _, todo := acceptedForUserCheck(t)
	s.stopSuperviseTimers()
	work := time.Now().Add(time.Second)
	s.applyTaskDone(t.Context(), todo, work, true, taskDoneCheck{Verdict: verdictWaiting, Reason: "Awaiting supervisor decision"}, nil)
	if g, ok := pendingSuperviseSignal(s, todo.ID, sigIdle); !ok || routineSupervisionSuppressed(todo, g, work) {
		t.Fatalf("fresh work lost: %+v, %v", g, ok)
	}
	if cur := todoNow(s, todo.ID); cur.Supervision.State != reviewUserCheck || cur.DoneAt != nil {
		t.Fatal("fresh reply settled owner verification")
	}
}

func TestWorkerReportReceiptSurvivesManagerRestart(t *testing.T) {
	store := taskRecoveryDatabase(t)
	s, f := newQuietServiceOn(t, store)
	s.stopSuperviseTimers()
	row := proto.Session{MachineID: "box", SessionID: "worker", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app"}
	f.setSessions("box", row)
	if _, err := runJSON(t, s, "conv1", "agent_supervise", map[string]any{"machine": "box", "session_id": "worker", "done_when": []string{"Investigate"}}); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]any{"kind": "progress", "text": "Investigation ready", "report_id": "11111111-1111-4111-8111-111111111111", "reported_at": time.Now().UTC()})
	first, err := s.reportToSupervisor(t.Context(), "box", "worker", args, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// A fresh manager has no in-memory rate counter or pending reports. The database receipt still acknowledges it.
	next := newServiceOn(t, f, store)
	next.id = s.id
	next.stopSuperviseTimers()
	if err := next.ensureTodosLoaded(t.Context()); err != nil {
		t.Fatal(err)
	}
	second, err := next.reportToSupervisor(t.Context(), "box", "worker", args, time.Now().Add(time.Minute))
	if err != nil || second != first {
		t.Fatalf("replay: %q %v; want %q", second, err, first)
	}
	next.upReports.mu.Lock()
	count := len(next.upReports.seen)
	next.upReports.mu.Unlock()
	if count != 0 {
		t.Fatal("acknowledged report ran again")
	}
}

func TestAgentSendWithoutTaskWakesDuringUserCheck(t *testing.T) {
	s, f, todo := acceptedForUserCheck(t)
	s.stopSuperviseTimers()
	if err := s.linkTodoAgent(t.Context(), todo.ID, "box", "worker-follow-up", "Follow-up investigator", "/code/app", "codex"); err != nil {
		t.Fatal(err)
	}
	a := lastAgent(todoNow(s, todo.ID))
	row := agentSendWakeSession(a.SessionID, "Follow-up investigator")
	row.MachineID = a.MachineID
	f.setSessions(a.MachineID, row)
	if _, err := runJSON(t, s, "conv1", "agent_send", map[string]any{"machine": a.MachineID, "session_id": a.SessionID, "text": "Investigate this follow-up, then wait for my decision."}); err != nil {
		t.Fatal(err)
	}
	row.Status = proto.StatusDone
	row.State = proto.StateUnread
	row.Rev++
	row.UpdatedAt = time.Now().Add(time.Second)
	s.noteAgentSendReplyObserved(a.MachineID, row, row.UpdatedAt)
	wake := expectAgentSendWake(t, s, "conv1", todo.ID)
	if routineSupervisionSuppressed(todo, wake, row.UpdatedAt) {
		t.Fatal("fresh reply muted by user_check")
	}
	current := todoNow(s, todo.ID)
	if current.Supervision.State != reviewUserCheck || current.DoneAt != nil {
		t.Fatal("follow-up changed the owner acceptance")
	}
	if w := current.Supervision.ownerSessionWork(a.MachineID, a.SessionID); w == nil || w.AssignedAt.IsZero() {
		t.Fatal("follow-up assignment not persisted for restart backstop")
	}
}

func TestSupervisorWaitWithoutPriorReportOrFollowUp(t *testing.T) {
	now := time.Now().UTC()
	todo := Todo{ID: "todo_initial", Supervision: &Supervision{Supervisor: "parent"}, Agents: []TodoAgent{{MachineID: "box", SessionID: "worker", LinkedAt: now.Add(-time.Hour)}}}
	worker := proto.Session{MachineID: "box", SessionID: "worker", Status: proto.StatusDone, UpdatedAt: now.Add(-16 * time.Minute), LastText: "Awaiting your approval before changing anything."}
	signals := watchSignals(todo, []proto.Session{worker}, now)
	if len(signals) != 1 || !signals[0].supervisorFollowUp() {
		t.Fatalf("initial stopped worker lost: %+v", signals)
	}
}
