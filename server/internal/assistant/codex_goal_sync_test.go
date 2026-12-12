package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codexgoal"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

type goalSyncDevices struct {
	fakeDevices
	mu            sync.Mutex
	calls         []assistantwire.GoalSyncParams
	fail          bool
	failNext      int
	attempts      int
	unchanged     bool
	terminalCode  assistantwire.GoalSyncErrorCode
	terminalError string
	sessions      map[string]proto.Session
}

func (d *goalSyncDevices) Has(id string) bool { return id == "box" }

func (d *goalSyncDevices) Canonical(id string) string { return id }

func (d *goalSyncDevices) Summary(id string) (devices.Summary, bool) {
	return devices.Summary{ID: id, GoalSync: true}, id == "box"
}

func (d *goalSyncDevices) Session(machine, session string) (proto.Session, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s, ok := d.sessions[session]
	return s, ok
}

func (d *goalSyncDevices) Sessions(string) (out []proto.Session, ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, session := range d.sessions {
		out = append(out, session)
	}
	return out, true
}

func (d *goalSyncDevices) AppendSessions(dst []proto.Session, machine string) ([]proto.Session, bool) {
	sessions, ok := d.Sessions(machine)
	return append(dst, sessions...), ok
}

func (d *goalSyncDevices) CallNode(_ context.Context, _, method string, raw json.RawMessage) (json.RawMessage, error) {
	if method != assistantwire.NodeGoalSync {
		return json.RawMessage(`{}`), nil
	}
	var p assistantwire.GoalSyncParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	d.mu.Lock()
	d.calls = append(d.calls, p)
	d.attempts++
	fail := d.fail || d.failNext >= d.attempts
	code := d.terminalCode
	termErr := d.terminalError
	d.mu.Unlock()
	if code != "" {
		return json.Marshal(assistantwire.GoalSyncReply{
			Action: assistantwire.GoalSyncFailed, Code: code,
			Error: assistantwire.GoalSyncError(termErr),
		})
	}
	if fail {
		return nil, context.DeadlineExceeded
	}
	reply := assistantwire.GoalSyncReply{Action: assistantwire.GoalSyncUnchanged}
	switch {
	case p.Waiting:
		reply.Action = assistantwire.GoalSyncPaused
	case !d.unchanged:
		reply.Action = assistantwire.GoalSyncResumed
	}
	return json.Marshal(reply)
}

func (d *goalSyncDevices) snapshot() []assistantwire.GoalSyncParams {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]assistantwire.GoalSyncParams(nil), d.calls...)
}

func goalSyncTodo(waiting bool) Todo {
	t := Todo{
		ID: "todo-goal-sync", Origin: "conv1",
		Agents: []TodoAgent{{MachineID: "box", SessionID: "thread-1"}},
	}
	if waiting {
		at := time.Now().UTC()
		t.Supervision = &Supervision{State: reviewParked, Reviews: []TaskReview{{
			Verdict: reviewParked, At: at,
		}}}
	}
	return t
}

func newGoalSyncService() (*Service, *goalSyncDevices) {
	d := &goalSyncDevices{sessions: map[string]proto.Session{
		"thread-1": {SessionID: "thread-1", Agent: "codex", Goal: &proto.GoalInfo{Status: proto.GoalActive}},
	}}
	s := &Service{devs: d}
	s.logf = func(string, ...any) {}
	s.goalSyncReportFailure = func(Todo, SessionRef, string) {}
	return s, d
}

func TestCodexGoalSyncTaskParkAndWake(t *testing.T) {
	s, d := newGoalSyncService()
	ctx := context.Background()
	parked := goalSyncTodo(true)
	s.syncCodexGoalsForTask(ctx, parked)
	s.syncCodexGoalsForTask(ctx, parked) // an unrelated task write in the same park
	calls := d.snapshot()
	if len(calls) != 1 || !calls[0].Waiting || calls[0].Generation == "" {
		t.Fatalf("park calls = %+v, want one pause with a generation", calls)
	}
	wake := goalSyncTodo(false)
	s.syncCodexGoalsForTask(ctx, wake)
	s.syncCodexGoalsForTask(ctx, wake)
	calls = d.snapshot()
	if len(calls) != 2 || calls[1].Waiting || !strings.HasPrefix(calls[1].Generation, "wake:park:") || !calls[1].WakeCheck {
		t.Fatalf("wake calls = %+v, want one checked resume after the pause", calls)
	}
}

func TestCodexGoalSyncFailureIsNotRetriedForSameGeneration(t *testing.T) {
	s, d := newGoalSyncService()
	d.fail = true
	task := goalSyncTodo(true)
	for i := 0; i < 3; i++ {
		s.syncCodexGoalsForTask(context.Background(), task)
	}
	if got := len(d.snapshot()); got != 1 {
		t.Fatalf("failed park sent %d calls, want 1", got)
	}
	// A new wait generation is a new state and may be attempted once.
	task.Supervision.Reviews[0].At = task.Supervision.Reviews[0].At.Add(time.Hour)
	s.syncCodexGoalsForTask(context.Background(), task)
	if got := len(d.snapshot()); got != 2 {
		t.Fatalf("new park generation sent %d total calls, want 2", got)
	}
}

func TestCodexGoalWakeRetriesTransientFailureAndStopsAtThree(t *testing.T) {
	oldDelay := goalResumeRetryDelay
	goalResumeRetryDelay = time.Millisecond
	t.Cleanup(func() { goalResumeRetryDelay = oldDelay })

	s, d := newGoalSyncService()
	task := goalSyncTodo(true)
	ref := SessionRef{MachineID: "box", SessionID: "thread-1"}
	params := assistantwire.GoalSyncParams{SessionID: "thread-1", Waiting: false, Generation: "wake:park-1", WakeCheck: true}
	d.failNext = 1
	if _, err := s.resumeCodexGoalForWake(context.Background(), task, ref, params); err != nil {
		t.Fatalf("second attempt should recover: %v", err)
	}
	calls := d.snapshot()
	if len(calls) != 2 || !calls[1].Retry {
		t.Fatalf("transient recovery calls = %+v", calls)
	}

	s2, d2 := newGoalSyncService()
	d2.fail = true
	reports := 0
	s2.goalSyncReportFailure = func(Todo, SessionRef, string) { reports++ }
	if _, err := s2.resumeCodexGoalForWake(context.Background(), task, ref, params); err == nil || !strings.Contains(err.Error(), "after 3 attempts") {
		t.Fatalf("persistent failure err = %v", err)
	}
	if _, err := s2.resumeCodexGoalForWake(context.Background(), task, ref, params); err == nil {
		t.Fatal("completed recovery failure was forgotten")
	}
	if got := len(d2.snapshot()); got != 3 || reports != 1 {
		t.Fatalf("attempts=%d reports=%d, want 3 and 1", got, reports)
	}
}

func TestTaskReviewParkPausesAndAgentWakeResumesGoal(t *testing.T) {
	s, _, task := newSupervisedService(t)
	a := task.Agents[0]
	machine, session := a.MachineID, a.SessionID
	row := proto.Session{SessionID: session, Agent: "codex", Status: proto.StatusIdle, Goal: &proto.GoalInfo{Status: proto.GoalActive}}
	s.devs = &goalSyncDevices{sessions: map[string]proto.Session{session: row}}
	d := s.devs.(*goalSyncDevices)
	s.goalSyncReportFailure = func(Todo, SessionRef, string) {}
	if _, err := reviewErr(s, task.ID, waitingPark()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "park reaches the Codex node", func() bool { return len(d.snapshot()) == 1 })
	calls := d.snapshot()
	if !calls[0].Waiting || calls[0].SessionID.String() != session {
		t.Fatalf("task_review park sync = %+v", calls[0])
	}
	// A real Agent-start transition ends the park and must send the matching resume.
	task = todoNow(s, task.ID)
	s.taskWorking(t.Context(), machine, session, startRow{})
	waitFor(t, "wake reaches the Codex node", func() bool { return len(d.snapshot()) == 2 })
	calls = d.snapshot()
	if calls[1].Waiting || !strings.HasPrefix(calls[1].Generation, "wake:park:") || !calls[1].WakeCheck {
		t.Fatalf("wake sync = %+v", calls[1])
	}
}

func TestTaskGoalWaitCoversStructuredWait(t *testing.T) {
	task := goalSyncTodo(false)
	task.Phase = assistantwire.TaskPhaseWaiting
	task.WaitState = &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitDate}
	waiting, generation := taskGoalWait(task)
	if !waiting || generation == "" || generation[:5] != "wait:" {
		t.Fatalf("structured wait = %v %q", waiting, generation)
	}
	task.WaitState = nil
	if waiting, _ := taskGoalWait(task); waiting {
		t.Fatal("cleared structured wait still counts as waiting")
	}
}

func newGoalSyncServiceWithStore(t *testing.T) (*Service, *goalSyncDevices, *memStore) {
	t.Helper()
	s, d := newGoalSyncService()
	st := &memStore{}
	s.setStore(func() Store { return st })
	return s, d, st
}

// storedTerminalDoc is the durable suppression document as the store keeps it.
func storedTerminalDoc(st Store) (doc map[string]map[string]any) {
	_, _ = st.Setting(context.Background(), codexgoal.SettingsKey, &doc)
	return doc
}

func TestCodexGoalSyncTerminalFailureSuppressedAcrossRestart(t *testing.T) {
	s, d, st := newGoalSyncServiceWithStore(t)
	started := time.Now().Add(-time.Hour).UTC()
	firstRow := proto.Session{
		SessionID: "thread-1", Agent: "codex",
		Goal: &proto.GoalInfo{Status: proto.GoalActive},
	}
	firstRow.SetStartedAt(started)
	d.sessions["thread-1"] = firstRow
	var reports int
	s.goalSyncReportFailure = func(Todo, SessionRef, string) { reports++ }
	d.terminalCode = assistantwire.GoalSyncErrorTerminalFinished
	d.terminalError = "电脑上这个 Agent 的终端已经结束，这次什么都没输入"

	task := goalSyncTodo(true)
	ctx := context.Background()
	s.syncCodexGoalsForTask(ctx, task)
	if got := len(d.snapshot()); got != 1 {
		t.Fatalf("first terminal failure sent %d calls, want 1", got)
	}
	if reports != 1 {
		t.Fatalf("terminal failure reported %d times in first process, want 1", reports)
	}
	doc := storedTerminalDoc(st)
	rec, ok := doc["box\x00thread-1"]
	if !ok || rec["code"] != string(assistantwire.GoalSyncErrorTerminalFinished) || rec["alerted"] != true {
		t.Fatalf("terminal suppression doc = %+v ok=%v", doc, ok)
	}

	// A manager restart loses the in-memory generation book but keeps the settings document.
	s2, _ := newGoalSyncService()
	s2.setStore(func() Store { return st })
	s2.devs = d
	s2.logf = func(string, ...any) {}
	s2.syncCodexGoalsForTask(ctx, task, true) // node reconnect reconciliation
	if got := len(d.snapshot()); got != 1 {
		t.Fatalf("restart reconciliation sent %d calls for a suppressed terminal session, want still 1", got)
	}

	// Reopening the terminal gives the session a new incarnation: suppression lifts and one probe runs.
	reopened := started.Add(time.Hour)
	row := d.sessions["thread-1"]
	row.SetStartedAt(reopened)
	d.sessions["thread-1"] = row
	d.terminalCode = ""
	d.terminalError = ""
	s2.syncCodexGoalsForTask(ctx, task, true)
	if got := len(d.snapshot()); got != 2 {
		t.Fatalf("reopened session sent %d calls total, want 2", got)
	}
	if _, ok := storedTerminalDoc(st)["box\x00thread-1"]; ok {
		t.Fatal("successful probe did not clear terminal suppression")
	}
}

func TestCodexGoalSyncTransientFailureStillRetriedAfterRestart(t *testing.T) {
	s, d, st := newGoalSyncServiceWithStore(t)
	d.fail = true // manager-side timeout: no terminal code
	task := goalSyncTodo(true)
	ctx := context.Background()
	s.syncCodexGoalsForTask(ctx, task)
	if got := len(d.snapshot()); got != 1 {
		t.Fatalf("first transient failure sent %d calls, want 1", got)
	}
	if doc := storedTerminalDoc(st); len(doc) != 0 {
		t.Fatalf("transient failure persisted terminal suppression: %+v", doc)
	}
	s2, _ := newGoalSyncService()
	s2.setStore(func() Store { return st })
	s2.devs = d
	s2.logf = func(string, ...any) {}
	s2.syncCodexGoalsForTask(ctx, task, true)
	if got := len(d.snapshot()); got != 2 {
		t.Fatalf("restart reconciliation sent %d calls for transient failure, want 2", got)
	}
}

func TestTaskGoalWaitGenerationStableAcrossRuntimeRefreshes(t *testing.T) {
	task := goalSyncTodo(false)
	task.Phase = assistantwire.TaskPhaseWaiting
	task.WaitState = &assistantwire.TaskWaitState{
		WaitingOn: assistantwire.WaitExternal,
		Target:    assistantwire.TaskWaitTarget{Ref: "external:job-1"},
		Until:     time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC),
	}
	_, first := taskGoalWait(task)
	if first == "" || first[:5] != "wait:" {
		t.Fatalf("generation = %q, want wait:<digest>", first)
	}
	// Every report/projection refreshes runtimeAt and UpdatedAt; the wait identity is unchanged.
	task.runtimeAt = time.Now().UTC()
	task.UpdatedAt = time.Now().UTC()
	_, second := taskGoalWait(task)
	if second != first {
		t.Fatalf("generation changed after runtime refresh: %q -> %q", first, second)
	}
	// A new deadline is a new wait generation.
	task.WaitState.Until = task.WaitState.Until.Add(time.Hour)
	_, third := taskGoalWait(task)
	if third == first {
		t.Fatalf("deadline change did not change generation %q", first)
	}
}

// TestCodexGoalWakeFenceSuppressesRacingSameEpisodePause reproduces #30468 end to end: the wake
// barrier confirms a real paused->active resume for wake:<gen>; a late sync still sees the parked
// task and sends Waiting:true with the bare <gen>. The fence swallows that pause while the episode
// is current; once the fence is cleared (the task snapshot leaves the wait or the TTL elapses), the
// same pause is delivered once.
func TestCodexGoalWakeFenceSuppressesRacingSameEpisodePause(t *testing.T) {
	s, d := newGoalSyncService()
	ctx := context.Background()
	ref := SessionRef{MachineID: "box", SessionID: "thread-1"}

	task := goalSyncTodo(true)
	_, gen := taskGoalWait(task)

	// The wake barrier performs the resume; the fake node answers Resumed and the fence arms.
	params := assistantwire.GoalSyncParams{SessionID: "thread-1", Waiting: false, Generation: "wake:" + gen, WakeCheck: true}
	if _, err := s.resumeCodexGoalForWake(ctx, task, ref, params); err != nil {
		t.Fatalf("resume barrier: %v", err)
	}
	if !s.goalSync.wakeFenced(ref, gen, time.Now()) {
		t.Fatal("confirmed resume did not arm a fence for the bare wait generation")
	}
	if s.goalSync.wakeFenced(ref, gen+"-new", time.Now()) {
		t.Fatal("fence matched a different wait generation")
	}
	resumeCalls := d.snapshot()
	if len(resumeCalls) != 1 || resumeCalls[0].Waiting {
		t.Fatalf("resume calls = %+v, want one waiting=false call", resumeCalls)
	}

	// A racing pause sync for the same episode is suppressed before any node call.
	s.syncCodexGoalsForTask(ctx, task)
	if calls := d.snapshot(); len(calls) != 1 {
		t.Fatalf("racing pause during fenced wake sent a call: %+v", calls)
	}

	// The wake turn ends: the fence is released; the re-evaluation sends the pause.
	if !s.goalSync.clearWakeFence(ref) {
		t.Fatal("release should report the armed fence")
	}
	s.syncCodexGoalsForTask(ctx, task)
	calls := d.snapshot()
	if len(calls) != 2 || !calls[1].Waiting || calls[1].Generation != gen {
		t.Fatalf("post-turn pause calls = %+v, want one pause with %s", calls, gen)
	}
}

// TestGoalWakeBeforeSendGuidesManualPausedGoal covers the prompt fallback: when the goal was
// paused before the barrier and the node reports unchanged (the guard did not own that pause,
// i.e. the owner paused it manually), the wake text gets the explicit "paused goal is not a stop"
// line. A real resumed goal gets no such line.
func TestGoalWakeBeforeSendGuidesManualPausedGoal(t *testing.T) {
	// Manual pause: the node leaves the goal paused (unchanged), so the guidance is appended.
	s, _, task := newSupervisedService(t)
	a := task.Agents[0]
	row := proto.Session{SessionID: a.SessionID, Agent: "codex", Goal: &proto.GoalInfo{Status: proto.GoalPaused}}
	d := &goalSyncDevices{unchanged: true, sessions: map[string]proto.Session{a.SessionID: row}}
	s.devs = d
	s.goalSyncReportFailure = func(Todo, SessionRef, string) {}
	params := map[string]any{"session_id": a.SessionID, "text": "[Persona wait_until] wake body"}
	if err := s.goalWakeBeforeSend(context.Background(), a.MachineID, DeviceSessionSend, params); err != nil {
		t.Fatalf("barrier: %v", err)
	}
	if !strings.Contains(params["text"].(string), "paused goal does not pause the task") {
		t.Fatalf("manual paused goal wake missing guidance: %v", params["text"])
	}

	// Guard-owned pause: the barrier confirms paused -> active, so no manual-pause warning.
	s2, _, task2 := newSupervisedService(t)
	a2 := task2.Agents[0]
	row2 := proto.Session{SessionID: a2.SessionID, Agent: "codex", Goal: &proto.GoalInfo{Status: proto.GoalPaused}}
	d2 := &goalSyncDevices{unchanged: false, sessions: map[string]proto.Session{a2.SessionID: row2}}
	s2.devs = d2
	s2.goalSyncReportFailure = func(Todo, SessionRef, string) {}
	params2 := map[string]any{"session_id": a2.SessionID, "text": "second wake"}
	if err := s2.goalWakeBeforeSend(context.Background(), a2.MachineID, DeviceSessionSend, params2); err != nil {
		t.Fatalf("barrier resume: %v", err)
	}
	if strings.Contains(params2["text"].(string), "paused goal does not pause the task") {
		t.Fatalf("successfully resumed goal must not carry the manual-pause warning: %v", params2["text"])
	}
}

// TestCodexGoalWakeFenceNotArmedForUnchangedResume proves a goal the node did not change (already
// active, or a pause this guard does not own) creates no fence, so a genuine waiting pause is
// still delivered.
func TestCodexGoalWakeFenceNotArmedForUnchangedResume(t *testing.T) {
	s, d := newGoalSyncService()
	d.unchanged = true
	ctx := context.Background()
	ref := SessionRef{MachineID: "box", SessionID: "thread-1"}
	task := goalSyncTodo(true)
	_, gen := taskGoalWait(task)
	params := assistantwire.GoalSyncParams{SessionID: "thread-1", Waiting: false, Generation: "wake:" + gen, WakeCheck: true}
	if _, err := s.resumeCodexGoalForWake(ctx, task, ref, params); err != nil {
		t.Fatalf("resume barrier: %v", err)
	}
	if s.goalSync.wakeFenced(ref, gen, time.Now()) {
		t.Fatal("unchanged resume must not arm the fence")
	}
	s.syncCodexGoalsForTask(ctx, task)
	if calls := d.snapshot(); len(calls) != 2 || !calls[1].Waiting {
		t.Fatalf("waiting pause after unchanged resume = %+v, want one pause", calls)
	}
}

// TestCodexGoalWakeFenceExpiresAndDoesNotFenceNewEpisode covers the safety net for a lost
// turn-end event and ensures a newer wait episode is never fenced by the old one.
func TestCodexGoalWakeFenceExpiresAndDoesNotFenceNewEpisode(t *testing.T) {
	ref := SessionRef{MachineID: "box", SessionID: "thread-1"}
	b := &goalSyncBook{}
	now := time.Now()
	b.armWakeFence(ref, "wake:wait:old", now)
	if !b.wakeFenced(ref, "wait:old", now) {
		t.Fatal("fence should match inside TTL")
	}
	if b.wakeFenced(ref, "wait:old", now.Add(goalWakeFenceTTL+time.Second)) {
		t.Fatal("expired fence must not block the pause")
	}
	b.armWakeFence(ref, "wake:wait:old", now)
	if b.wakeFenced(ref, "wait:new", now) {
		t.Fatal("a different generation must not be fenced by the old episode")
	}
	if !b.clearWakeFence(ref) {
		t.Fatal("clear should report the armed fence")
	}
	if b.clearWakeFence(ref) {
		t.Fatal("second clear must report no fence")
	}
}

// TestCodexGoalFencedPauseDoesNotPoisonDedupe proves the suppressed pause never records a sent
// generation: once the fence clears, the pause is still attempted exactly once.
func TestCodexGoalFencedPauseDoesNotPoisonDedupe(t *testing.T) {
	s, d := newGoalSyncService()
	ctx := context.Background()
	ref := SessionRef{MachineID: "box", SessionID: "thread-1"}
	task := goalSyncTodo(true)
	_, gen := taskGoalWait(task)
	s.goalSync.armWakeFence(ref, "wake:"+gen, time.Now())

	s.syncCodexGoalsForTask(ctx, task) // fenced: no call
	if len(d.snapshot()) != 0 {
		t.Fatalf("fenced sync sent calls: %+v", d.snapshot())
	}
	s.goalSync.clearWakeFence(ref)
	s.syncCodexGoalsForTask(ctx, task)
	calls := d.snapshot()
	if len(calls) != 1 || !calls[0].Waiting {
		t.Fatalf("after release want exactly one pause, got %+v", calls)
	}
	// A repeated task write with the same generation must not send a duplicate pause.
	s.syncCodexGoalsForTask(ctx, task)
	if got := len(d.snapshot()); got != 1 {
		t.Fatalf("duplicate pause sent %d calls, want 1", got)
	}
}
