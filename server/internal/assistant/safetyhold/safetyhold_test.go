package safetyhold

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/proto"
)

type stubHost struct {
	tracker   supervisequeue.SafetyHoldTracker
	sessions  map[string]proto.Session
	assistant map[string]bool
	waiting   map[string]int
	noticed   map[string]bool
	pushes    []string
	escalated []string
	recovered []string
	published int
	wakeCount int
}

func (h *stubHost) Tracker() *supervisequeue.SafetyHoldTracker { return &h.tracker }
func (h *stubHost) IsAssistantRow(_ string, c proto.Session) bool {
	return c.Assistant || h.assistant[c.SessionID]
}
func (h *stubHost) RawSession(_ context.Context, _, id string) (proto.Session, bool) {
	s, ok := h.sessions[id]
	return s, ok
}
func (h *stubHost) MainAndBackground(context.Context) (string, string) { return "main", "bg" }
func (h *stubHost) WaitingCount(_ context.Context, id string) int      { return h.waiting[id] }
func (h *stubHost) RecordNotice(_ context.Context, to, code string) bool {
	if h.noticed == nil {
		h.noticed = map[string]bool{}
	}
	key := to + ":" + code
	if h.noticed[key] {
		return false
	}
	h.noticed[key] = true
	return true
}
func (h *stubHost) PushHeldNotice(_ context.Context, _, to string, _ proto.Session, _ bool) {
	h.pushes = append(h.pushes, to)
}
func (h *stubHost) OnObserved(_ context.Context, _ string, entered, left bool, recoveredIDs, escalateIDs []string) {
	h.recovered = append(h.recovered, recoveredIDs...)
	h.escalated = append(h.escalated, escalateIDs...)
	if entered || left {
		h.published++
	}
}
func (h *stubHost) WakeAfterRelease(context.Context, string, string, bool) { h.wakeCount++ }

func TestSafetyHoldGateSkipsOrdinaryAgentsAndHoldsAssistantRows(t *testing.T) {
	const refusal = "The model's safeguards flagged this request."
	h := &stubHost{
		sessions: map[string]proto.Session{
			"agent-1": {SessionID: "agent-1", Status: proto.StatusDone, TurnError: refusal, Cwd: "/work/repo"},
			"asst-1":  {SessionID: "asst-1", Status: proto.StatusDone, TurnError: refusal, Cwd: "/home/u/.persona/assistant"},
		},
		assistant: map[string]bool{"asst-1": true},
	}
	c := New(h)
	ctx := context.Background()

	// Ordinary coding Agent is never held.
	if blocked, claimed := c.Gate(ctx, "mac", "agent-1", nil); blocked || claimed {
		t.Fatalf("ordinary Agent must not be held: blocked=%v claimed=%v", blocked, claimed)
	}
	if c.HeldRow(ctx, "mac", h.sessions["agent-1"], true) {
		t.Fatal("HeldRow must return false for ordinary Agent")
	}
	if len(h.pushes) != 0 {
		t.Fatalf("ordinary Agent must not notify owner, got %v", h.pushes)
	}

	// Assistant conversation (raw node row with Assistant=false) is held and notifies once.
	if blocked, claimed := c.Gate(ctx, "mac", "asst-1", nil); !blocked || claimed {
		t.Fatalf("assistant row must be held: blocked=%v claimed=%v", blocked, claimed)
	}
	if blocked, _ := c.Gate(supervisequeue.WithOwnerSafetyBypass(ctx), "mac", "asst-1", nil); blocked {
		t.Fatal("owner bypass must pass the gate")
	}
	if len(h.pushes) != 1 || h.pushes[0] != "asst-1" {
		t.Fatalf("expected 1 push for asst-1, got %v", h.pushes)
	}
}

func TestApprovalOwnerAnsweredClassification(t *testing.T) {
	for status, want := range map[string]bool{
		"approved":  true,
		"denied":    true,
		"resolved":  true,
		"answered":  true,
		"covered":   true,
		"expired":   false,
		"cancelled": false,
		"failed":    false,
		"consumed":  false,
		"":          false,
	} {
		if got := ApprovalOwnerAnswered(status); got != want {
			t.Errorf("ApprovalOwnerAnswered(%q) = %v, want %v", status, got, want)
		}
	}
}

func TestCollectAndDropCarriedQueueTail(t *testing.T) {
	type msg struct {
		id    string
		owner bool
	}
	q := []msg{{id: "head"}, {id: "a1"}, {id: "own", owner: true}, {id: "a2"}}
	carried := CollectCarryQueued(q, 0, 20, func(m msg) bool { return !m.owner })
	if len(carried) != 2 || carried[0].id != "a1" || carried[1].id != "a2" {
		t.Fatalf("carried = %+v, want [a1 a2]", carried)
	}
	rest, changed := DropCarriedQueueTail(q, carried, func(a, b msg) bool { return a == b })
	if !changed || len(rest) != 2 || rest[0].id != "head" || rest[1].id != "own" {
		t.Fatalf("DropCarriedQueueTail = (%+v, %v), want ([head own], true)", rest, changed)
	}
}
