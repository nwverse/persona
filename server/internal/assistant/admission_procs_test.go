//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// admissionFleetRows builds session snapshot rows of the given statuses for one machine.
func admissionFleetRows(statuses ...string) []proto.Session {
	rows := make([]proto.Session, 0, len(statuses))
	for i, st := range statuses {
		rows = append(rows, proto.Session{SessionID: "fs" + string(rune('a'+i)), Status: st})
	}
	return rows
}

// A machine whose OS process count is at the cap admits a new start when the fleet snapshot shows those sessions idle:
// idle, done, blocked and offline sessions keep their processes but run no turn, so only working sessions occupy slots.
func TestAdmissionProcsIdleProcessesDoNotFillSlots(t *testing.T) {
	s, _, d := admissionHub(t)
	healthyIdle(d)
	d.machines["busy"] = admissionMachine(8)
	// Load and memory healthy, but 20 claude processes already run (the default cap).
	d.samples["busy"] = admissionSample(1.0, 16*1024*1024*1024, 2*1024*1024*1024, 20)
	// The fleet snapshot sees all 20 sessions, but only one works a turn; the rest are idle in one form or another.
	statuses := []string{proto.StatusWorking}
	for i := 0; i < 19; i++ {
		statuses = append(statuses, []string{proto.StatusIdle, proto.StatusDone, proto.StatusBlocked, proto.StatusOffline}[i%4])
	}
	keepRows(s, "busy", admissionFleetRows(statuses...))

	release, err := s.admitAgentStart(context.Background(), "busy", "work")
	if err != nil {
		t.Fatalf("idle processes must not fill the working-session cap, got %v", err)
	}
	release()
}

// When the working sessions themselves reach the cap, the start is refused with the working count, not the process count.
func TestAdmissionProcsWorkingSessionsHitCap(t *testing.T) {
	s, _, d := admissionHub(t)
	healthyIdle(d)
	d.machines["busy"] = admissionMachine(8)
	// The node counts 20 OS processes, but the fleet snapshot shows 20 genuinely working sessions.
	d.samples["busy"] = admissionSample(1.0, 16*1024*1024*1024, 2*1024*1024*1024, 20)
	statuses := make([]string, 20)
	for i := range statuses {
		statuses[i] = proto.StatusWorking
	}
	keepRows(s, "busy", admissionFleetRows(statuses...))

	_, err := s.admitAgentStart(context.Background(), "busy", "work")
	if err == nil || !strings.Contains(err.Error(), admissionText(s, "admission_procs", i18n.Args{
		"count": 20, "limit": 20})) || !strings.Contains(err.Error(), "fsa") {
		t.Fatalf("20 working sessions must hit the cap with working-session copy and occupants, got %v", err)
	}
}

// Without any fleet snapshot for the machine, the gate falls back to the node's OS process count and stays fail-closed.
func TestAdmissionProcsFallbackWithoutFleetSnapshot(t *testing.T) {
	s, _, d := admissionHub(t)
	healthyIdle(d)
	d.machines["busy"] = admissionMachine(8)
	d.samples["busy"] = admissionSample(1.0, 16*1024*1024*1024, 2*1024*1024*1024, 20)
	// No fleetKeepPrevious call: the fleet has never seen this machine.
	if _, ok := s.workingSessions("busy"); ok {
		t.Fatal("a machine with no snapshot must report ok=false")
	}
	if _, err := s.admitAgentStart(context.Background(), "busy", "work"); err == nil ||
		!strings.Contains(err.Error(), admissionText(s, "admission_procs_fallback", i18n.Args{
			"count": 20, "limit": 20})) {
		t.Fatalf("without a fleet snapshot the OS process count must still deny with fallback copy, got %v", err)
	}
}

// A flexible task rerouted due to process-count fallback (no fleet snapshot) must explain the reroute using the
// claude-process fallback wording, not working-session wording.
func TestAdmissionProcsFallbackRerouteUsesFallbackCopy(t *testing.T) {
	s, _, d := admissionHub(t)
	healthyIdle(d)
	d.machines["busy"] = admissionMachine(8)
	d.samples["busy"] = admissionSample(1.0, 16*1024*1024*1024, 2*1024*1024*1024, 20)

	task := admissionPlanTask("busy", machineFlexible)
	release, err := s.admitTaskStart(context.Background(), task)
	if err != nil {
		t.Fatalf("flexible task should reroute from fallback-capped machine, got %v", err)
	}
	defer release()
	if task.Machine != "idle" || task.Reroute == nil {
		t.Fatalf("expected reroute to idle, got machine=%q reroute=%+v", task.Machine, task.Reroute)
	}
	want := admissionText(s, "admission_procs_fallback", i18n.Args{"count": 20, "limit": 20})
	if !strings.Contains(task.Reroute.Reason, want) {
		t.Fatalf("fallback reroute reason = %q, want fallback copy %q", task.Reroute.Reason, want)
	}
}

// A refusal an automatic placement keeps names who is working to the owner's conversation only: todo_get tells one with
// other people the limit, and so does an event to extensions.
func TestKeptAdmissionReasonNamesNobodyOutward(t *testing.T) {
	s, _, _ := admissionHub(t)
	ctx, now := t.Context(), time.Now().UTC()
	args := i18n.Args{"count": 1, "limit": 1, admissionline.ProcsArgSource: admissionline.ProcsSourceSessions}
	admissionline.AttachProcsOccupants(args, []admissionline.ProcsOccupant{admissionline.NewProcsOccupant("worker-1", "Quarterly numbers", false)}, 0)
	reason := "Busy: " + admissionline.FormatProcsText(s.lang(ctx), args)
	todo, err := s.createTaskTodo(ctx, "Renew the passport", "", "conv1", "plan_q", "")
	mustDo(t, err)
	task := admissionPlanTask("auto", machineFlexible)
	task.TodoID, task.Queue = todo.ID, &TaskQueue{Key: pendingPlacementQueueKey, Reason: reason, QueuedAt: now, NextAt: now, Attempt: 1}
	mustDo(t, s.savePlan(ctx, &TaskPlan{ID: "plan_q", Conversation: "conv1", State: planStarted, CreatedAt: now, UpdatedAt: now, Tasks: []PlanTask{*task}}))
	get := json.RawMessage(`{"id":"` + todo.ID + `"}`)
	own, _ := s.toolTodoGet(ctx, "server", "conv1", get)
	outward, _ := s.toolTodoGet(withOutwardReader(ctx), "server", "guest", get)
	event := fmt.Sprintf("%s", s.toldEvent(map[string]any{"reason": reason}))
	if limit := admissionText(s, "admission_procs_scoped", i18n.Args{"limit": 1}); !strings.Contains(own, "placement wait: "+reason) ||
		!strings.Contains(outward, "placement wait: Busy: "+limit) || !strings.Contains(event, limit) || strings.Contains(outward+event, "Quarterly") {
		t.Fatalf("own: %s\noutward: %s\nevent: %s", own, outward, event)
	}
}
