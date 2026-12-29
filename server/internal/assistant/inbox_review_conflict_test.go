//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/externalbinding/externalbindingadapt"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

// A persisted publication must resume forwarding after the process-local kick is lost.
func TestReviewConflictRestartBeforeForwardResumesStoredItem(t *testing.T) {
	ctx := t.Context()
	f := newExternalRoutingFixture(t)
	target := f.todo(t, "todo_restart_conflict", "restart_agent")
	const url = "https://github.com/example/repo/pull/304"
	_, _, err := f.store.ImportTodoRepositoryLinkDetails(ctx, string(target.ID), []repository.LinkInput{{URL: url, Role: "delivery"}}, "explicit")
	mustDo(t, err)
	f.Service.followStagePRs(ctx, string(target.ID), []string{url})
	turnInboxTodoForwardOn(t, f.Service)
	// At the crash boundary only the row and head receipt survive. Source collection must not
	// start either of the old service's background passes that can forward the row.
	oldInbox := &f.Service.inbox
	oldInbox.handing.Lock()
	defer oldInbox.handing.Unlock()
	oldInbox.forwarding.Lock()
	defer oldInbox.forwarding.Unlock()
	f.collect(t, w.InboxSource{ID: "github", Extension: true})
	status := TodoPRStatus{URL: url, State: "open", Own: true, Conflicts: true, HeadOID: "restart-head", BaseOID: "base", CheckedAt: time.Now()}
	mustDo(t, f.Service.publishReviewConflict(ctx, string(target.ID), status))
	if got := f.sent(); len(got) != 0 {
		t.Fatalf("sent before simulated restart: %v", got)
	}
	if storedConflict(t, f, status.HeadOID).TodoForward != nil {
		t.Fatal("undelivered row already has a forwarding receipt")
	}
	restart := func() {
		f.Service = New(Options{Hub: f.hub, Store: func() Store { return f.store }, Logf: testLogf(t)})
		f.hub.inbox.svc = f.Service
		mustDo(t, f.Service.ensureTodosLoaded(ctx))
	}
	restart()
	// Only the existing PR observer runs: no new Inbox collection or direct
	// manual forwarding call is allowed to conceal a lost wake.
	status.CheckedAt = time.Now().Add(deployRecheck)
	mustDo(t, f.Service.publishReviewConflict(ctx, string(target.ID), status))
	waitFor(t, "persisted conflict delivery after restart", func() bool { return len(f.sent()) > 0 })
	f.Service.inbox.forwarding.Lock()
	f.Service.inbox.forwarding.Unlock()
	if got := f.sent(); len(got) != 1 || got[0] != "restart_agent" {
		t.Fatalf("recovered sends: %v", got)
	}
	if got := storedConflict(t, f, status.HeadOID).TodoForward; got == nil || got.Status != TodoForwardQueued || got.SessionID != "restart_agent" {
		t.Fatal("working Agent's accepted queue receipt was not persisted")
	}
	// A second process restart must load the completed/queued ledger instead
	// of duplicating the accepted input while the bound Agent is working.
	restart()
	for range 3 {
		mustDo(t, f.Service.publishReviewConflict(ctx, string(target.ID), status))
	}
	f.Service.inbox.forwarding.Lock()
	f.Service.inbox.forwarding.Unlock()
	if got := f.sent(); len(got) != 1 {
		t.Fatalf("restart replayed a queued delivery: %v", got)
	}
}

func TestReviewConflictExternalCaptureAdmission(t *testing.T) {
	for _, tc := range []struct{ scoped, collected, extension, stale bool }{
		{false, true, false, false}, {true, true, false, false}, {true, false, false, false},
		{false, true, true, false}, {true, true, true, false}, {true, true, true, true},
	} {
		t.Run(fmt.Sprintf("scoped=%t/collected=%t/extension=%t/stale=%t", tc.scoped, tc.collected, tc.extension, tc.stale), func(t *testing.T) {
			ctx := t.Context()
			f := newExternalRoutingFixture(t)
			target := f.todo(t, "todo_conflict", "conflict_agent")
			const url = "https://github.com/example/repo/pull/303"
			_, _, err := f.store.ImportTodoRepositoryLinkDetails(ctx, string(target.ID), []repository.LinkInput{{URL: url, Role: "delivery"}}, "explicit")
			mustDo(t, err)
			setTodoPRURL(f.Service, url, Todo{ID: string(target.ID)})
			turnInboxTodoForwardOn(t, f.Service)
			// An ordinary collection enables production external-source capture.
			if tc.collected {
				f.collect(t, w.InboxSource{ID: "github", Extension: tc.extension})
			}
			if tc.scoped {
				path, err := externalbindingadapt.Path(githubExternalRef(connector.InboxThing{URL: url}))
				mustDo(t, err)
				f.bind(t, path[0], target, externalRealtime())
			}
			status := TodoPRStatus{URL: url, State: "open", Own: true, Conflicts: true, HeadOID: "conflict-head", BaseOID: "base-one", CheckedAt: time.Now()}
			if tc.stale {
				f.Service.todos.mu.Lock()
				f.Service.todos.todos[string(target.ID)].PRStatus = &TodoPRStatus{URL: url, State: "open", HeadOID: "new", CheckedAt: status.CheckedAt.Add(time.Second)}
				f.Service.todos.mu.Unlock()
			}
			mustDo(t, f.Service.publishReviewConflict(ctx, string(target.ID), status))
			f.Service.inbox.forwarding.Lock()
			f.Service.inbox.forwarding.Unlock()
			f.Service.inbox.Hold()
			admitted := 0
			for _, it := range f.Service.inbox.look().Items() {
				if it.Kind == "review_conflict" {
					admitted++
				}
				if it.Kind == "review_conflict" && it.CheckingRoute() {
					f.Service.inbox.Release()
					t.Fatal("synthetic conflict is stuck awaiting source admission")
				}
				if tc.scoped && it.Kind == "review_conflict" && it.ExternalRouteOf != status.HeadOID {
					f.Service.inbox.Release()
					t.Fatal("synthetic conflict bypassed its configured scoped route")
				}
			}
			f.Service.inbox.Release()
			if admitted != 1 {
				t.Fatalf("synthetic conflict admitted %d Inbox items, want 1", admitted)
			}
			f.Service.forwardInboxToTodos(ctx)
			f.sweep(t, time.Now())
			if tc.stale {
				storedConflict(t, f, status.HeadOID)
				if len(f.sent()) != 0 {
					t.Fatal("stale scoped conflict reached Agent")
				}
				return
			}
			// A collection-triggered pass may already own the durable delivery
			// claim; observe its completion rather than race that background pass.
			waitFor(t, "conflict delivery", func() bool { return len(f.sent()) > 0 })
			if got := f.sent(); len(got) != 1 || got[0] != "conflict_agent" {
				t.Fatalf("want one linked Agent delivery, got %v", got)
			}
			storedConflict(t, f, status.HeadOID)
			for range 3 {
				status.BaseOID = "base-two"
				mustDo(t, f.Service.publishReviewConflict(ctx, string(target.ID), status))
				f.Service.forwardInboxToTodos(ctx)
				f.sweep(t, time.Now().Add(time.Minute))
			}
			if got := f.sent(); len(got) != 1 {
				t.Fatalf("same head redelivered: %v", got)
			}
		})
	}
}

func TestReviewConflictInboxDedupAndForward(t *testing.T) {
	ctx := context.Background()
	h := newInboxHub(t)
	s, f := h.Service, h.f
	task := agentTask(t, s, f)
	const url = "https://github.com/example/repo/pull/303"
	setTodoPRURL(s, url, task)
	f.setSessions("box", proto.Session{SessionID: "sec00001", MachineID: "box", Cwd: "/code/desk", Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now()})
	status := TodoPRStatus{URL: url, Title: "Review conflict", State: "open", Own: true, Conflicts: true, HeadOID: "head-one", BaseOID: "base-one", CheckedAt: time.Now()}
	before := len(sentToAgent(f))
	// Ingestion works with forwarding off; it must never opt the owner in.
	mustDo(t, s.publishReviewConflict(ctx, task.ID, status))
	if len(openItems(h)) != 1 {
		t.Fatalf("want one durable conflict item, got %d", len(openItems(h)))
	}
	item := openItems(h)[0]
	for _, want := range []string{url, "head-one", "base-one"} {
		if !strings.Contains(item.Context, want) {
			t.Fatalf("missing evidence %q in %q", want, item.Context)
		}
	}
	if len(sentToAgent(f)) != before {
		t.Fatal("forwarded while disabled")
	}
	turnInboxTodoForwardOn(t, s)
	s.forwardInboxToTodos(ctx)
	if got := len(sentToAgent(f)) - before; got != 1 {
		t.Fatalf("want one Agent wake via existing forwarding, got %d", got)
	}
	// Repeated polls, a changed base tip and recovery to this same head cannot repeat.
	for range 3 {
		status.BaseOID = "base-two"
		mustDo(t, s.publishReviewConflict(ctx, task.ID, status))
	}
	s.forwardInboxToTodos(ctx)
	if len(openItems(h)) != 1 || len(sentToAgent(f))-before != 1 {
		t.Fatal("duplicate event or wake")
	}
	// Receipt survives the service's in-memory Inbox forgetting the activity.
	s.inbox.Hold()
	s.inbox.Drop(item.ID)
	s.inbox.Release()
	mustDo(t, s.publishReviewConflict(ctx, task.ID, status))
	if len(openItems(h)) != 0 {
		t.Fatal("forgotten activity was synthesized again")
	}
	// A new head after resolving conflicts can raise its own notification.
	status.Conflicts = false
	mustDo(t, s.publishReviewConflict(ctx, task.ID, status))
	status.Conflicts = true
	status.HeadOID = "head-two"
	mustDo(t, s.publishReviewConflict(ctx, task.ID, status))
	if len(openItems(h)) != 1 {
		t.Fatal("new head did not generate an event")
	}
}

func TestReviewConflictInboxScope(t *testing.T) {
	for _, tc := range []string{"not-owned", "closed-pr", "clean", "unknown-head", "unknown-base", "unbound", "closed-task"} {
		t.Run(tc, func(t *testing.T) {
			h := newInboxHub(t)
			task := agentTask(t, h.Service, h.f)
			const url = "https://github.com/example/repo/pull/304"
			setTodoPRURL(h.Service, url, task)
			st := TodoPRStatus{URL: url, State: "open", Own: true, Conflicts: true, HeadOID: "head", BaseOID: "base", CheckedAt: time.Now()}
			switch tc {
			case "not-owned":
				st.Own = false
			case "closed-pr":
				st.State = "closed"
			case "clean":
				st.Conflicts = false
			case "unknown-head":
				st.HeadOID = ""
			case "unknown-base":
				st.BaseOID = ""
			case "unbound":
				st.URL = "https://github.com/example/repo/pull/305"
			case "closed-task":
				h.Service.todos.mu.Lock()
				now := time.Now()
				h.Service.todos.todos[task.ID].DoneAt = &now
				h.Service.todos.mu.Unlock()
			}
			mustDo(t, h.Service.publishReviewConflict(context.Background(), task.ID, st))
			if len(openItems(h)) != 0 {
				t.Fatal("out-of-scope notification")
			}
		})
	}
}

func TestGitHubConflictObservationIncludesOwnerAndBase(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/example/repo/pulls/304":
			fmt.Fprint(w, `{"state":"open","mergeable":false,"mergeable_state":"dirty","user":{"login":"owner"},"head":{"sha":"head"},"base":{"sha":"base"}}`)
		case "/user":
			fmt.Fprint(w, `{"login":"owner"}`)
		case "/repos/example/repo/pulls/304/reviews":
			fmt.Fprint(w, `[]`)
		case "/repos/example/repo/commits/head/status":
			fmt.Fprint(w, `{"total_count":0}`)
		case "/repos/example/repo/commits/head/check-runs":
			fmt.Fprint(w, `{"check_runs":[]}`)
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.Error(w, "unexpected", 404)
		}
	}))
	defer srv.Close()
	st, err := (githubForge{base: srv.URL, client: srv.Client()}).PRStatus(context.Background(), "example/repo", 304)
	mustDo(t, err)
	if !st.Own || !st.Conflicts || st.BaseOID != "base" || st.HeadOID != "head" {
		t.Fatalf("incomplete conflict observation: %+v", st)
	}
}

func TestReviewConflictStatusClaimUsesInboxWithoutSecondWake(t *testing.T) {
	st := newInboxMemStore()
	session := proto.Session{SessionID: "agent-one", MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now()}
	s, f, task := newBoundPRTask(t, st, session)
	in := newFakeInbox()
	f.inbox, in.svc = in, s
	turnInboxTodoForwardOn(t, s)
	turnPREventsRouteOn(t, s)
	before := len(sentToAgent(f))
	status := TodoPRStatus{URL: task.PRURL, State: "open", Own: true, Conflicts: true, HeadOID: "head-one", BaseOID: "base-one", CheckedAt: time.Now()}
	mustDo(t, s.applyPRStatus(context.Background(), task, status))
	s.inbox.forwarding.Lock()
	s.inbox.forwarding.Unlock()
	s.forwardInboxToTodos(context.Background())
	s.inbox.Hold()
	count := len(s.inbox.look().Items())
	s.inbox.Release()
	if count != 1 {
		t.Fatalf("status claim generated %d Inbox items, want 1", count)
	}
	if got := len(sentToAgent(f)) - before; got != 1 {
		t.Fatalf("conflict generated %d Agent wakes, want exactly 1", got)
	}
	if _, ok := pendingPRConflict(s, task.ID); ok {
		t.Fatal("legacy conflict wake duplicates Inbox routing")
	}
	mustDo(t, s.applyPRStatus(context.Background(), task, status))
	s.forwardInboxToTodos(context.Background())
	if got := len(sentToAgent(f)) - before; got != 1 {
		t.Fatalf("replayed observation generated %d wakes", got)
	}
	for i, clean := range []bool{true, false, false} {
		status.CheckedAt = status.CheckedAt.Add(time.Second)
		status.Conflicts, status.Mergeable = !clean, clean
		status.BaseOID = fmt.Sprintf("base-%d", i)
		mustDo(t, s.applyPRStatus(t.Context(), todoNow(s, task.ID), status))
		s.forwardInboxToTodos(t.Context())
	}
	if got := len(sentToAgent(f)) - before; got != 2 {
		t.Fatalf("same head after verified resolution: got %d wakes, want 2", got)
	}
}

func TestReviewConflictInboxRetriesFailedPersistence(t *testing.T) {
	h := newInboxHub(t)
	task := agentTask(t, h.Service, h.f)
	const url = "https://github.com/example/repo/pull/306"
	setTodoPRURL(h.Service, url, task)
	status := TodoPRStatus{URL: url, State: "open", Own: true, Conflicts: true, HeadOID: "head", BaseOID: "base", CheckedAt: time.Now()}
	mustDo(t, h.Service.inboxReady(context.Background()))
	h.st.imu.Lock()
	h.st.down = fmt.Errorf("database unavailable")
	h.st.imu.Unlock()
	if err := h.Service.publishReviewConflict(context.Background(), task.ID, status); err == nil {
		t.Fatal("failed write was acknowledged")
	}
	if len(openItems(h)) != 0 {
		t.Fatal("failed item was not rolled back")
	}
	h.st.imu.Lock()
	h.st.down = nil
	h.st.imu.Unlock()
	mustDo(t, h.Service.publishReviewConflict(context.Background(), task.ID, status))
	if len(openItems(h)) != 1 {
		t.Fatal("failed write could not be retried")
	}
}

type conflictFactsHost struct{ facts TodoPRStatus }

func (conflictFactsHost) Name() string { return "Another forge" }
func (conflictFactsHost) ReviewStatus(context.Context, string) (repository.ReviewStatus, error) {
	panic("state-only method should not run")
}
func (h conflictFactsHost) ReviewFacts(context.Context, string) (TodoPRStatus, error) {
	return h.facts, nil
}
func TestReviewConflictProviderFactsSeam(t *testing.T) {
	want := TodoPRStatus{State: "open", Own: true, Conflicts: true, HeadOID: "h", BaseOID: "b"}
	got, err := otherPRStatus(context.Background(), conflictFactsHost{want}, "https://gitlab.com/example/repo/-/merge_requests/7")
	if err != nil || got != want {
		t.Fatalf("provider facts lost: %+v %v", got, err)
	}
}

func TestParkedTaskSkipsResolvedReviewConflict(t *testing.T) {
	ctx := t.Context()
	s, f, task := newBoundPRTask(t, newInboxMemStore(), proto.Session{MachineID: "box", SessionID: "worker", Status: proto.StatusIdle, State: proto.StateIdle, Agent: "claude", Cwd: "/code/app"})
	forwardInbox(t, s, f, nil)
	f.setSessions("box", proto.Session{MachineID: "box", SessionID: "conv1", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle})
	s.inbox.forwarding.Lock()
	defer s.inbox.forwarding.Unlock()
	at := time.Now().UTC().Add(-time.Minute)
	st := TodoPRStatus{URL: task.PRURL, State: "open", Own: true, Conflicts: true, HeadOID: "old-head", BaseOID: "base", CheckedAt: at}
	mustDo(t, s.applyPRStatus(ctx, task, st))
	id := connectorInboxItemID("github", "review-conflict:"+task.PRURL+"@"+st.HeadOID, st.HeadOID)
	if it, ok := s.inbox.Live(id); !ok || !it.Open() || it.TodoForward != nil {
		t.Fatal("expected an unsent conflict")
	}
	st.HeadOID, st.Conflicts, st.CheckedAt = "new-head", false, at.Add(time.Second)
	mustDo(t, s.applyPRStatus(ctx, todoNow(s, task.ID), st))
	s.todos.mu.Lock()
	s.todos.todos[task.ID].Supervision = &Supervision{Supervisor: "conv1", State: reviewParked, Reviews: []TaskReview{{At: at.Add(2 * time.Second), Verdict: reviewParked, WaitingOn: parkExternalEvent}}}
	s.todos.mu.Unlock()
	s.forwardInboxToTodos(ctx)
	if hasFallbackDelivery(s, f, "conv1", id) {
		t.Fatal("resolved conflict reached parked supervisor")
	}
}

func TestDeploymentSkipOlderThanRecordedHead(t *testing.T) {
	s, f, _, task := prForwardHub(t, nil)
	const url = "https://github.com/example/repo/pull/777"
	at := time.Now().UTC()
	s.todos.mu.Lock()
	s.todos.todos[task.ID].PRStatus = &TodoPRStatus{URL: url, State: "open", Own: true, HeadOID: strings.Repeat("b", 40), CheckedAt: at}
	s.todos.mu.Unlock()
	r := w.DeploymentFailure{Batch: "batch-one", Log: "example.log", Skip: &w.DeploymentSkip{CanonicalURL: url, Head: strings.Repeat("a", 40), Reason: w.DeploymentMainConflict, ObservedAt: at.Add(-time.Minute).Format(time.RFC3339Nano)}}
	s.inbox.forwarding.Lock()
	defer s.inbox.forwarding.Unlock()
	before := len(sentToAgent(f))
	if state, err := s.publishDeploymentSkip(t.Context(), r, at); err != nil || state != "inbox_recorded" {
		t.Fatalf("publish: %q %v", state, err)
	}
	s.forwardInboxToTodos(t.Context())
	if n := len(sentToAgent(f)) - before; n != 0 {
		t.Fatalf("late deployment skip for head A woke worker %d time(s) after head B", n)
	}
}

func storedConflict(t *testing.T, f externalRoutingFixture, head string) InboxItem {
	t.Helper()
	var matches []InboxItem
	mustDo(t, f.store.InboxItems(t.Context(), time.Time{}, func(raw []byte) error {
		var it InboxItem
		if err := json.Unmarshal(raw, &it); err != nil {
			return err
		}
		if it.Kind == "review_conflict" && it.Last == head {
			matches = append(matches, it)
		}
		return nil
	}))
	if len(matches) != 1 {
		t.Fatalf("stored conflict count = %d, want 1", len(matches))
	}
	return matches[0]
}
