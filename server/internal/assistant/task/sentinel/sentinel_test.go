package sentinel

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/quiet"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A resumedAgent is one guarded resume of a stopped Agent the component asked its Host for.
type resumedAgent struct {
	session, prompt, msgID string
}

// fakeHost is the component's Host on the platform's fake base: an in-memory store, a machine that takes session.send,
// and the settings, flags, resumes and signals of the supervision.
type fakeHost struct {
	*platformtest.FakeBase

	stopping   atomic.Bool
	onStopping func() // runs after each read of stopping, before the component sees the value (nil: none)
	beforeSend func() // runs in each session.send before it is accepted (nil: none)
	failSend   error  // each session.send fails with it
	resumeErr  error  // each guarded resume is refused with it

	mu        sync.Mutex
	enabled   *bool // the saved switch; nil: never set
	maxNudges *int  // the saved cap; nil: never set
	sent      []map[string]any
	resumed   []resumedAgent
	signals   []supervisequeue.Signal
}

var _ Host = (*fakeHost)(nil)

func (f *fakeHost) SentinelConfig(context.Context) (enabled bool, maxNudges int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.enabled == nil || *f.enabled, MaxNudges(f.maxNudges)
}

func (f *fakeHost) Stopping() bool {
	stopping := f.stopping.Load()
	if f.onStopping != nil {
		f.onStopping()
	}
	return stopping
}

func (f *fakeHost) ReporterStopped(context.Context, string) bool { return false }

func (f *fakeHost) ResumeStoppedTaskAgent(_ context.Context, _ todobook.Todo, target proto.Session, prompt, msgID string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resumed = append(f.resumed, resumedAgent{session: target.SessionID, prompt: prompt, msgID: msgID})
	return target.SessionID, f.resumeErr
}

func (f *fakeHost) EmitSignal(g supervisequeue.Signal) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.signals = append(f.signals, g)
}

// takeCall is the machine's side: it accepts a session.send and refuses any other call.
func (f *fakeHost) takeCall(_ context.Context, machine, method string, params any) (any, error) {
	if machine != "box" || method != assistantwire.DeviceSessionSend {
		return nil, errors.New("unexpected call " + machine + " " + method)
	}
	if f.beforeSend != nil {
		f.beforeSend()
	}
	if f.failSend != nil {
		return nil, f.failSend
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, params.(map[string]any))
	return map[string]any{}, nil
}

// newSentinelRecovery builds the component on an in-memory store and a real turn ledger and judging gate, with an open
// supervised task, and no spacing between nudges, so that the durable recovery budget persists across the classify and
// watch steps.
func newSentinelRecovery(t *testing.T) (*Component, *fakeHost, todobook.Todo) {
	t.Helper()
	f := &fakeHost{FakeBase: platformtest.NewBase(t)}
	f.HandleCalls(f.takeCall)
	judging := &roundbind.Judging{}
	ledger := turns.New(func() roundbind.RoundStore { return f.Store() }, judging, &roundbind.RecoverGate{}, &quiet.Book{},
		func(string) {}, f.Logf, func(string) time.Time { return time.Time{} }, func(string) int { return 1 },
		func(machine string) string { return machine })
	s := New(ledger, judging, f)
	s.gap = 0
	// The R6 offload runs nudge deliveries on worker goroutines; every sentinel test must let those settle before the
	// fixture is torn down.
	t.Cleanup(func() { waitSentinelNudgeWorkers(t, s) })
	return s, f, todobook.Todo{
		ID: "todo1", Title: "Fix the login crash", Origin: "conv1",
		Agents:      []todobook.TodoAgent{{MachineID: "box", SessionID: "s1", Agent: "claude"}},
		Supervision: &todobook.Supervision{Supervisor: "conv1", DoneWhen: []string{"The pull request is merged"}},
	}
}

// waitSentinelNudgeWorkers waits for all off-sweep sentinel nudge deliveries to finish their accounting.
func waitSentinelNudgeWorkers(t *testing.T, s *Component) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		s.WaitInflight()
		close(done)
	}()
	waitClosed(t, done, "a sentinel recovery nudge worker to finish")
}

func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func failIf(t *testing.T, failed bool, format string, args ...any) {
	t.Helper()
	if failed {
		t.Fatalf(format, args...)
	}
}

// sweep is one supervision tick for one task, as the root's superviseWatch runs it: the budget is loaded afresh.
func sweep(s *Component, t todobook.Todo, agents []proto.Session, reachable bool, now time.Time) {
	ctx := context.Background()
	s.StartSweep(ctx).Plan(ctx, t, agents, reachable, now)
}

// sentToAgent is the text of each session.send the machine accepted.
func sentToAgent(f *fakeHost) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, p := range f.sent {
		out = append(out, p["text"].(string))
	}
	return out
}

// lastAgentSentParams returns the most recent session.send params the machine accepted.
func lastAgentSentParams(f *fakeHost) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sent) == 0 {
		return nil
	}
	return f.sent[len(f.sent)-1]
}

func resumedAgents(f *fakeHost) []resumedAgent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]resumedAgent(nil), f.resumed...)
}

// sentinelInFlight says whether the component tracks a running nudge delivery of the task.
func sentinelInFlight(s *Component, todoID string) bool {
	s.sentinelInflightMu.Lock()
	defer s.sentinelInflightMu.Unlock()
	_, busy := s.sentinelInflight[todoID]
	return busy
}

// sentinelTestAgents is the stopped, reachable task agent the planner expects.
func sentinelTestAgents() []proto.Session {
	return []proto.Session{{SessionID: "s1", MachineID: "box", Agent: "claude", Status: proto.StatusDone, State: proto.StateUnread}}
}

func sentinelBudget(t *testing.T, s *Component) sentinelRecoveryDoc {
	t.Helper()
	return s.loadSentinelRecovery(context.Background())
}

// sentinelEscalations are the interrupted escalations the component emitted. The cap branch emits synchronously, so
// the exactly-once count is observed directly, without waiting.
func sentinelEscalations(f *fakeHost) []supervisequeue.Signal {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []supervisequeue.Signal
	for _, g := range f.signals {
		if g.Kind == supervisequeue.SigInterrupted && strings.Contains(g.Detail, "No response requested.") {
			out = append(out, g)
		}
	}
	return out
}

// requireOneEscalation requires exactly one interrupted escalation, for the task's episode and its Agent, whose detail
// has want. It returns the detail.
func requireOneEscalation(t *testing.T, f *fakeHost, todoID, episode, want string) string {
	t.Helper()
	got := sentinelEscalations(f)
	if len(got) != 1 {
		t.Fatalf("escalation emitted %d times, want exactly 1: %+v", len(got), got)
	}
	g := got[0]
	if g.Todo != todoID || g.Key != "sentinel-recovery-exhausted@"+episode || g.Machine != "box" || g.Session != "s1" {
		t.Fatalf("escalation = %+v, want todo %s, episode %s, agent box/s1", g, todoID, episode)
	}
	if !strings.Contains(g.Detail, want) {
		t.Fatalf("escalation detail = %q, want it to have %q", g.Detail, want)
	}
	return g.Detail
}

// The classifier hook records a pending episode and the watch planner sends the first bounded nudge through the
// supervised-task send path, with the stable marker and a durable attempt count.
func TestSentinelRecoverySendsBoundedNudge(t *testing.T) {
	s, f, todo := newSentinelRecovery(t)
	ctx := context.Background()
	failIf(t, !s.NoteTurn(ctx, todo, time.Now()), "NoteTurn should own the sentinel turn for an open supervised task")
	doc := sentinelBudget(t, s)
	ep := doc[todo.ID]
	failIf(t, !ep.Pending || ep.Attempts != 0, "episode after classify = %+v, want pending attempts 0", ep)

	sweep(s, todo, sentinelTestAgents(), true, time.Now())

	// The delivery runs on an off-sweep worker (#19627 ARK R6 P2); wait for its durable accounting.
	waitSentinelNudgeWorkers(t, s)
	sent := sentToAgent(f)
	failIf(t, len(sent) != 1, "resume nudges to the agent = %v, want 1", sent)
	if !strings.Contains(sent[0], taskapp.SentinelRecoveryMarker) || !strings.Contains(sent[0], "No response requested.") {
		t.Fatalf("nudge prompt missing marker/sentinel: %q", sent[0])
	}
	ep = sentinelBudget(t, s)[todo.ID]
	failIf(t, ep.Attempts != 1 || ep.Pending, "episode after nudge = %+v, want attempts 1 pending false", ep)
	failIf(t, len(f.signals) != 0, "escalation before budget exhausted: %+v", f.signals)
}

// At the cap, another pending sentinel produces exactly one user-level interrupted escalation and no further nudge.
func TestSentinelRecoveryEscalatesOnceAtCap(t *testing.T) {
	s, f, todo := newSentinelRecovery(t)
	ctx := context.Background()
	_, cap := f.SentinelConfig(ctx)

	doc := sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "orig-work", WorkKey: "orig-work", Attempts: cap, Pending: true,
	}}
	s.saveSentinelRecovery(ctx, doc)

	sweep(s, todo, sentinelTestAgents(), true, time.Now())

	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("at cap the planner must not send another nudge, got %d", len(sent))
	}
	requireOneEscalation(t, f, todo.ID, "orig-work", "No response requested.")
	// A repeated sweep with the escalated flag must not re-emit: the doc was persisted with Escalated by the cap
	// branch above and the repeat entry returns before queueing a signal.
	sweep(s, todo, sentinelTestAgents(), true, time.Now())
	requireOneEscalation(t, f, todo.ID, "orig-work", "No response requested.")
	failIf(t, !sentinelBudget(t, s)[todo.ID].Escalated, "episode should be marked escalated durably")
}

// Eligibility negatives: a task already waiting for review clears the episode; a working agent is not nudged.
func TestSentinelRecoveryEligibility(t *testing.T) {
	s, f, todo := newSentinelRecovery(t)
	ctx := context.Background()

	todo.Supervision.State = todobook.ReviewPending
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{EpisodeKey: "w", Pending: true}})
	sweep(s, todo, sentinelTestAgents(), true, time.Now())
	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("pending-review task must not be nudged: %v", sent)
	}
	if got := sentinelBudget(t, s); len(got) != 0 {
		t.Fatalf("pending-review episode should be cleared, got %+v", got)
	}

	s2, f2, todo2 := newSentinelRecovery(t)
	s2.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo2.ID: sentinelEpisode{EpisodeKey: "w", Pending: true}})
	working := []proto.Session{{SessionID: "s1", MachineID: "box", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking}}
	sweep(s2, todo2, working, true, time.Now())
	if sent := sentToAgent(f2); len(sent) != 0 {
		t.Fatalf("working agent must not be nudged: %v", sent)
	}
}

// With the feature explicitly switched off, the classifier hook declines and the planner no-ops (historical behavior).
func TestSentinelRecoveryDisabled(t *testing.T) {
	s, f, todo := newSentinelRecovery(t)
	ctx := context.Background()
	off := false
	f.enabled = &off
	failIf(t, s.Enabled(ctx), "sentinel recovery should be disabled by the setting")
	failIf(t, s.NoteTurn(ctx, todo, time.Now()), "NoteTurn must decline when the feature is off")
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{EpisodeKey: "w", Pending: true}})
	sweep(s, todo, sentinelTestAgents(), true, time.Now())
	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("disabled planner must not send nudges: %v", sent)
	}
}

// A delayed first nudge whose originating turn has been superseded by a newer, non-sentinel judged turn is dropped
// (the stale prompt must not be sent) and the episode is cleared (review P3).
func TestSentinelRecoveryDropsStaleArmedNudge(t *testing.T) {
	s, f, todo := newSentinelRecovery(t)
	ctx := context.Background()
	oldWork := time.Now().Add(-time.Hour).UTC()
	newWork := time.Now().UTC()
	// Seed the stored ledger with a newer turn judged as a normal (non-sentinel) outcome; the next lookup loads it.
	if err := f.Store().PutSetting(ctx, turns.Key, turns.TaskTurnsDoc{Turns: map[string]turns.TaskTurn{todo.ID: {
		State:  turns.Done,
		Work:   newWork,
		Judged: &turns.TurnJudged{Check: turns.TaskDoneCheck{Verdict: "not_done"}},
	}}}); err != nil {
		t.Fatal(err)
	}
	doc := sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: oldWork.Format(time.RFC3339Nano), WorkKey: oldWork.Format(time.RFC3339Nano), Pending: true,
	}}
	s.saveSentinelRecovery(ctx, doc)

	sweep(s, todo, sentinelTestAgents(), true, time.Now())

	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("stale armed nudge must not be sent after a newer non-sentinel turn, got %v", sent)
	}
	if got := sentinelBudget(t, s); len(got) != 0 {
		t.Fatalf("stale episode should be cleared, got %+v", got)
	}
}

// Round-2 ARK P2: with multiple agents, a busy sibling (working / needs-you) must block the nudge entirely rather
// than let pickTaskAgent route the automatic instruction into the active/owner-waiting session; when all are settled
// the nudge is sent directly to the most recently updated idle target.
func TestSentinelRecoveryMultiAgentTargeting(t *testing.T) {
	s, f, todo := newSentinelRecovery(t)
	ctx := context.Background()
	old := time.Now().Add(-time.Minute)
	newer := time.Now()

	// One working sibling + one idle: the guard waits, no send.
	busy := []proto.Session{
		{SessionID: "s1", MachineID: "box", Agent: "claude", Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: old},
		{SessionID: "s2", MachineID: "box", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: newer},
	}
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{EpisodeKey: "ep", WorkKey: "w", Pending: true}})
	sweep(s, todo, busy, true, time.Now())
	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("busy sibling must block the nudge, got %d sends", len(sent))
	}
	if ep := sentinelBudget(t, s)[todo.ID]; !ep.Pending || ep.Attempts != 0 {
		t.Fatalf("episode should stay armed at 0 attempts, got %+v", ep)
	}

	// All settled: target is the most recently updated idle session s2, and the send carries its session id.
	idle := []proto.Session{
		{SessionID: "s1", MachineID: "box", Agent: "claude", Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: old},
		{SessionID: "s2", MachineID: "box", Agent: "claude", Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: newer},
	}
	sweep(s, todo, idle, true, time.Now())
	waitSentinelNudgeWorkers(t, s)
	failIf(t, len(sentToAgent(f)) != 1, "nudges to the idle target = %v, want 1", sentToAgent(f))
	params := lastAgentSentParams(f)
	if sid, _ := params["session_id"].(string); sid != "s2" {
		t.Fatalf("nudge target session = %v, want s2 (most recent settled)", params["session_id"])
	}
	if mid, _ := params["client_msg_id"].(string); !strings.Contains(mid, "sentinel-recovery:"+todo.ID+":ep:1") {
		t.Fatalf("client_msg_id = %q", mid)
	}
	if ep := sentinelBudget(t, s)[todo.ID]; ep.Attempts != 1 {
		t.Fatalf("attempts = %d, want 1", ep.Attempts)
	}
}

// Round-3 P1: when the target session is a read-only stopped agent (OOM/self-exit/restart), a plain session.send is
// refused; the planner must route through the guarded resume path (session.start) and count the attempt, instead of
// leaving Pending stuck and spinning. The Host refuses the resume, as the root does for a session with no stop cause (an
// old node); the planner logs that refusal and, per the r5 correction, keeps the episode armed so the cap escalation
// remains reachable on later sweeps.
func TestSentinelRecoveryResumesStoppedTarget(t *testing.T) {
	s, f, todo := newSentinelRecovery(t)
	ctx := context.Background()
	f.resumeErr = errors.New("resume refused: the session has no stop cause")
	stopped := proto.Session{SessionID: "s1", MachineID: "box", Agent: "claude", Status: proto.StatusInterrupted, State: proto.StateUnknown}
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep", WorkKey: "w", Pending: true, ReopenedAt: "",
	}})

	sweep(s, todo, []proto.Session{stopped}, true, time.Now())

	// The resume path is attempted once, for the stopped session; the guard's refusal is logged.
	waitSentinelNudgeWorkers(t, s)
	if got := resumedAgents(f); len(got) != 1 || got[0].session != "s1" || !strings.Contains(got[0].prompt, taskapp.SentinelRecoveryMarker) {
		t.Fatalf("guarded resumes = %+v, want one of s1 with the nudge", got)
	}
	ep := sentinelBudget(t, s)[todo.ID]
	failIf(t, ep.Attempts != 1, "episode after stopped resume refusal = %+v, want attempts 1", ep)
	failIf(t, !ep.Pending || ep.Escalated, "a refused resume below the cap must keep the episode armed (Pending=true, Escalated=false), got %+v", ep)
	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("a stopped target must not receive a bare DeviceSessionSend, got %v", sent)
	}
}

// r5 self-review regression (found by an adversarial two-sweep probe): a refused stopped-resume used to write
// Pending=false with Attempts advanced. The sweep entry guard drops exactly Pending=false/Escalated=false episodes
// before the cap branch, so with cap=1 the one-time escalation was unreachable and the task was stranded after the
// normal stop signal had been suppressed. A refused attempt must stay armed; the next fresh-doc sweep then reaches
// the cap branch and emits the single interrupted escalation.
func TestSentinelRecoveryRefusedResumeConvergesToEscalation(t *testing.T) {
	s, f, todo := newSentinelRecovery(t)
	ctx := context.Background()
	capOne := 1
	f.maxNudges = &capOne
	f.resumeErr = errors.New("resume refused: the session has no stop cause")
	stopped := proto.Session{SessionID: "s1", MachineID: "box", Agent: "claude", Status: proto.StatusInterrupted, State: proto.StateUnknown}
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep1", WorkKey: "w1", Pending: true,
	}})
	agents := []proto.Session{stopped}

	// Sweep 1: the resume guard refuses; attempt counted, episode stays armed at cap.
	sweep(s, todo, agents, true, time.Now())
	waitSentinelNudgeWorkers(t, s)
	ep := sentinelBudget(t, s)[todo.ID]
	failIf(t, ep.Attempts != 1 || !ep.Pending || ep.Escalated, "after refused attempt = %+v, want attempts 1 pending true escalated false", ep)

	// Sweep 2 with a freshly loaded document, exactly as production superviseWatch does each tick: the cap branch
	// must now fire the escalation instead of the entry guard parking the episode.
	sweep(s, todo, agents, true, time.Now())
	requireOneEscalation(t, f, todo.ID, "ep1", strconv.Itoa(capOne)+" automatic resume nudge(s)")
	ep = sentinelBudget(t, s)[todo.ID]
	failIf(t, !ep.Escalated || ep.Pending, "after cap sweep = %+v, want escalated true pending false", ep)

	// Sweep 3: the durable Escalated flag suppresses a duplicate emission; the repeat entry returns before queueing
	// another signal.
	sweep(s, todo, agents, true, time.Now().Add(2*time.Second))
	requireOneEscalation(t, f, todo.ID, "ep1", "No response requested.")
}

// Round-5 P2 (ARK inline 4812064610): the normal (non-stopped) direct-send branch must count a persistent
// DeviceSessionSend failure against the budget exactly like the stopped-resume branch, so the episode reaches the
// cap and emits the one-time escalation instead of retrying forever with Pending=true and no Attempts growth.
func TestSentinelRecoveryDirectSendFailureConvergesToEscalation(t *testing.T) {
	s, f, todo := newSentinelRecovery(t)
	ctx := context.Background()
	capOne := 1
	f.maxNudges = &capOne
	// The settled target is the ordinary done/unread agent (NOT classified stoppedAgent), so the planner takes the
	// direct DeviceSessionSend branch. The node lists the session but every send fails (e.g. a read-only /
	// agent_stopped shape stoppedAgent does not recognize).
	agent := sentinelTestAgents()[0]
	f.failSend = errors.New("session send refused: agent is read-only")
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep1", WorkKey: "w1", Pending: true,
	}})
	agents := []proto.Session{agent}

	// Sweep 1: direct send fails; the failed attempt must be counted and the episode stay armed at the cap.
	sweep(s, todo, agents, true, time.Now())
	waitSentinelNudgeWorkers(t, s)
	ep := sentinelBudget(t, s)[todo.ID]
	failIf(t, ep.Attempts != 1 || !ep.Pending || ep.Escalated, "after failed direct send = %+v, want attempts 1 pending true escalated false", ep)
	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("a failed send must not record a delivered nudge, got %d", len(sent))
	}

	// Sweep 2 with a freshly loaded document (production watch reloads each tick): cap reached -> escalation once.
	sweep(s, todo, agents, true, time.Now())
	requireOneEscalation(t, f, todo.ID, "ep1", strconv.Itoa(capOne)+" automatic resume nudge(s)")
	ep = sentinelBudget(t, s)[todo.ID]
	failIf(t, !ep.Escalated || ep.Pending, "after cap sweep = %+v, want escalated true pending false", ep)
}

// Round-6 P2 (ARK inline 4812289758, confidence 0.62): the nudge RPC — a stopped-agent resume that can block for
// minutes plus compaction, or a direct send up to its timeout — must not run inline on the single superviseLoop
// goroutine, where one slow restart would stall every supervised task's signals, digest and relay sweeps. The
// planner must dispatch the delivery to a worker and return; while that delivery is in flight, a later sweep with a
// freshly loaded document must not dispatch a duplicate for the same task.
func TestSentinelRecoveryNudgeDeliveryOffLoopAndDedupedInFlight(t *testing.T) {
	s, f, todo := newSentinelRecovery(t)
	ctx := context.Background()
	agent := sentinelTestAgents()[0] // settled done/unread -> direct DeviceSessionSend branch

	entered := make(chan struct{})
	release := make(chan struct{})
	var hookOnce sync.Once
	var reachedSends atomic.Int32
	// Block the session.send call inside the fake (no fake lock held) until the test releases it, so the delivery is
	// observably in flight. The counter below is the duplicate RPC proof: a second worker's send would reach the
	// machine and count while the first is still blocked.
	f.beforeSend = func() {
		reachedSends.Add(1)
		hookOnce.Do(func() { close(entered) })
		<-release
	}
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep", WorkKey: "w", Pending: true,
	}})
	agents := []proto.Session{agent}

	plannerReturned := make(chan struct{})
	go func() {
		sweep(s, todo, agents, true, time.Now())
		close(plannerReturned)
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the nudge send never reached the fake hub")
	}
	// The planner call must already be back: the RPC runs on a worker, not on the sweep goroutine. Against the old
	// inline implementation this select times out.
	select {
	case <-plannerReturned:
	case <-time.After(2 * time.Second):
		close(release) // unblock the worker so the test cleanup can drain it
		t.Fatal("maybeSentinelRecovery blocked on the nudge RPC: delivery is not off the supervision loop (#19627 ARK R6 P2)")
	}

	// A second sweep (freshly loaded durable doc, as production superviseWatch does each 30 s tick) while the first
	// delivery is still blocked must skip dispatch via the process-local in-flight set: no second accepted send.
	sweep(s, todo, agents, true, time.Now().Add(time.Second))
	failIf(t, !sentinelInFlight(s, todo.ID), "the in-flight set should track the task's running nudge delivery")
	failIf(t, len(sentToAgent(f)) != 0, "accepted sends while the first delivery is blocked = %d, want 0", len(sentToAgent(f)))
	failIf(t, reachedSends.Load() != 1, "sends at the machine while the first delivery is blocked = %d, want 1 (a duplicate dispatch reached it)", reachedSends.Load())

	close(release)
	s.WaitInflight() // the worker saves its accounting before it releases the marker
	if ep := sentinelBudget(t, s)[todo.ID]; ep.Attempts != 1 || ep.Pending {
		t.Fatalf("after the off-loop nudge = %+v, want attempts 1 pending false", ep)
	}
	failIf(t, len(sentToAgent(f)) != 1 || reachedSends.Load() != 1, "sends after settlement = %d accepted of %d, want exactly 1", len(sentToAgent(f)), reachedSends.Load())
	failIf(t, sentinelInFlight(s, todo.ID), "the in-flight marker was not released after the delivery settled")
}

// Round-6 offload race: while a worker's nudge RPC is out (a stopped resume can take minutes), a later sweep can
// clear the episode (task reached review/closed, reopen generation changed) or a newer sentinel stretch can replace
// it. The worker's settlement must key its accounting to the dispatch's EpisodeKey and must not resurrect a cleared
// episode or mis-account the new one.
func TestSentinelRecoveryInFlightSettlementDoesNotResurrectClearedEpisode(t *testing.T) {
	s, f, todo := newSentinelRecovery(t)
	ctx := context.Background()
	agent := sentinelTestAgents()[0]

	entered := make(chan struct{})
	release := make(chan struct{})
	var hookOnce sync.Once
	f.beforeSend = func() {
		hookOnce.Do(func() { close(entered) })
		<-release
	}
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep1", WorkKey: "w1", Pending: true,
	}})

	sweep(s, todo, []proto.Session{agent}, true, time.Now())
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the nudge send never reached the fake hub")
	}

	// While the delivery is blocked in the RPC, a later sweep clears the episode (e.g. the task reached review).
	s.clearSentinelRecovery(ctx, todo.ID)
	if got := sentinelBudget(t, s); len(got) != 0 {
		t.Fatalf("episode should be cleared while the delivery is in flight, got %+v", got)
	}

	close(release)
	// Wait for the worker to finish settlement and release its in-flight marker.
	waitSentinelNudgeWorkers(t, s)
	failIf(t, sentinelInFlight(s, todo.ID), "the in-flight marker was not released after the delivery settled")
	if got := sentinelBudget(t, s); len(got) != 0 {
		t.Fatalf("a late settlement must not resurrect the cleared episode, got %+v", got)
	}
	if sent := sentToAgent(f); len(sent) != 1 {
		t.Fatalf("the blocked nudge should still have been delivered once, got %d sends", len(sent))
	}
}

// Round-3 P2: an episode armed before the task was closed and reopened carries the old ReopenedAt generation; after
// reopen the planner must discard it instead of nudging the new stretch.
func TestSentinelRecoveryDropsEpisodeAfterReopen(t *testing.T) {
	s, f, todo := newSentinelRecovery(t)
	ctx := context.Background()
	oldGen := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	// Simulate the task having been reopened with a newer ReopenedAt.
	reopened := time.Now().UTC()
	todo.ReopenedAt = &reopened
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "old", WorkKey: "old-w", Pending: true, ReopenedAt: oldGen,
	}})

	sweep(s, todo, sentinelTestAgents(), true, time.Now())

	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("stale episode after reopen must not send a nudge, got %v", sent)
	}
	if got := sentinelBudget(t, s); len(got) != 0 {
		t.Fatalf("stale episode should be cleared on reopen generation change, got %+v", got)
	}
}

// r4 P2 regression: the sweep-level prune drops episodes for tasks that finished or were deleted (absent from the
// tick's openIDs set) while keeping episodes for still-open tasks. Without it the shared settings document grows one
// object per sentinel-hit task for the hub's lifetime, since finished tasks never reach the per-task planner's clear.
func TestSentinelRecoveryPrunesClosedTaskEpisodes(t *testing.T) {
	s, _, todo := newSentinelRecovery(t)
	ctx := context.Background()
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{
		todo.ID:     sentinelEpisode{EpisodeKey: "open", Pending: true},
		"done-task": sentinelEpisode{EpisodeKey: "done", Attempts: 2, Escalated: true},
		"deleted":   sentinelEpisode{EpisodeKey: "deleted", Pending: true},
	})

	s.StartSweep(ctx).Prune(ctx, map[string]bool{todo.ID: true})

	got := sentinelBudget(t, s)
	if _, ok := got[todo.ID]; !ok {
		t.Fatalf("episode for open task %q must be retained, doc = %+v", todo.ID, got)
	}
	for _, closed := range []string{"done-task", "deleted"} {
		if _, ok := got[closed]; ok {
			t.Fatalf("episode for closed task %q must be pruned, doc = %+v", closed, got)
		}
	}

	// A nil open set means "no sweep membership data": prune must be a no-op rather than wipe the document.
	s.StartSweep(ctx).Prune(ctx, nil)
	if got := sentinelBudget(t, s); len(got) != 1 {
		t.Fatalf("nil openIDs must not delete episodes, doc = %+v", got)
	}
}

// The cap is clamped to [1,3] and defaults to 2.
func TestSentinelRecoveryCapClamp(t *testing.T) {
	if got := MaxNudges(nil); got != sentinelRecoveryMaxNudgesDefault {
		t.Fatalf("default cap = %d, want %d", got, sentinelRecoveryMaxNudgesDefault)
	}
	for _, tc := range []struct{ in, want int }{
		{0, 1}, {-5, 1}, {1, 1}, {2, 2}, {3, 3}, {99, 3},
	} {
		n := tc.in
		if got := MaxNudges(&n); got != tc.want {
			t.Fatalf("cap(%d) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

// R8 P2 (inline 4813565442): when the armed worker is unreadable (machine session-list error / no live sessions),
// every sweep used to return before advancing any budget, so the cap escalation was unreachable for the offline/OOM
// case the feature targets. Consecutive unreadable sweeps now count and converge to the one-time interrupted
// escalation at s.notReadyMost, with no nudge dispatched.
func TestSentinelRecoveryUnreadableWorkerEscalatesAtNotReadyBound(t *testing.T) {
	s, f, todo := newSentinelRecovery(t)
	s.notReadyMost = 3
	ctx := context.Background()
	// The task's agent is registered on "box", whose session list could not be read in the tick (offline node).
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep-offline", WorkKey: "w-offline", Pending: true,
	}})

	for tick := 1; tick <= s.notReadyMost; tick++ {
		sweep(s, todo, sentinelTestAgents(), false, time.Now().Add(time.Duration(tick-s.notReadyMost)*time.Second))
	}
	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("an unreadable worker must never receive a nudge, got %v", sent)
	}
	esc := requireOneEscalation(t, f, todo.ID, "ep-offline", "could not be read or reached")
	failIf(t, !strings.Contains(esc, "3 consecutive supervision sweeps"), "escalation detail should carry the bound count: %q", esc)
	ep := sentinelBudget(t, s)[todo.ID]
	failIf(t, !ep.Escalated || ep.Pending, "episode after the not-ready bound = %+v, want escalated true pending false", ep)
	if ep.NotReady != s.notReadyMost {
		t.Fatalf("NotReady = %d, want %d (count retained on the escalated episode)", ep.NotReady, s.notReadyMost)
	}
	// A further sweep with the durable Escalated flag must not re-emit.
	sweep(s, todo, sentinelTestAgents(), false, time.Now().Add(10*time.Second))
	requireOneEscalation(t, f, todo.ID, "ep-offline", "could not be read or reached")
}

// A reachable but busy/unsettled worker (a working session) is an active-turn wait, not an outage: it must not
// advance the unreadable bound or escalate, and no nudge is sent while the agent works.
func TestSentinelRecoveryBusyReachableWorkerDoesNotCountNotReady(t *testing.T) {
	s, f, todo := newSentinelRecovery(t)
	s.notReadyMost = 2
	ctx := context.Background()
	working := []proto.Session{{SessionID: "s1", MachineID: "box", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking}}
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep-busy", WorkKey: "w-busy", Pending: true,
	}})
	for tick := 0; tick < 5; tick++ {
		sweep(s, todo, working, true, time.Now().Add(time.Duration(tick)*time.Second))
	}
	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("a working agent must not be nudged: %v", sent)
	}
	if got := sentinelEscalations(f); len(got) != 0 {
		t.Fatalf("busy reachable worker must not escalate the outage bound, got %+v", got)
	}
	ep := sentinelBudget(t, s)[todo.ID]
	failIf(t, ep.Escalated || ep.NotReady != 0, "busy reachable sweeps must leave the episode unarmed by the outage bound: %+v", ep)
}

// Once the worker becomes readable and settled again after unreadable sweeps, the consecutive count resets; the
// next ready sweep dispatches the bounded nudge instead of carrying the old streak toward escalation.
func TestSentinelRecoveryNotReadyCountResetsWhenTargetBecomesReady(t *testing.T) {
	s, f, todo := newSentinelRecovery(t)
	s.notReadyMost = 3
	ctx := context.Background()
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep-reset", WorkKey: "w-reset", Pending: true,
	}})
	// Two unreadable sweeps (bound is 3): count = 2, no escalation.
	sweep(s, todo, sentinelTestAgents(), false, time.Now())
	sweep(s, todo, sentinelTestAgents(), false, time.Now().Add(time.Second))
	if ep := sentinelBudget(t, s)[todo.ID]; ep.NotReady != 2 || ep.Escalated {
		t.Fatalf("after two offline sweeps = %+v, want NotReady 2 escalated false", ep)
	}
	// The node returns with a settled agent: the count clears and the nudge dispatches.
	sweep(s, todo, sentinelTestAgents(), true, time.Now().Add(2*time.Second))
	waitSentinelNudgeWorkers(t, s)
	failIf(t, len(sentToAgent(f)) != 1, "nudges after recovery = %v, want 1", sentToAgent(f))
	ep := sentinelBudget(t, s)[todo.ID]
	if ep.NotReady != 0 {
		t.Fatalf("NotReady should reset on a ready sweep, got %d", ep.NotReady)
	}
}

// R9 P2 (inline 4813780361): the stopped-agent resume path must hand the stable sentinel client_msg_id to the
// guarded resume, which carries it in session.start (the root's TestSentinelHostResumesWithStableClientMsgID), exactly like the direct-send branch and resumeStoppedPlaceholderTarget, so an in-doubt start that
// actually resumed the agent cannot be retried without the node-side idempotency key.
func TestSentinelRecoveryStoppedResumeThreadsStableClientMsgID(t *testing.T) {
	s, f, todo := newSentinelRecovery(t)
	ctx := context.Background()
	stopped := proto.Session{
		SessionID: "s1", MachineID: "box", Agent: "claude",
		Status: proto.StatusInterrupted, State: proto.StateUnknown,
		Capabilities: &proto.SessionCapabilities{Read: true, Terminal: true, Send: false, StopCause: proto.StopRestart},
	}
	const episodeKey = "ep-msgid"
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: episodeKey, WorkKey: "w-msgid", Pending: true,
	}})

	sweep(s, todo, []proto.Session{stopped}, true, time.Now())

	waitSentinelNudgeWorkers(t, s)
	wantMsgID := "sentinel-recovery:" + todo.ID + ":" + episodeKey + ":1"
	if got := resumedAgents(f); len(got) != 1 || got[0].session != "s1" || got[0].msgID != wantMsgID {
		t.Fatalf("guarded resumes = %+v, want one of s1 with id %s", got, wantMsgID)
	}
	ep := sentinelBudget(t, s)[todo.ID]
	failIf(t, ep.Attempts != 1 || ep.Pending || ep.LastMsgID != wantMsgID, "episode after the resume = %+v, want attempts 1 pending false id %s", ep, wantMsgID)
}

// R9 P2 (inline 4813780363): while a previous nudge delivery is still in flight (a stopped resume can take
// minutes), the not-ready outage bound must not advance: the session list may fail across the bound window while the
// healthy slow resume is still running, and a premature escalation would wake the owner for a false outage.
func TestSentinelRecoveryNotReadyCountHeldWhileNudgeInFlight(t *testing.T) {
	s, f, todo := newSentinelRecovery(t)
	s.notReadyMost = 2
	ctx := context.Background()
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep-inflight", WorkKey: "w-inflight", Pending: true,
	}})
	// Simulate the marker held by a long-running delivery worker.
	s.sentinelInflightMu.Lock()
	s.sentinelInflight = map[string]struct{}{todo.ID: {}}
	s.sentinelInflightMu.Unlock()

	for tick := 1; tick <= 5; tick++ {
		sweep(s, todo, sentinelTestAgents(), false, time.Now().Add(time.Duration(tick)*time.Second))
	}
	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("no nudge should be dispatched while the marker is held externally: %v", sent)
	}
	if got := sentinelEscalations(f); len(got) != 0 {
		t.Fatalf("in-flight delivery must hold the outage bound, got %+v", got)
	}
	ep := sentinelBudget(t, s)[todo.ID]
	failIf(t, ep.NotReady != 0 || ep.Escalated, "NotReady must not advance while a delivery is in flight: %+v", ep)
}

// R9 P2 (inline 4813780357): on a storeless hub (Service with no Store), the sentinel budget must keep an
// in-memory document instead of no-op saves while NoteTurn still claims the turn (which suppresses the
// legacy stop signal). The armed episode must remain visible to the planner and reach the outage escalation.
func TestSentinelRecoveryStorelessKeepsInMemoryBudgetAndEscalates(t *testing.T) {
	s, f, todo := newSentinelRecovery(t)
	s.notReadyMost = 2
	ctx := context.Background()
	// With no store, load/save take the process-memory fallback.
	f.SetStore(nil)

	work := time.Now().Add(-2 * time.Second)
	failIf(t, !s.NoteTurn(ctx, todo, work), "NoteTurn should own the sentinel turn even on a storeless hub")
	ep := sentinelBudget(t, s)[todo.ID]
	failIf(t, ep.EpisodeKey == "" || !ep.Pending, "storeless budget did not retain the armed episode in memory: %+v", ep)

	sweep(s, todo, sentinelTestAgents(), false, work.Add(time.Second))
	sweep(s, todo, sentinelTestAgents(), false, work.Add(2*time.Second))

	requireOneEscalation(t, f, todo.ID, work.UTC().Format(time.RFC3339Nano), "could not be read or reached")
	got := sentinelBudget(t, s)[todo.ID]
	failIf(t, !got.Escalated || got.Pending, "storeless episode should converge to escalation in memory: %+v", got)
}

// R10 P2 (inline 4813936924): on a storeless hub the in-memory budget read in loadSentinelRecovery used to touch
// the sentinelMem map field without sentinelMu while an off-loop nudge worker's settlement published a new map via
// saveSentinelRecovery — a data race under `go test -race`. The map is now published through atomic.Pointer and
// copied on read. This test hammers concurrent sweep reads against a real blocked nudge delivery settling, and is
// meant to be run with -race (it also passes in normal mode).
func TestSentinelRecoveryStorelessConcurrentReadAndSettleRace(t *testing.T) {
	s, f, todo := newSentinelRecovery(t)
	ctx := context.Background()
	f.SetStore(nil)

	agent := sentinelTestAgents()[0]
	entered := make(chan struct{})
	release := make(chan struct{})
	var hookOnce sync.Once
	f.beforeSend = func() {
		hookOnce.Do(func() { close(entered) })
		<-release
	}
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep-race", WorkKey: "w-race", Pending: true,
	}})

	// Dispatch one nudge; its worker blocks inside the send RPC.
	sweep(s, todo, []proto.Session{agent}, true, time.Now())
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("nudge delivery never entered the fake send")
	}

	// Concurrent sweep-shaped reads of the storeless budget while the worker is in flight and then settling.
	var readers sync.WaitGroup
	for i := 0; i < 8; i++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for j := 0; j < 200; j++ {
				doc := s.loadSentinelRecovery(ctx)
				_ = doc[todo.ID]
			}
		}()
	}
	// A few planner sweeps on the ready target hit the in-flight dedupe path and only read the doc.
	for j := 0; j < 20; j++ {
		sweep(s, todo, []proto.Session{agent}, true, time.Now().Add(time.Duration(j)*time.Millisecond))
	}

	close(release)
	readers.Wait()
	waitSentinelNudgeWorkers(t, s)
	if ep := sentinelBudget(t, s)[todo.ID]; ep.Attempts != 1 || ep.Pending {
		t.Fatalf("after the nudge settled = %+v, want attempts 1 pending false", ep)
	}
	if sent := sentToAgent(f); len(sent) != 1 {
		t.Fatalf("exactly one nudge should be delivered, got %d", len(sent))
	}
}

// R11 P2 (inline 4814060758): reviewClosing (timeout_closing) is the state closeStalledTask enters after
// deliberately stopping the terminal agent with stop_cause=timeout. The sentinel planner must hold/clear the
// armed episode exactly like reviewTimedOut and must not auto-resume that agent.
func TestSentinelRecoveryClosingStateClearsEpisodeWithoutNudge(t *testing.T) {
	s, f, todo := newSentinelRecovery(t)
	ctx := context.Background()
	todo.Supervision.State = todobook.ReviewClosing
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep-closing", WorkKey: "w-closing", Pending: true,
	}})
	sweep(s, todo, sentinelTestAgents(), true, time.Now())
	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("reviewClosing task must not receive a nudge: %v", sent)
	}
	if got := resumedAgents(f); len(got) != 0 {
		t.Fatalf("reviewClosing task must not resume its agent: %+v", got)
	}
	if got := sentinelBudget(t, s); len(got) != 0 {
		t.Fatalf("episode should be cleared for reviewClosing, got %+v", got)
	}
}

// R11 P2 defense in depth: even if a StopTimeout-stopped target reaches the stopped-resume delivery branch
// (e.g. the state transitioned after dispatch), the worker must refuse the resume — mirroring
// resumeStoppedPlaceholderTarget — and account the refusal so the episode converges to escalation instead of
// restarting the agent the supervision timeout deliberately stopped.
func TestSentinelRecoveryStopTimeoutTargetIsNotResumed(t *testing.T) {
	s, f, todo := newSentinelRecovery(t)
	ctx := context.Background()
	timeoutStopped := proto.Session{
		SessionID: "s1", MachineID: "box", Agent: "claude",
		Status: proto.StatusInterrupted, State: proto.StateUnknown,
		Capabilities: &proto.SessionCapabilities{Read: true, Terminal: true, Send: false, StopCause: proto.StopTimeout},
	}
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep-timeout", WorkKey: "w-timeout", Pending: true,
	}})
	sweep(s, todo, []proto.Session{timeoutStopped}, true, time.Now())

	waitSentinelNudgeWorkers(t, s)
	failIf(t, sentinelBudget(t, s)[todo.ID].Attempts != 1, "the StopTimeout refusal was not accounted: %+v", sentinelBudget(t, s))
	if got := resumedAgents(f); len(got) != 0 {
		t.Fatalf("a supervision-timeout-stopped agent must not be resumed: %+v", got)
	}
	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("no raw send is expected for a stopped target: %v", sent)
	}
	ep := sentinelBudget(t, s)[todo.ID]
	failIf(t, !ep.Pending || ep.Escalated, "a refused StopTimeout attempt should keep the episode armed for cap convergence: %+v", ep)
}

// R11 P3 (inline 4814060761): once shutdown drain has set stopping, a late sweep must not dispatch a nudge or
// touch the WaitGroup/in-flight marker, avoiding Add-concurrent-with-Wait panic in drainInflight.
func TestSentinelRecoveryNoDispatchAfterShutdownStopping(t *testing.T) {
	s, f, todo := newSentinelRecovery(t)
	ctx := context.Background()
	agent := sentinelTestAgents()[0]
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep-stop", WorkKey: "w-stop", Pending: true,
	}})
	f.stopping.Store(true)

	sweep(s, todo, []proto.Session{agent}, true, time.Now())
	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("no nudge may be dispatched after stopping: %v", sent)
	}
	failIf(t, sentinelInFlight(s, todo.ID), "a stopping sweep must not mark the task in flight or Add to sentinelWg")
}

// The shutdown drain sets the stopping flag and then waits. A dispatch that read the flag just before must be counted
// before the wait begins, or its delivery outlives the drain and its Add races the Wait (#19627 ARK R11 P3).
func TestWaitInflightCountsADispatchThatMissedStopping(t *testing.T) {
	s, f, todo := newSentinelRecovery(t)
	s.saveSentinelRecovery(context.Background(), sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep-late", WorkKey: "w-late", Pending: true,
	}})
	read, resume := make(chan struct{}), make(chan struct{})
	var reads atomic.Int32
	f.onStopping = func() {
		if reads.Add(1) == 2 { // the planner's own look is the first; this one is under the in-flight lock
			close(read)
			<-resume
		}
	}
	go sweep(s, todo, sentinelTestAgents(), true, time.Now())
	waitClosed(t, read, "the dispatch to read the stopping flag")

	f.stopping.Store(true)
	time.AfterFunc(50*time.Millisecond, func() { close(resume) })
	s.WaitInflight()
	if ep := sentinelBudget(t, s)[todo.ID]; ep.Attempts != 1 || ep.Pending || len(sentToAgent(f)) != 1 {
		t.Fatalf("the drain ended before the delivery did: %+v, %d sends", ep, len(sentToAgent(f)))
	}
}
