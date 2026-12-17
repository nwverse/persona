package assistant

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetlive"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCompletedTodoOwnershipDoesNotBecomeActiveWork(t *testing.T) {
	e := newTodoEnv(t, nil)
	now, older := time.Now(), time.Now().Add(-8*24*time.Hour)
	putTodo(e.s, Todo{ID: "old", Title: "Earlier task", DoneAt: &older,
		Agents: []TodoAgent{{MachineID: "box", SessionID: "history"}}})
	putTodo(e.s, Todo{ID: "done", Title: "Completed task", DoneAt: &now, Origin: "conv1", Quiet: true,
		Agents: []TodoAgent{
			{MachineID: "box", SessionID: "history", ReleasedAt: &now},
			{MachineID: "box", SessionID: "dismissed", DismissedAt: &now},
			{MachineID: "box", SessionID: "reused"},
		}})
	putTodo(e.s, Todo{ID: "open", Title: "Current task",
		Agents: []TodoAgent{{MachineID: "box", SessionID: "reused"}}})
	putTodo(e.s, Todo{ID: "cancelled", Title: "Cancelled task", DoneAt: &now, DoneBy: db.DoneByCancelled,
		Agents: []TodoAgent{{MachineID: "box", SessionID: "cancelled-history"}}})
	report := e.s.todoReport(context.Background())
	if len(report.Links) != 1 || report.Links[0].TodoID != "open" {
		t.Fatalf("completed work entered active links: %+v", report.Links)
	}
	if len(report.Completed) != 2 ||
		report.Completed[0].TodoID != "cancelled" || report.Completed[0].SessionID != "cancelled-history" ||
		!report.Completed[0].Cancelled || report.Completed[0].Task ||
		report.Completed[1].TodoID != "done" || report.Completed[1].SessionID != "history" ||
		report.Completed[1].Cancelled || report.Completed[1].Task {
		t.Fatalf("completed ownership: %+v", report.Completed)
	}
	if _, ok := e.s.openTodoOfAgent("box", "history"); ok {
		t.Fatal("display-only ownership became supervised work")
	}
	if len(report.Quiet) != 1 || report.Quiet[0].SessionID != "history" {
		t.Fatalf("the existing quiet grace period changed: %+v", report.Quiet)
	}
}

func TestCompletedTodoOwnershipDecoratesAndClearsWithoutTaskSignals(t *testing.T) {
	ft := newFleetTestNoStore(t)
	ft.d.setSessions("mac", []proto.Session{{SessionID: "history"}, {SessionID: "active"}})
	report := &TodoReport{
		Links: []TodoLink{{MachineID: "mac", SessionID: "active", TodoID: "current", Title: "Current task", Task: true}},
		Completed: []TodoLink{
			{MachineID: "mac", SessionID: "history", TodoID: "done", Title: "Completed task"},
			{MachineID: "mac", SessionID: "active", TodoID: "old", Title: "Older task"},
		},
	}
	before := len(ft.toldOf(assistantwire.EventFleetSessions))
	ft.s.fleetTakeSnapshot(Snapshot{Todos: report})
	closed, active := listed(t, ft.s, "mac", "history"), listed(t, ft.s, "mac", "active")
	if closed.Todo != nil || closed.CompletedTodo() == nil || closed.CompletedTodo().ID != "done" || closed.Quiet {
		t.Fatalf("completed ownership changed active/quiet state: %+v", closed)
	}
	if active.Todo == nil || active.Todo.ID != "current" || active.CompletedTodo() != nil {
		t.Fatalf("history displaced current work: %+v", active)
	}
	if got := ft.s.withTask(proto.Interaction{MachineID: "mac", SessionID: "history"}).TaskTitle; got != "" {
		t.Fatalf("completed ownership named a supervised task: %q", got)
	}
	ft.s.fleetTakeSnapshot(Snapshot{Todos: &TodoReport{}})
	if got := listed(t, ft.s, "mac", "history"); got.CompletedTodo() != nil {
		t.Fatalf("a withdrawn association remained on the session: %+v", got.CompletedTodo())
	}
	if len(ft.toldOf(assistantwire.EventFleetSessions)) < before+2 {
		t.Fatal("changing completed ownership did not refresh the session list")
	}
}

// TestAgentsListNeedsYouSupersessionWiring guards the root wiring of the
// fleetstate supersession rule through the real Service: the visible cards, the
// decorated row and the agents_needs_you count must agree. It is the committed
// counterpart of the independent acceptance counterexamples.
func TestAgentsListNeedsYouSupersessionWiring(t *testing.T) {
	now := time.Now().UTC()
	oldCard := now.Add(-time.Hour)
	freshCard := now.Add(-time.Minute)
	closedAt := now.Add(-2 * time.Hour)
	type setup struct {
		id       string
		status   string
		updated  time.Time
		cardAt   time.Time
		cardKind string
		todo     Todo
	}
	cases := []struct {
		name string
		set  setup
		want bool // true: the wait stays; false: it is superseded
	}{
		{"closed", setup{"s", proto.StatusDone, oldCard, oldCard, proto.IxPermission,
			Todo{ID: "t", DoneAt: &now, Agents: []TodoAgent{{MachineID: "mac", SessionID: "s"}}}}, false},
		{"cancelled", setup{"s", proto.StatusDone, oldCard, oldCard, proto.IxQuestion,
			Todo{ID: "t", DoneAt: &now, DoneBy: db.DoneByCancelled, Agents: []TodoAgent{{MachineID: "mac", SessionID: "s"}}}}, false},
		{"reassigned", setup{"old", proto.StatusDone, oldCard, oldCard, proto.IxPermission,
			Todo{ID: "t", Agents: []TodoAgent{{MachineID: "mac", SessionID: "old", ReleasedAt: &now}, {MachineID: "mac", SessionID: "new"}}}}, false},
		{"still working", setup{"s", proto.StatusWorking, freshCard, freshCard, proto.IxPermission,
			Todo{ID: "t", Agents: []TodoAgent{{MachineID: "mac", SessionID: "s"}}}}, true},
		{"fresh wait after close", setup{"s", proto.StatusWorking, freshCard, freshCard, proto.IxPermission,
			Todo{ID: "t", DoneAt: &closedAt, Agents: []TodoAgent{{MachineID: "mac", SessionID: "s", LinkedAt: closedAt.Add(-time.Hour)}}}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ft := newFleetTestNoStore(t)
			s := tc.set
			ft.d.setSessions("mac", []proto.Session{{SessionID: s.id, Cwd: "/home/u/project", Status: s.status, UpdatedAt: s.updated}})
			putPending(ft.s, &pending{told: true, ix: proto.Interaction{ID: "ix-" + s.id, MachineID: "mac", SessionID: s.id,
				Kind: s.cardKind, ToolName: "Bash", Summary: "npm test", CreatedAt: s.cardAt}})
			putTodo(ft.s, s.todo)

			cards, _ := ft.s.visiblePendingCards()
			cardVisible := false
			for _, ix := range cards {
				if ix.SessionID == s.id {
					cardVisible = true
				}
			}
			row := listed(t, ft.s, "mac", s.id)
			var round fleetlive.FleetRound
			agents, ixs, told := ft.s.fleetLive().FleetInputsForRound(nil, nil)
			_, view := round.LinkAndCounts(i18n.Default, agents, ixs, told, nil, opt.None[assistantwire.TodoCounts]())
			n := 0
			if view.Counts.AgentsNeedsYou != nil {
				n = view.Counts.AgentsNeedsYou.N
			}
			if tc.want {
				if !cardVisible || row.PendingInteractions < 1 || row.State != proto.StateNeedsYou || n < 1 {
					t.Fatalf("live wait hidden: card=%v pending=%d state=%q count=%d", cardVisible, row.PendingInteractions, row.State, n)
				}
				return
			}
			if cardVisible || row.PendingInteractions != 0 || row.State == proto.StateNeedsYou || n != 0 {
				t.Fatalf("stale wait stayed: card=%v pending=%d state=%q count=%d", cardVisible, row.PendingInteractions, row.State, n)
			}
		})
	}
}

// S10: a cutoff-settled wait stops driving awaits_reply/Work/reminders; a fresh one stays.
func TestAgentsListStaleAwaitsReplySurface(t *testing.T) {
	cutoff := time.Now().Add(-2 * time.Hour).UTC()
	old, fresh := cutoff.Add(-time.Hour), time.Now().UTC()
	closed := Todo{ID: "t", DoneAt: &cutoff, Agents: []TodoAgent{{MachineID: "mac", SessionID: "s"}}}
	for _, c := range []struct{ name, status, kind string }{
		{"question", proto.StatusIdle, proto.IxQuestion}, {"permission", proto.StatusIdle, proto.IxPermission}, {"blocked terminal", proto.StatusBlocked, ""},
	} {
		setup := func(at time.Time) (*fleetTest, proto.Session) {
			ft := newFleetTestNoStore(t)
			ft.s.fleet.rep.mu.Lock()
			ft.s.fleet.rep.workOn = true
			ft.s.fleet.rep.mu.Unlock()
			ft.d.setSessions("mac", []proto.Session{{SessionID: "s", Cwd: "/home/u/project", Status: c.status, UpdatedAt: at}})
			putTodo(ft.s, closed)
			if c.kind != "" {
				putPending(ft.s, &pending{told: true, ix: proto.Interaction{ID: "ix", MachineID: "mac", SessionID: "s", Kind: c.kind, CreatedAt: at}})
			}
			return ft, listed(t, ft.s, "mac", "s")
		}
		t.Run("stale/"+c.name, func(t *testing.T) {
			ft, row := setup(old)
			if row.AwaitsReply || row.Work != nil || len(fleetstate.AwaitingReplyRows([]proto.Session{row})) != 0 || ft.s.replyWaits("mac", row, time.Now().UTC()) {
				t.Fatalf("stale wait drives reply surface: awaits=%v work=%+v cand=%d", row.AwaitsReply, row.Work, len(fleetstate.AwaitingReplyRows([]proto.Session{row})))
			}
		})
		t.Run("fresh/"+c.name, func(t *testing.T) {
			_, row := setup(fresh)
			if row.State != proto.StateNeedsYou || row.Work == nil || row.Work.On != proto.WaitUser || c.kind != "" && row.PendingInteractions != 1 {
				t.Fatalf("fresh wait lost: state=%q pending=%d work=%+v", row.State, row.PendingInteractions, row.Work)
			}
		})
	}
}

// S8 root half of the h reassigned/dismissed subcases: old card hidden, new kept.
func TestAgentsListReassignedDismissedCutoff(t *testing.T) {
	cutoff := time.Now().Add(-2 * time.Hour).UTC()
	old, fresh := cutoff.Add(-time.Hour), time.Now().UTC()
	for _, rel := range []bool{true, false} {
		t.Run(map[bool]string{true: "reassigned", false: "dismissed"}[rel], func(t *testing.T) {
			ft := newFleetTestNoStore(t)
			ft.d.setSessions("mac", []proto.Session{{SessionID: "s", Status: proto.StatusWorking, UpdatedAt: fresh}})
			link := TodoAgent{MachineID: "mac", SessionID: "s"}
			if rel {
				link.ReleasedAt = &cutoff
			} else {
				link.DismissedAt = &cutoff
			}
			putTodo(ft.s, Todo{ID: "t", Agents: []TodoAgent{link, {MachineID: "mac", SessionID: "new", LinkedAt: cutoff}}})
			putPending(ft.s, &pending{told: true, ix: proto.Interaction{ID: "old", MachineID: "mac", SessionID: "s", Kind: proto.IxPermission, CreatedAt: old}})
			putPending(ft.s, &pending{told: true, ix: proto.Interaction{ID: "fresh", MachineID: "mac", SessionID: "s", Kind: proto.IxQuestion, CreatedAt: fresh}})
			row := listed(t, ft.s, "mac", "s")
			if row.PendingInteractions != 1 || row.State != proto.StateNeedsYou {
				t.Fatalf("row pending=%d state=%q", row.PendingInteractions, row.State)
			}
			cards, _ := ft.s.visiblePendingCards()
			var ids []string
			for _, ix := range cards {
				if ix.SessionID == "s" {
					ids = append(ids, ix.ID)
				}
			}
			if len(ids) != 1 || ids[0] != "fresh" {
				t.Fatalf("visible cards=%v, want [fresh]", ids)
			}
		})
	}
}

// TestAgentsListStaleTurnAsksAndReminder: a superseded row on the close-bound
// turn drops old Asks/Work/reminders; fresh turns, open tasks and orphans stay.
func TestAgentsListStaleTurnAsksAndReminder(t *testing.T) {
	now := time.Now().UTC()
	cut, old, fresh := now.Add(-2*time.Hour), now.Add(-3*time.Hour), now.Add(-time.Minute)
	closed := Todo{ID: "t", DoneAt: &cut, Agents: []TodoAgent{{MachineID: "mac", SessionID: "s"}}}
	asks := proto.Session{SessionID: "s", Cwd: "/c", Status: proto.StatusIdle, UpdatedAt: old, AsksRead: true, Asks: "?", LastText: "?"}
	card := func(at time.Time) *pending {
		return &pending{told: true, receivedAt: at, ix: proto.Interaction{ID: "ix", MachineID: "mac", SessionID: "s", Kind: proto.IxQuestion, CreatedAt: at}}
	}
	work := func(at time.Time) *proto.WorkState {
		return &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, TurnAt: at}
	}
	fsess := func(at time.Time) proto.Session { x := asks; x.UpdatedAt = at; return x }
	cases := []struct {
		name string
		todo Todo
		sess proto.Session
		card *pending
		work *proto.WorkState
		keep bool
	}{
		{"asks", closed, asks, nil, nil, false}, {"card+asks", closed, asks, card(old), nil, false}, {"stale work", closed, asks, nil, work(old), false},
		{"fresh card", closed, fsess(fresh), card(fresh), nil, true}, {"fresh work", closed, fsess(fresh), nil, work(fresh), true},
		{"open", Todo{ID: "o", Agents: []TodoAgent{{MachineID: "mac", SessionID: "s"}}}, asks, nil, nil, true},
		{"orphan", Todo{ID: "r", Agents: []TodoAgent{{MachineID: "mac", SessionID: "s", ReleasedAt: &cut}}}, asks, nil, nil, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ft := newFleetTestNoStore(t)
			if c.work != nil {
				ft.s.fleet.rep.mu.Lock()
				ft.s.fleet.rep.workOn = true
				ft.s.fleet.rep.work = map[[2]string]proto.WorkState{{"mac", "s"}: *c.work}
				ft.s.fleet.rep.mu.Unlock()
			}
			ft.d.setSessions("mac", []proto.Session{c.sess})
			putTodo(ft.s, c.todo)
			if c.todo.DoneAt != nil {
				ft.s.putWork(context.Background(), db.SessionWork{MachineID: "mac", SessionID: "s", SettledTurnAt: old})
			}
			if c.card != nil {
				putPending(ft.s, c.card)
			}
			r := listed(t, ft.s, "mac", "s")
			got := r.State == proto.StateNeedsYou || r.AwaitsReply || r.Work != nil && r.Work.On == proto.WaitUser
			if got != c.keep || !c.keep && len(fleetstate.AwaitingReplyRows([]proto.Session{r})) != 0 {
				t.Fatalf("keep=%v got=%v awaits=%v work=%+v", c.keep, got, r.AwaitsReply, r.Work)
			}
		})
	}
	synctest.Test(t, func(t *testing.T) {
		ft := newFleetTest(t)
		endFleetQueue(t, ft.s)
		putTodo(ft.s, closed)
		ft.s.putWork(context.Background(), db.SessionWork{MachineID: "mac", SessionID: "s", SettledTurnAt: old})
		putPending(ft.s, card(old))
		ft.sessions("mac", asks)
		ft.s.markSeen(context.Background(), "mac", "s")
		ft.s.fleet.mu.Lock()
		ft.s.fleet.seen[[2]string{"mac", "s"}] = now.Add(-40 * time.Minute)
		ft.s.fleet.mu.Unlock()
		ft.s.replyTick(now, replyAfter)
		if got := ft.pushesOf(assistantwire.NotifyReply, 1, 200*time.Millisecond); len(got) != 0 {
			t.Fatalf("stale push %d", len(got))
		}
	})
}
