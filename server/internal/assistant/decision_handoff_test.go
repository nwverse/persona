package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// agentPair is one machine/session association of a to-do's Agent.
type agentPair struct {
	machine string
	session string
}

func activeAgentPairs(t todobook.Todo) []agentPair {
	var pairs []agentPair
	for _, a := range t.Agents {
		if a.Active() && a.MachineID != "" && a.SessionID != "" {
			pairs = append(pairs, agentPair{a.MachineID, a.SessionID})
		}
	}
	return pairs
}

func (p agentPair) in(peers []agentPair) bool {
	for _, q := range peers {
		if q == p {
			return true
		}
	}
	return false
}

// A plan handoff starts a new Agent on the same to-do while its owner decision is still the live round. The start
// transition must not invalidate that round: the answer is recorded and goes to the Agent that now does the work.
func TestDecisionAnswerSurvivesAgentHandoff(t *testing.T) {
	for _, option := range []string{"Wait for Monday", "Ship Friday"} { // own option and the recommendation's claim path
		t.Run(option, func(t *testing.T) {
			st, s, f, todo, asked, replacement, oldPairs, sentBefore := handoffDecisionTask(t)
			rec := answerDecisionOption(s, todo.ID, asked.AskedAt, option)
			if rec.Code != http.StatusOK {
				t.Fatalf("answer after handoff: %d %s", rec.Code, rec.Body.String())
			}
			rows, err := st.ListTodoDecisions(context.Background(), todo.ID, false)
			if err != nil || len(rows) != 1 || rows[0].Choice != option {
				t.Fatalf("answer not recorded on the to-do: %+v, %v", rows, err)
			}
			sentTo, oldSent := splitAnswerSends(f, sentBefore, option, replacement, oldPairs)
			if len(sentTo) != 1 {
				t.Fatalf("answer was relayed %d time(s) to replacement %s: %+v", len(sentTo), replacement.session, sentTo)
			}
			if len(oldSent) != 0 {
				t.Fatalf("answer was also sent to the predecessor %s: %+v", oldPairs, oldSent)
			}
		})
	}
}

// splitAnswerSends copies the sends after sentBefore under the fake lock and splits the answer's sends to the new pair
// from any sent to the predecessors, matching the answer text rather than startup traffic.
func splitAnswerSends(f *fakeHub, sentBefore int, answer string, replacement agentPair, oldPairs []agentPair) (replaced, predecessors []map[string]any) {
	oldSessions := map[string]bool{}
	for _, p := range oldPairs {
		oldSessions[p.session] = true
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, msg := range f.agentSent[sentBefore:] {
		text, _ := msg["text"].(string)
		if !strings.Contains(text, answer) {
			continue
		}
		sid, _ := msg["session_id"].(string)
		switch {
		case sid == replacement.session:
			replaced = append(replaced, msg)
		case oldSessions[sid]:
			predecessors = append(predecessors, msg)
		}
	}
	return replaced, predecessors
}

// handoffDecisionTask raises a decision and performs a real continues handoff, returning the replacement pair.
func handoffDecisionTask(t *testing.T) (st *db.DB, s *Service, f *fakeHub, todo todobook.Todo, asked acceptance.Ask, replacement agentPair, oldPairs []agentPair, sentBefore int) {
	t.Helper()
	st = todoTestDB(t)
	s, f, todos := newBatchDecisionEnvForStore(t, st)
	todo = todos[0]
	raiseDecision(t, s, f, todo, todos, releaseDecision())
	asked, ok := s.accept.Ask(todo.ID)
	if !ok || asked.AskedAt.IsZero() {
		t.Fatal("the decision ask did not open")
	}
	before, err := st.ReadTodoState(context.Background(), todo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if before.State.ExecutionState != "waiting_owner" || before.State.AskID == "" {
		t.Fatalf("decision was not persisted as the current owner ask: %+v", before.State)
	}
	oldPairs = activeAgentPairs(todoNow(s, todo.ID))
	if len(oldPairs) != 1 {
		t.Fatalf("expected exactly the predecessor agent before continues, got %+v", oldPairs)
	}
	oldSet := make(map[[2]string]struct{}, len(oldPairs))
	for _, p := range oldPairs {
		oldSet[[2]string{p.machine, p.session}] = struct{}{}
	}
	// List the real predecessor as stopped, as a continuation requires, instead of a hardcoded session id.
	f.setSessions(oldPairs[0].machine, proto.Session{SessionID: oldPairs[0].session, MachineID: oldPairs[0].machine,
		Cwd: "/code/app", Agent: "claude", Status: proto.StatusInterrupted, State: proto.StateUnread, UpdatedAt: time.Now()})

	// Block the replacement start once it reaches the node, so the old association snapshot can be taken before the
	// new member is linked. Release before waiting; never leave the start blocked.
	startEntered := make(chan struct{}, 1)
	releaseStart := make(chan struct{})
	f.beforeNodeCall(DeviceSessionStart, func(ctx context.Context, _ DeviceCall) error {
		select {
		case startEntered <- struct{}{}:
		default:
		}
		select {
		case <-releaseStart:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	sentBefore = func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.agentSent)
	}()
	if _, err := s.toolTaskPlan(context.Background(), "conv1", continuesArgs(todo.ID)); err != nil {
		close(releaseStart)
		t.Fatalf("continues: %v", err)
	}
	select {
	case <-startEntered:
	case <-time.After(15 * time.Second):
		close(releaseStart)
		t.Fatal("the replacement agent start did not reach the node")
	}
	oldSnapshot := activeAgentPairs(todoNow(s, todo.ID))
	if _, _, ready := replacementAgent(todoNow(s, todo.ID), oldSet); ready {
		t.Fatalf("handoff accepted predecessor %+v as the replacement; snapshot %+v", oldSnapshot, oldSnapshot)
	}
	close(releaseStart)
	f.beforeNodeCall(DeviceSessionStart, nil)
	replacement = waitReplacementAgent(t, s, todo.ID, oldSet)
	if replacement.in(oldSnapshot) {
		t.Fatalf("handoff accepted predecessor %+v as the replacement; snapshot %+v", replacement, oldSnapshot)
	}
	f.mu.Lock()
	f.sessions[replacement.machine] = []proto.Session{{SessionID: replacement.session, MachineID: replacement.machine, Cwd: "/code/app", Agent: "claude",
		Status: proto.StatusIdle, State: proto.StateUnread, UpdatedAt: time.Now()}}
	f.mu.Unlock()
	after, err := st.ReadTodoState(context.Background(), todo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.State.RunEpoch != before.State.RunEpoch+1 {
		t.Fatalf("handoff did not advance the run epoch: before %d after %d", before.State.RunEpoch, after.State.RunEpoch)
	}
	return st, s, f, todo, asked, replacement, oldPairs, sentBefore
}

func TestDecisionTextAnswerAfterHandoff(t *testing.T) {
	st, s, f, todo, asked, replacement, oldPairs, sentBefore := handoffDecisionTask(t)
	askID := projection.DecisionAskID(asked.AskedAt)
	body, _ := json.Marshal(map[string]string{"text": "Wait until Monday and then deploy"})
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+todo.ID+"/asks/"+url.PathEscape(askID)+"/answer", strings.NewReader(string(body)))
	ownerAppHeaders(r)
	s.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("text answer after handoff: %d %s", rec.Code, rec.Body.String())
	}
	rows, err := st.ListTodoDecisions(context.Background(), todo.ID, false)
	if err != nil || len(rows) != 1 || rows[0].Choice != "Wait until Monday and then deploy" {
		t.Fatalf("text answer not recorded: %+v, %v", rows, err)
	}
	replaced, predecessors := splitAnswerSends(f, sentBefore, "Wait until Monday and then deploy", replacement, oldPairs)
	if len(replaced) != 1 {
		t.Fatalf("text answer reached the replacement %d time(s): %+v", len(replaced), replaced)
	}
	if len(predecessors) != 0 {
		t.Fatalf("text answer also reached the predecessor: %+v", predecessors)
	}
}

// A genuinely superseded round is still refused, but the accept route answers like the asks route: 409 ask_stale with
// the current row, so the web card reconciles itself instead of showing a retryable delivery failure.
func TestStaleDecisionAcceptReturnsConflictWithRow(t *testing.T) {
	st := todoTestDB(t)
	s, f, todos := newBatchDecisionEnvForStore(t, st)
	todo := todos[0]
	raiseDecision(t, s, f, todo, todos, releaseDecision())
	asked, _ := s.accept.Ask(todo.ID)
	if _, _, err := s.updateSupervision(context.Background(), todo.ID, func(v *todobook.Supervision) bool {
		v.State = todobook.ReviewRework
		v.Reviews = append(v.Reviews, todobook.TaskReview{At: time.Now().UTC(), Verdict: todobook.ReviewRework, Note: "new work"})
		return true
	}); err != nil {
		t.Fatal(err)
	}
	s.supersedeDecision(context.Background(), todo.ID, "superseded by rework")

	rec := answerDecisionOption(s, todo.ID, asked.AskedAt, "Wait for Monday")
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale answer: got %d, want 409: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["code"] != "ask_stale" || body["delivered"] != "none" || body["todo"] == nil {
		t.Fatalf("stale conflict did not carry the current row: %s", rec.Body.String())
	}
}

// While a plan takeover is starting, its predecessor links are already released. A decision answer must wait for
// that start and then use the Agent it brought up, not start a successor or give up immediately.
func TestDecisionRelayWaitsForOngoingHandoff(t *testing.T) {
	st := todoTestDB(t)
	s, f, todos := newBatchDecisionEnvForStore(t, st)
	todo := todos[0]
	raiseDecision(t, s, f, todo, todos, releaseDecision())
	hold, err := s.claimTodoTakeover(todo.ID)
	mustDo(t, err)
	start, claimed := s.tasks.starts.Claim(todo.ID)
	if claimed {
		t.Fatal("message missed the takeover")
	}
	replacement := proto.Session{MachineID: "box", SessionID: "s-handoff", Cwd: "/code/app", Agent: "claude"}
	result := make(chan error, 1)
	go func() {
		_, err := s.routeAfterStart(context.Background(), todo.Origin, todo.ID,
			"Wait for Monday", routedRelay, "Wait for Monday", nil, start)
		result <- err
	}()
	f.setSessions("box", replacement)
	mustDo(t, s.linkTodoAgent(t.Context(), todo.ID, replacement.MachineID, replacement.SessionID, todo.Title, replacement.Cwd, replacement.Agent))
	s.tasks.starts.Finish(hold, proto.Session{}, false)
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("relay after the handoff start: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the relay did not resume after the handoff start")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.agentSent) == 0 || f.agentSent[len(f.agentSent)-1]["session_id"] != replacement.SessionID {
		t.Fatalf("the waiting relay did not reach %s: %+v", replacement.SessionID, f.agentSent)
	}
}

func answerDecisionOption(s *Service, id string, askedAt time.Time, option string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{"asked_at": askedAt.UTC().Format(timeKeyLayout), "option": option})
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+id+"/accept", strings.NewReader(string(body)))
	ownerAppHeaders(r)
	s.ServeHTTP(rec, r)
	return rec
}

// replacementAgent reports the single active new member of a handoff to-do once every predecessor in old has become
// inactive. It is the shared predicate of the wait and the old-snapshot assertion.
func replacementAgent(td todobook.Todo, old map[[2]string]struct{}) (machine, session string, ready bool) {
	active := 0
	for _, a := range td.Agents {
		if !a.Active() {
			continue
		}
		if _, isOld := old[[2]string{a.MachineID, a.SessionID}]; isOld {
			return "", "", false // a predecessor is still active
		}
		if a.MachineID == "" || a.SessionID == "" || a.StartError != "" {
			return "", "", false
		}
		active++
		machine, session = a.MachineID, a.SessionID
	}
	if active != 1 {
		return "", "", false
	}
	return machine, session, true
}

func waitReplacementAgent(t *testing.T, s *Service, id string, old map[[2]string]struct{}) agentPair {
	t.Helper()
	var replacement agentPair
	waitFor(t, "the replacement Agent on "+id, func() bool {
		machine, session, ready := replacementAgent(todoNow(s, id), old)
		if !ready {
			return false
		}
		replacement = agentPair{machine, session}
		return true
	})
	return replacement
}

// newBatchDecisionEnvForStore starts one supervised task on the caller's database.
func newBatchDecisionEnvForStore(t *testing.T, st *db.DB) (*Service, *fakeHub, []todobook.Todo) {
	t.Helper()
	s, f := newQuietServiceOn(t, st)
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	f.judge = `{"verdict":"done","reason":"Ready for a decision."}`
	// The box device exists for the Agent start; its predecessor row is listed from the real association by the
	// caller, rather than a hardcoded session id.
	f.setSessions("box")
	args, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
		"title": "Handoff decision", "prompt": "Implement the handoff.", "machine": "box", "cwd": "/code/app",
		"readonly": true, "why": "The example project is here.", "done_when": []string{"Tests pass"}, "expect_minutes": 30,
	}}})
	if _, err := s.toolTaskPlan(context.Background(), "conv1", args); err != nil {
		t.Fatal(err)
	}
	var id string
	waitFor(t, "the first agent link", func() bool {
		for todoID, td := range todoRowsForTest(s) {
			if len(td.Agents) == 1 {
				id = todoID
				return true
			}
		}
		return false
	})
	return s, f, []todobook.Todo{todoNow(s, id)}
}
