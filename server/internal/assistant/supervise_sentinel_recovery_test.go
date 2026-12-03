package assistant

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// newSentinelService builds a supervised service backed by an in-memory store that also keeps task plans, so the
// fixture's task plan and the durable recovery budget document both persist across the classify → watch steps.
func newSentinelService(t *testing.T) (*Service, *fakeHub, Todo) {
	t.Helper()
	st := &sentinelPlanStore{planMemStore: &planMemStore{memStore: &memStore{vals: map[string][]byte{}}, plans: map[string]db.TaskPlanRow{}}}
	return newSupervisedServiceOn(t, st)
}

// sentinelPlanStore fills the plan-state update that the shared planMemStore test double leaves to noPlans.
type sentinelPlanStore struct {
	*planMemStore
}

func (m *sentinelPlanStore) UpdateTaskPlan(_ context.Context, id, from, to string, tasks json.RawMessage, at time.Time) (bool, error) {
	m.pmu.Lock()
	defer m.pmu.Unlock()
	p, ok := m.plans[id]
	if !ok {
		return false, db.ErrTaskPlanNotFound
	}
	p.State = to
	if len(tasks) > 0 {
		p.Tasks = tasks
	}
	p.UpdatedAt = at
	m.plans[id] = p
	return true, nil
}

// withSentinelGap makes the inter-nudge spacing deterministic (0) for a test.
func withSentinelGap(t *testing.T, d time.Duration) {
	t.Helper()
	old := sentinelRecoveryGap
	sentinelRecoveryGap = d
	t.Cleanup(func() { sentinelRecoveryGap = old })
}

// sentinelTestAgents is the stopped, reachable task agent the planner expects.
func sentinelTestAgents() []proto.Session {
	return []proto.Session{{SessionID: "s1", MachineID: "box", Agent: "claude", Status: proto.StatusDone, State: proto.StateUnread}}
}

func sentinelBudget(t *testing.T, s *Service) sentinelRecoveryDoc {
	t.Helper()
	return s.loadSentinelRecovery(context.Background())
}

// The classifier hook records a pending episode and the watch planner sends the first bounded nudge through the
// supervised-task send path, with the stable marker and a durable attempt count.
func TestSentinelRecoverySendsBoundedNudge(t *testing.T) {
	withSentinelGap(t, 0)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	// The supervised task's agent s1 is registered on machine box in the fake hub session list, as a settled
	// (done, not working) agent; sendToTask resolves agents through the hub.
	f.setSessions("box", sentinelTestAgents()[0])

	if !s.noteSentinelTurn(ctx, todo, time.Now()) {
		t.Fatal("noteSentinelTurn should own the sentinel turn for an open supervised task")
	}
	doc := sentinelBudget(t, s)
	ep := doc[todo.ID]
	if !ep.Pending || ep.Attempts != 0 {
		t.Fatalf("episode after classify = %+v, want pending attempts 0", ep)
	}

	s.maybeSentinelRecovery(ctx, todo, sentinelTestAgents(), machineSessions{}, time.Now())

	var sent []string
	waitFor(t, "the resume nudge to the agent", func() bool {
		sent = sentToAgent(f)
		return len(sent) == 1
	})
	if !strings.Contains(sent[0], sentinelRecoveryPromptMarker) || !strings.Contains(sent[0], "No response requested.") {
		t.Fatalf("nudge prompt missing marker/sentinel: %q", sent[0])
	}
	doc = sentinelBudget(t, s)
	ep = doc[todo.ID]
	if ep.Attempts != 1 || ep.Pending {
		t.Fatalf("episode after nudge = %+v, want attempts 1 pending false", ep)
	}
	for _, n := range f.notices() {
		if strings.Contains(n, "signal=interrupted") {
			t.Fatalf("escalation before budget exhausted: %s", n)
		}
	}
}

// At the cap, another pending sentinel produces exactly one user-level interrupted escalation and no further nudge.
func TestSentinelRecoveryEscalatesOnceAtCap(t *testing.T) {
	withSentinelGap(t, 0)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	cap := sentinelRecoveryCap(s.settings(ctx))

	doc := sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "orig-work", WorkKey: "orig-work", Attempts: cap, Pending: true,
	}}
	s.saveSentinelRecovery(ctx, doc)

	s.maybeSentinelRecovery(ctx, todo, sentinelTestAgents(), machineSessions{}, time.Now())

	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("at cap the planner must not send another nudge, got %d", len(sent))
	}
	var esc string
	waitFor(t, "the interrupted escalation notice", func() bool {
		for _, n := range f.notices() {
			if strings.Contains(n, "signal=interrupted") {
				esc = n
				return true
			}
		}
		return false
	})
	if !strings.Contains(esc, "No response requested.") {
		t.Fatalf("escalation detail lacks the sanitized sentinel cause: %s", esc)
	}
	// A repeated sweep with the escalated flag must not re-emit.
	s.maybeSentinelRecovery(ctx, todo, sentinelTestAgents(), machineSessions{}, time.Now())
	time.Sleep(50 * time.Millisecond)
	escCount := 0
	for _, n := range f.notices() {
		if strings.Contains(n, "sentinel-recovery-exhausted@orig-work") || strings.Contains(n, "signal=interrupted") {
			escCount++
		}
	}
	if escCount != 1 {
		t.Fatalf("escalation emitted %d times across repeated sweeps, want 1; notices=%v", escCount, f.notices())
	}
	if !sentinelBudget(t, s)[todo.ID].Escalated {
		t.Fatal("episode should be marked escalated durably")
	}
}

// Eligibility negatives: a task already waiting for review clears the episode; a working agent is not nudged.
func TestSentinelRecoveryEligibility(t *testing.T) {
	withSentinelGap(t, 0)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()

	if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
		v.State = reviewPending
		return true
	}); err != nil {
		t.Fatal(err)
	}
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{EpisodeKey: "w", Pending: true}})
	current := todoNow(s, todo.ID)
	s.maybeSentinelRecovery(ctx, current, sentinelTestAgents(), machineSessions{}, time.Now())
	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("pending-review task must not be nudged: %v", sent)
	}
	if got := sentinelBudget(t, s); len(got) != 0 {
		t.Fatalf("pending-review episode should be cleared, got %+v", got)
	}

	s2, f2, todo2 := newSentinelService(t)
	s2.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo2.ID: sentinelEpisode{EpisodeKey: "w", Pending: true}})
	working := []proto.Session{{SessionID: "s1", MachineID: "box", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking}}
	s2.maybeSentinelRecovery(ctx, todo2, working, machineSessions{}, time.Now())
	if sent := sentToAgent(f2); len(sent) != 0 {
		t.Fatalf("working agent must not be nudged: %v", sent)
	}
}

// With the feature explicitly switched off, the classifier hook declines and the planner no-ops (historical behavior).
func TestSentinelRecoveryDisabled(t *testing.T) {
	withSentinelGap(t, 0)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	off := false
	setSettings(t, s, func(v *Settings) { v.SentinelRecovery = &off })
	if s.sentinelRecoveryEnabled(ctx) {
		t.Fatal("sentinel recovery should be disabled by the setting")
	}
	if s.noteSentinelTurn(ctx, todo, time.Now()) {
		t.Fatal("noteSentinelTurn must decline when the feature is off")
	}
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{EpisodeKey: "w", Pending: true}})
	s.maybeSentinelRecovery(ctx, todo, sentinelTestAgents(), machineSessions{}, time.Now())
	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("disabled planner must not send nudges: %v", sent)
	}
}

// A delayed first nudge whose originating turn has been superseded by a newer, non-sentinel judged turn is dropped
// (the stale prompt must not be sent) and the episode is cleared (review P3).
func TestSentinelRecoveryDropsStaleArmedNudge(t *testing.T) {
	withSentinelGap(t, 0)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	oldWork := time.Now().Add(-time.Hour).UTC()
	newWork := time.Now().UTC()
	// Seed the turn ledger with a newer turn that was judged as a normal (non-sentinel) outcome. Mark the ledger
	// loaded so turnOf reads this in-memory seed instead of reloading the (empty) store document.
	b := &s.tasks.turns
	b.mu.Lock()
	b.loaded = true
	if b.doc.Turns == nil {
		b.doc.Turns = map[string]taskTurn{}
	}
	b.doc.Turns[todo.ID] = taskTurn{
		State:  turnDone,
		Work:   newWork,
		Judged: &turnJudged{Check: taskDoneCheck{Verdict: verdictNotDone}},
	}
	b.mu.Unlock()
	doc := sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: oldWork.Format(time.RFC3339Nano), WorkKey: oldWork.Format(time.RFC3339Nano), Pending: true,
	}}
	s.saveSentinelRecovery(ctx, doc)

	s.maybeSentinelRecovery(ctx, todo, sentinelTestAgents(), machineSessions{}, time.Now())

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
	withSentinelGap(t, 0)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	old := time.Now().Add(-time.Minute)
	newer := time.Now()

	// One working sibling + one idle: the guard waits, no send.
	busy := []proto.Session{
		{SessionID: "s1", MachineID: "box", Agent: "claude", Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: old},
		{SessionID: "s2", MachineID: "box", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: newer},
	}
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{EpisodeKey: "ep", WorkKey: "w", Pending: true}})
	s.maybeSentinelRecovery(ctx, todo, busy, machineSessions{}, time.Now())
	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("busy sibling must block the nudge, got %d sends", len(sent))
	}
	if ep := sentinelBudget(t, s)[todo.ID]; !ep.Pending || ep.Attempts != 0 {
		t.Fatalf("episode should stay armed at 0 attempts, got %+v", ep)
	}

	// All settled: target is the most recently updated idle session s2, and the send carries its session id.
	f.agentSent = nil
	idle := []proto.Session{
		{SessionID: "s1", MachineID: "box", Agent: "claude", Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: old},
		{SessionID: "s2", MachineID: "box", Agent: "claude", Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: newer},
	}
	s.maybeSentinelRecovery(ctx, todo, idle, machineSessions{}, time.Now())
	waitFor(t, "the nudge to the idle target", func() bool { return len(f.agentSent) == 1 })
	params := f.agentSent[0]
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
// leaving Pending stuck and spinning. In the unit harness resumeAllowed refuses because the fake session carries no
// stop cause (an old node); the planner logs that refusal and, per the r5 correction, keeps the episode armed so the
// cap escalation remains reachable on later sweeps.
func TestSentinelRecoveryResumesStoppedTarget(t *testing.T) {
	withSentinelGap(t, 0)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	stopped := proto.Session{SessionID: "s1", MachineID: "box", Agent: "claude", Status: proto.StatusInterrupted, State: proto.StateUnknown}
	f.setSessions("box", stopped)
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep", WorkKey: "w", Pending: true, ReopenedAt: "",
	}})

	s.maybeSentinelRecovery(ctx, todo, []proto.Session{stopped}, machineSessions{}, time.Now())

	// The resume path is attempted (the fake records the session.start route; the guard's refusal is logged).
	waitFor(t, "the resume session.start", func() bool { return len(startCalls(f)) >= 1 })
	ep := sentinelBudget(t, s)[todo.ID]
	if ep.Attempts != 1 {
		t.Fatalf("episode after stopped resume refusal = %+v, want attempts 1", ep)
	}
	if !ep.Pending || ep.Escalated {
		t.Fatalf("a refused resume below the cap must keep the episode armed (Pending=true, Escalated=false), got %+v", ep)
	}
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
	withSentinelGap(t, 0)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	capOne := 1
	setSettings(t, s, func(v *Settings) { v.SentinelRecoveryMaxNudges = &capOne })
	stopped := proto.Session{SessionID: "s1", MachineID: "box", Agent: "claude", Status: proto.StatusInterrupted, State: proto.StateUnknown}
	f.setSessions("box", stopped)
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep1", WorkKey: "w1", Pending: true,
	}})
	agents := []proto.Session{stopped}

	// Sweep 1: resume guard refuses (fake session has no stop cause); attempt counted, episode stays armed at cap.
	s.maybeSentinelRecovery(ctx, todo, agents, machineSessions{}, time.Now())
	ep := sentinelBudget(t, s)[todo.ID]
	if ep.Attempts != 1 || !ep.Pending || ep.Escalated {
		t.Fatalf("after refused attempt = %+v, want attempts 1 pending true escalated false", ep)
	}

	// Sweep 2 with a freshly loaded document, exactly as production superviseWatch does each tick: the cap branch
	// must now fire the escalation instead of the entry guard parking the episode. The escalation is queued as a
	// supervision signal and rendered into the main conversation's digest (the same notice path the cap test pins).
	doc2 := s.loadSentinelRecovery(ctx)
	s.maybeSentinelRecoveryDoc(ctx, todo, agents, machineSessions{}, time.Now().Add(time.Second), doc2)
	var escNotice string
	waitFor(t, "the exhausted escalation notice", func() bool {
		for _, n := range f.notices() {
			if strings.Contains(n, "signal=interrupted") && strings.Contains(n, "No response requested.") {
				escNotice = n
				return true
			}
		}
		return false
	})
	if !strings.Contains(escNotice, strconv.Itoa(capOne)) {
		t.Fatalf("escalation notice should carry the attempt count %d: %q", capOne, escNotice)
	}
	ep = sentinelBudget(t, s)[todo.ID]
	if !ep.Escalated || ep.Pending {
		t.Fatalf("after cap sweep = %+v, want escalated true pending false", ep)
	}

	// Sweep 3: the durable Escalated flag suppresses a duplicate emission; the digest may be gathered asynchronously,
	// so give the repeat sweep a moment and count rendered interrupted notices (exactly one escalation).
	s.maybeSentinelRecovery(ctx, todo, agents, machineSessions{}, time.Now().Add(2*time.Second))
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		count := 0
		for _, n := range f.notices() {
			if strings.Contains(n, "signal=interrupted") && strings.Contains(n, "No response requested.") {
				count++
			}
		}
		if count == 1 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	count := 0
	for _, n := range f.notices() {
		if strings.Contains(n, "signal=interrupted") && strings.Contains(n, "No response requested.") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("escalation notice count after a repeat sweep = %d, want exactly 1; notices=%v", count, f.notices())
	}
}

// Round-3 P2: an episode armed before the task was closed and reopened carries the old ReopenedAt generation; after
// reopen the planner must discard it instead of nudging the new stretch.
func TestSentinelRecoveryDropsEpisodeAfterReopen(t *testing.T) {
	withSentinelGap(t, 0)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	oldGen := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	// Simulate the task having been reopened with a newer ReopenedAt.
	reopened := time.Now().UTC()
	todo.ReopenedAt = &reopened
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "old", WorkKey: "old-w", Pending: true, ReopenedAt: oldGen,
	}})

	s.maybeSentinelRecovery(ctx, todo, sentinelTestAgents(), machineSessions{}, time.Now())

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
	s, _, todo := newSentinelService(t)
	ctx := context.Background()
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{
		todo.ID:     sentinelEpisode{EpisodeKey: "open", Pending: true},
		"done-task": sentinelEpisode{EpisodeKey: "done", Attempts: 2, Escalated: true},
		"deleted":   sentinelEpisode{EpisodeKey: "deleted", Pending: true},
	})

	s.pruneSentinelRecovery(ctx, map[string]bool{todo.ID: true})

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
	s.pruneSentinelRecovery(ctx, nil)
	if got := sentinelBudget(t, s); len(got) != 1 {
		t.Fatalf("nil openIDs must not delete episodes, doc = %+v", got)
	}
}

// The cap is clamped to [1,3] and defaults to 2.
func TestSentinelRecoveryCapClamp(t *testing.T) {
	if got := sentinelRecoveryCap(Settings{}); got != sentinelRecoveryMaxNudgesDefault {
		t.Fatalf("default cap = %d, want %d", got, sentinelRecoveryMaxNudgesDefault)
	}
	for _, tc := range []struct{ in, want int }{
		{0, 1}, {-5, 1}, {1, 1}, {2, 2}, {3, 3}, {99, 3},
	} {
		n := tc.in
		if got := sentinelRecoveryCap(Settings{SentinelRecoveryMaxNudges: &n}); got != tc.want {
			t.Fatalf("cap(%d) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

// The rendered prompt (from the prompts template) and escalation text carry the stable marker and the sentinel name.
func TestSentinelRecoveryText(t *testing.T) {
	p := prompts.RenderSentinelRecovery(prompts.SentinelRecovery{
		Marker:  sentinelRecoveryPromptMarker,
		Attempt: 1,
		Cap:     2,
	})
	if !strings.HasPrefix(p, sentinelRecoveryPromptMarker) || !strings.Contains(p, "resume attempt 1 of 2") {
		t.Fatalf("resume prompt malformed: %q", p)
	}
	d := sentinelEscalationDetail(2)
	if !strings.Contains(d, "No response requested.") || !strings.Contains(d, "2") {
		t.Fatalf("escalation detail malformed: %q", d)
	}
	if id := sentinelRecoveryMsgID("todo1", "ep", 1); !strings.Contains(id, "sentinel-recovery:todo1:ep:1") {
		t.Fatalf("msg id malformed: %q", id)
	}
}
