package book

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
)

type terminalPlanFake struct {
	task         TerminalPlanTask
	consumed     bool
	consumeCount int
}

func (p *terminalPlanFake) editPlan(_ context.Context, _ string, _ int, authorize func(TerminalPlanTask) bool) error {
	if authorize(p.task) {
		p.consumed = true
		p.consumeCount++
	}
	return nil
}

func terminalBook() (*Book, time.Time) {
	acceptedAt := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	key := [2]string{"box", "s1"}
	b := New(Config{})
	b.rows = map[string]*Todo{
		"t": {
			ID:        "t",
			DoneAt:    &acceptedAt,
			DoneBy:    db.DoneByReview,
			UpdatedAt: acceptedAt,
			Agents: []TodoAgent{{
				MachineID: "box", SessionID: "s1", LinkedAt: acceptedAt.Add(-time.Hour),
			}},
		},
	}
	b.activeBySession = map[[2]string]string{}
	_ = key
	return b, acceptedAt
}

func terminalRequest(acceptedAt time.Time, plan *terminalPlanFake) TerminalAuthorizeRequest {
	return TerminalAuthorizeRequest{
		machine: "box",
		close: devicewire.TaskTerminalCloseRequest{
			TodoID:     "t",
			AcceptedAt: acceptedAt,
			Terminal:   devicewire.TaskTerminal{SessionID: "s1", PaneID: "pane1"},
		},
		planID:   "plan1",
		index:    0,
		editPlan: plan.editPlan,
		activityReason: func(string, string, time.Time) string {
			return ""
		},
	}
}

func TestTerminalRetriesAgainstCurrentLinks(t *testing.T) {
	b, acceptedAt := terminalBook()
	terminal := devicewire.TaskTerminal{SessionID: "s1", PaneID: "pane1"}
	correctTask := func(authorized bool) TerminalPlanTask {
		return TerminalPlanTask{
			id:               "t",
			closeTabOnAccept: true,
			cleanup:          devicewire.TaskTerminalPending,
			target:           TerminalTarget{machine: "box", terminal: terminal},
			authorized:       authorized,
		}
	}

	firstPlan := &terminalPlanFake{task: correctTask(false)}
	firstPlan.task.id = "other" // The first plan comparison misses.
	if b.AuthorizeTerminal(context.Background(), terminalRequest(acceptedAt, firstPlan)) {
		t.Fatal("mismatched plan task was authorized")
	}
	if firstPlan.consumeCount != 0 {
		t.Fatalf("mismatched plan consumed authorization %d times", firstPlan.consumeCount)
	}

	// The session takes another to-do before the retry compares the plan again.
	b.mu.Lock()
	b.activeBySession[[2]string{"box", "s1"}] = "other"
	b.mu.Unlock()

	secondPlan := &terminalPlanFake{task: correctTask(false)}
	if b.AuthorizeTerminal(context.Background(), terminalRequest(acceptedAt, secondPlan)) {
		t.Fatal("retried plan was authorized after the active link changed")
	}
	if secondPlan.consumeCount != 0 || secondPlan.consumed {
		t.Fatalf("changed link consumed authorization: count=%d consumed=%v", secondPlan.consumeCount, secondPlan.consumed)
	}

	// Control: the same target and unchanged acceptance consume exactly once.
	control, controlAcceptedAt := terminalBook()
	controlPlan := &terminalPlanFake{task: correctTask(false)}
	if !control.AuthorizeTerminal(context.Background(), terminalRequest(controlAcceptedAt, controlPlan)) {
		t.Fatal("unchanged accepted terminal was not authorized")
	}
	if controlPlan.consumeCount != 1 || !controlPlan.consumed {
		t.Fatalf("control consumption count=%d consumed=%v, want one", controlPlan.consumeCount, controlPlan.consumed)
	}
}
