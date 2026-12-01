package assistant

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestInboxNotificationMatchesExactParkedObject(t *testing.T) {
	at := time.Now().Add(-time.Minute)
	task := Todo{ID: "task-event", Supervision: &Supervision{State: reviewParked, Reviews: []TaskReview{{At: at, Verdict: reviewParked, WaitingOn: parkExternalEvent, Evidence: &ParkEvidence{Kind: parkExternalEvent, URL: "https://release.example.org/tickets/42"}}}}}
	for _, tc := range []struct {
		name, text           string
		old, ambiguous, want bool
	}{
		{name: "exact notification URL", text: "Release finished: https://release.example.org/tickets/42", want: true},
		{name: "different object", text: "https://release.example.org/tickets/420"},
		{name: "same number on another provider", text: "https://other.example.org/tickets/42"},
		{name: "bare number is not identity", text: "Ticket 42 finished"},
		{name: "older notification", text: "https://release.example.org/tickets/42", old: true},
		{name: "ambiguous tasks", text: "https://release.example.org/tickets/42", ambiguous: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			idx := newInboxForwardTodoIndex()
			idx.add(task, nil)
			if tc.ambiguous {
				other := task
				other.ID = "other-task"
				idx.add(other, nil)
			}
			it := &InboxItem{Source: "connector", Kind: KindBot, Preview: tc.text, UpdatedAt: at.Add(time.Second)}
			if tc.old {
				it.UpdatedAt = at.Add(-time.Second)
			}
			m, ok := idx.match(it)
			if ok != tc.want || ok && (!m.wait || m.todo.ID != task.ID) {
				t.Fatalf("match=%+v ok=%v", m, ok)
			}
		})
	}
}

func TestInboxParkedEventWakesSupervisorWithoutStartingWorker(t *testing.T) {
	s, f, task := newSupervisedService(t)
	holdDigest(s)
	agent := task.Agents[0]
	f.setSessions(agent.MachineID, proto.Session{MachineID: agent.MachineID, SessionID: agent.SessionID, Status: proto.StatusIdle, State: proto.StateIdle}, proto.Session{MachineID: agent.MachineID, SessionID: "conv1", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle})
	task.Supervision.State = reviewParked
	task.Supervision.Reviews = append(task.Supervision.Reviews, TaskReview{At: time.Now().Add(-time.Minute), Verdict: reviewParked, WaitingOn: parkExternalEvent})
	s.todos.mu.Lock()
	s.todos.todos[task.ID].Supervision = task.Supervision
	s.todos.mu.Unlock()
	it := &InboxItem{ID: "notification-42", Source: "connector", Last: "finished", Context: "Release finished; verify the approval before continuing."}
	envelope := formatInboxTodoForwardEnvelope(it, task, "https://release.example.org/tickets/42", todoForwardMatchLink)
	before := len(sentToAgent(f))
	result := s.deliverInboxForwardToTodo(t.Context(), it, task, "https://release.example.org/tickets/42", envelope, nil)
	if result.status != TodoForwardFallback || result.sessionID != "conv1" || !result.commitLedger {
		t.Fatalf("notification did not reach supervisor: %+v", result)
	}
	if !hasFallbackDelivery(s, f, "conv1", it.ID) {
		t.Fatal("notification evidence missing from supervisor delivery")
	}
	if len(sentToAgent(f)) != before {
		t.Fatal("parked worker was started before supervisor verification")
	}
	if todoNow(s, task.ID).Supervision.parking() == nil {
		t.Fatal("notification itself ended parking")
	}
}

func TestInboxNotificationOnlyCurrentSourceContentWakes(t *testing.T) {
	at := time.Now().UTC().Truncate(time.Second)
	object := "https://release.example.org/tickets/42"
	task := Todo{ID: "task-current", Supervision: &Supervision{State: reviewParked, Reviews: []TaskReview{{At: at.Add(-time.Minute), Verdict: reviewParked, WaitingOn: parkExternalEvent, Evidence: &ParkEvidence{Kind: parkExternalEvent, URL: object}}}}}
	currentHeader := "[" + at.Format(time.RFC3339) + "] Release bot: "
	oldHeader := "[" + at.Add(-2*time.Minute).Format(time.RFC3339) + "] Release bot: "
	for _, tc := range []struct {
		name, source, context, bodyOf string
		mail, want                    bool
	}{
		{name: "current bot notification", source: "larkcli", context: "Source context" + larkCurrentMessages + currentHeader + object, want: true},
		{name: "background URL only", source: "larkcli", context: "Source context" + larkCurrentMessages + currentHeader + "Unrelated update" + larkBackground + oldHeader + object},
		{name: "earlier current message only", source: "larkcli", context: "Source context" + larkCurrentMessages + oldHeader + object + "\n" + currentHeader + "Unrelated update"},
		{name: "unframed bot context", source: "larkcli", context: object},
		{name: "verified newest mail body", source: "mail", context: object, bodyOf: "event-current", mail: true, want: true},
		{name: "old mail body", source: "mail", context: object, bodyOf: "previous-event", mail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			idx := newInboxForwardTodoIndex()
			idx.add(task, nil)
			item := &InboxItem{Source: tc.source, Kind: KindBot, Context: tc.context, UpdatedAt: at, Last: "event-current", BodyOf: tc.bodyOf}
			if tc.mail {
				item.Mail = &InboxMail{}
			}
			_, ok := idx.match(item)
			if ok != tc.want {
				t.Fatalf("current source match=%v want=%v", ok, tc.want)
			}
		})
	}
}
