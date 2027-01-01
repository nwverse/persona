package assistant

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/proto"
)

// The previous run's unanswered permission card blocks the dedicated conversation. The next recurring occurrence runs
// in a fresh conversation instead of stacking into the blocked one: the old card stays pending, is never answered on
// the owner's behalf, and the wait is notified once per wait.
func TestScheduledRunRerunsInNewChatWhilePermissionCardWaits(t *testing.T) {
	n := newFakeHub().withMachine()
	h := newStorelessService(t, n)
	setTasks(h, schedule.Task{ID: "p", Title: "巡检", Prompt: "巡检", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true})

	first, err := runNow(t, h, "p")
	if err != nil || first.SessionID == "" {
		t.Fatalf("first run: %+v err=%v", first, err)
	}
	old := first.SessionID

	ix := proto.Interaction{ID: "ix_perm", MachineID: "server", SessionID: old, Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: time.Now()}
	q := n.withQueue(ix)
	pendCard(h, cardbooktest.Card{Ix: ix})
	n.setSessions("server", proto.Session{
		SessionID: old, Status: proto.StatusBlocked, State: proto.StateNeedsYou,
		PendingInteractions: 1, StateSince: time.Now().Add(-time.Minute),
	})

	// The due occurrence diverts to a new conversation and tells once.
	second, err := runNow(t, h, "p")
	if err != nil {
		t.Fatalf("second run should start a new conversation: %v", err)
	}
	if second.SessionID == "" || second.SessionID == old {
		t.Fatalf("the run must leave the blocked conversation: %+v", second)
	}
	if sent := n.lastSend(t); sent["session_id"] != nil && sent["session_id"] != "" {
		t.Fatalf("the new conversation send must not target the old session: %v", sent["session_id"])
	}
	if task, _ := taskByID(h, "p"); task.RunSessionID != second.SessionID {
		t.Fatalf("the task adopts the new conversation: %+v", task)
	}

	// The old card is still pending in the old conversation and nobody answered it.
	if !h.fleet.cards.Has("ix_perm") {
		t.Fatal("the old permission card was removed")
	}
	if len(q.answered) != 0 {
		t.Fatalf("the scheduler must not answer the card: %+v", q.answered)
	}

	notices := permissionRerunNotices(n)
	if len(notices) != 1 {
		t.Fatalf("exactly one rerun notice, got %d: %+v", len(notices), notices)
	}
	if !strings.Contains(notices[0].Title, "新对话") || !strings.Contains(notices[0].SessionID, old) {
		t.Fatalf("notice names the new run but links the old card: %+v", notices[0])
	}
	if !strings.Contains(notices[0].Body, "新对话") {
		t.Fatalf("body should explain the new conversation: %q", notices[0].Body)
	}

	// The next occurrence continues in the new conversation; the same wait is not notified again.
	third, err := runNow(t, h, "p")
	if err != nil {
		t.Fatalf("third run: %v", err)
	}
	if third.SessionID != second.SessionID {
		t.Fatalf("the following run continues the new conversation: %+v", third)
	}
	if got := permissionRerunNotices(n); len(got) != 1 {
		t.Fatalf("the same wait is notified once, got %d", len(got))
	}
	if !h.fleet.cards.Has("ix_perm") || len(q.answered) != 0 {
		t.Fatal("the old card stays unanswered after the next run")
	}
}

// A hub restart keeps the new conversation binding: the run after restart goes there, while the old card is restored
// pending and is still never answered or notified a second time.
func TestPermissionWaitRerunSurvivesRestart(t *testing.T) {
	n := newFakeHub().withMachine()
	st := &memStore{}
	h := newServiceOn(t, n, st)
	sc := setTasks(h, schedule.Task{ID: "p", Title: "巡检", Prompt: "巡检", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true})
	if err := h.schedule().SaveLocked(sc, sc.Tasks); err != nil {
		t.Fatal(err)
	}

	first, err := runNow(t, h, "p")
	if err != nil || first.SessionID == "" {
		t.Fatalf("first run: %+v err=%v", first, err)
	}
	old := first.SessionID
	ix := proto.Interaction{ID: "ix_perm", MachineID: "server", SessionID: old, Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: time.Now()}
	q := n.withQueue(ix)
	pendCard(h, cardbooktest.Card{Ix: ix})
	n.setSessions("server", proto.Session{
		SessionID: old, Status: proto.StatusBlocked, State: proto.StateNeedsYou,
		PendingInteractions: 1, StateSince: time.Now().Add(-time.Minute),
	})

	second, err := runNow(t, h, "p")
	if err != nil || second.SessionID == old || second.SessionID == "" {
		t.Fatalf("rerun in a new conversation: %+v err=%v", second, err)
	}
	if got := permissionRerunNotices(n); len(got) != 1 {
		t.Fatalf("one notice before restart, got %d", len(got))
	}

	h.Close()
	h2 := newServiceOn(t, n, st)

	// The node reports the old conversation still blocked with its card after restart.
	pendCard(h2, cardbooktest.Card{Ix: ix})
	n.setSessions("server", proto.Session{
		SessionID: old, Status: proto.StatusBlocked, State: proto.StateNeedsYou,
		PendingInteractions: 1, StateSince: time.Now().Add(-time.Minute),
	})

	third, err := runNow(t, h2, "p")
	if err != nil {
		t.Fatalf("run after restart: %v", err)
	}
	if third.SessionID != second.SessionID {
		t.Fatalf("restarted task keeps its new conversation: got %q want %q", third.SessionID, second.SessionID)
	}
	if got := permissionRerunNotices(n); len(got) != 1 {
		t.Fatalf("the wait is not notified again after restart, got %d", len(got))
	}
	if len(q.answered) != 0 {
		t.Fatalf("no card answer after restart: %+v", q.answered)
	}
}

func permissionRerunNotices(n *fakeHub) []Notification {
	var out []Notification
	for _, p := range n.pushed() {
		if strings.Contains(p.Title, "新对话") {
			out = append(out, p)
		}
	}
	return out
}

func blockPermissionCard(t *testing.T, n *fakeHub, h *Service, machine, session, id string) {
	t.Helper()
	ix := proto.Interaction{ID: id, MachineID: machine, SessionID: session, Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: time.Now()}
	pendCard(h, cardbooktest.Card{Ix: ix})
	n.setSessions(machine, proto.Session{
		SessionID: session, Status: proto.StatusBlocked, State: proto.StateNeedsYou,
		PendingInteractions: 1, StateSince: time.Now().Add(-time.Minute),
	})
}

// The one allowed switch is bounded: when the switched conversation also waits on a permission card and both cards
// are unanswered, the next occurrence is recorded as skipped without opening a third conversation or repeating the
// reminder.
func TestPermissionCardSwitchBoundSkipsThirdChat(t *testing.T) {
	n := newFakeHub().withMachine()
	h := newStorelessService(t, n)
	setTasks(h, schedule.Task{ID: "p", Title: "巡检", Prompt: "巡检", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true})

	first, err := runNow(t, h, "p")
	if err != nil || first.SessionID == "" {
		t.Fatalf("first run: %+v err=%v", first, err)
	}
	old := first.SessionID
	blockPermissionCard(t, n, h, "server", old, "ix_old")

	second, err := runNow(t, h, "p")
	if err != nil || second.SessionID == "" || second.SessionID == old {
		t.Fatalf("first card rerun should open a new conversation: %+v err=%v", second, err)
	}
	switched := second.SessionID

	// The switched conversation stops on its own unanswered card; the old one is still pending.
	blockPermissionCard(t, n, h, "server", switched, "ix_new")

	third, err := runNow(t, h, "p")
	if err == nil || third.SessionID != "" {
		t.Fatalf("the bounded occurrence should be a busy skip, got session=%q err=%v", third.SessionID, err)
	}
	task, _ := taskByID(h, "p")
	if task.RunSessionID != switched {
		t.Fatalf("the task stays on the switched conversation: %q want %q", task.RunSessionID, switched)
	}
	if got := permissionRerunNotices(n); len(got) != 1 {
		t.Fatalf("no second switch reminder: %d", len(got))
	}
	for _, p := range n.pushed() {
		if strings.Contains(p.Title, "这次没跑") {
			t.Fatalf("the bounded skip must not send the waiting notice: %+v", p)
		}
	}
	run := newestRun(t, h, "p", switched)
	if run.Status != schedule.RunSkipped || run.ConversationReason != "permission_wait_second_card" {
		t.Fatalf("the bounded occurrence should be recorded skipped: %+v", run)
	}
}

// The switch bound is persisted with the task and survives a manager restart.
func TestPermissionCardSwitchBoundSurvivesRestart(t *testing.T) {
	n := newFakeHub().withMachine()
	st := &memStore{}
	h := newServiceOn(t, n, st)
	sc := setTasks(h, schedule.Task{ID: "p", Title: "巡检", Prompt: "巡检", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true})
	if err := h.schedule().SaveLocked(sc, sc.Tasks); err != nil {
		t.Fatal(err)
	}

	first, err := runNow(t, h, "p")
	if err != nil || first.SessionID == "" {
		t.Fatalf("first run: %+v err=%v", first, err)
	}
	old := first.SessionID
	blockPermissionCard(t, n, h, "server", old, "ix_old")
	second, err := runNow(t, h, "p")
	if err != nil || second.SessionID == old {
		t.Fatalf("first rerun: %+v err=%v", second, err)
	}
	switched := second.SessionID
	blockPermissionCard(t, n, h, "server", switched, "ix_new")

	h.Close()
	h2 := newServiceOn(t, n, st)
	pendCard(h2, cardbooktest.Card{Ix: proto.Interaction{ID: "ix_old", MachineID: "server", SessionID: old, Kind: proto.IxPermission, CreatedAt: time.Now()}})
	pendCard(h2, cardbooktest.Card{Ix: proto.Interaction{ID: "ix_new", MachineID: "server", SessionID: switched, Kind: proto.IxPermission, CreatedAt: time.Now()}})
	n.setSessions("server", proto.Session{SessionID: old, Status: proto.StatusBlocked, State: proto.StateNeedsYou, PendingInteractions: 1, StateSince: time.Now().Add(-time.Minute)})
	n.setSessions("server", proto.Session{SessionID: switched, Status: proto.StatusBlocked, State: proto.StateNeedsYou, PendingInteractions: 1, StateSince: time.Now().Add(-time.Minute)})

	third, err := runNow(t, h2, "p")
	if err == nil || third.SessionID != "" {
		t.Fatalf("restart bounded skip expected, got session=%q err=%v", third.SessionID, err)
	}
	if got := permissionRerunNotices(n); len(got) != 1 {
		t.Fatalf("the switch notice is not repeated after restart: %d", len(got))
	}
}
