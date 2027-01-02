//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestAgentInterrupt(t *testing.T) {
	s, f := newQuietService(t)
	agent := boxAgent("s1abcdef")
	check := func(target proto.Session, then string, refused bool, sends ...string) {
		t.Helper()
		f.setSessions("box", target)
		_, err := runJSON(t, s, "conv1", "agent_interrupt", map[string]any{"machine": "box", "session_id": target.SessionID, "then": then})
		if (err != nil) != refused || !slices.Equal(f.interrupted(), []string{"box/s1abcdef"}) ||
			!slices.Equal(sentToAgent(f), sends) || len(s.pendingQuestions()) != 0 {
			t.Fatalf("%s then %q: err=%v stops=%v sent=%q", target.SessionID, then, err, f.interrupted(), sentToAgent(f))
		}
	}
	const first, next = "别等 CI 了，先把测试修好", "接着做"
	working := agent
	working.Status, working.State = proto.StatusWorking, proto.StateWorking
	check(working, first, false, first)
	check(agent, "", false, first)
	check(agent, next, false, first, next)
	check(proto.Session{SessionID: "asst0001", MachineID: "box", Assistant: true, Status: proto.StatusWorking}, "", true, first, next)
	readOnly := proto.Session{SessionID: "ro000001", MachineID: "box", Status: proto.StatusWorking, SourceKind: "codex_history",
		Capabilities: &proto.SessionCapabilities{Read: true}, ReadOnlyReason: "history"}
	check(readOnly, "", true, first, next)
	readOnly.Capabilities = &proto.SessionCapabilities{Read: true, Interrupt: true}
	check(readOnly, next, true, first, next)
	if got := sentSources(f); !slices.Equal(got, []string{"conversation conv1", "conversation conv1"}) {
		t.Fatalf("sources: %q", got)
	}
}

const interruptFollowUp = `{"machine":"box","session_id":"worker-1","then":"Review the $500 budget."}`

// Count only reads of the target. The first authorizes the follow-up, the second rechecks it.
// For a change during the stop, the fake runs the same hook before replying to session.interrupt.
func interruptBoundary(t *testing.T, transfer bool, stage string) (*Service, *fakeHub, *atomic.Bool) {
	f := newFakeHub().withMachine()
	f.setSessions("server", proto.Session{SessionID: "conv1", Cwd: assistantHome, Assistant: true})
	s := New(Options{Hub: f, Logf: testLogf(t)})
	s.noBackground = true
	if stage == "initial" {
		s.noInfoTag = false
		f.fakeModel(t)
		f.mu.Lock()
		f.infoTag = `{"categories":["finance"]}`
		f.mu.Unlock()
	}
	setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "conv1", "server" })
	agent := boxAgent("worker-1")
	agent.Status, agent.State = proto.StatusWorking, proto.StateWorking
	f.setSessions("box", agent)
	task := onBoxTask(t, s, agent.SessionID, "conv1", false)
	var changed atomic.Bool
	change := func() {
		if !changed.CompareAndSwap(false, true) {
			return
		}
		if transfer {
			if err := s.superviseTodo(t.Context(), task.ID, "another-supervisor", nil, 0); err != nil {
				t.Error(err)
			}
		} else {
			moved := agent
			moved.Space = SpaceHealth
			f.setSessions("box", moved)
		}
	}
	if stage == "stopping" {
		f.beforeNodeCall("session.interrupt", func(context.Context, DeviceCall) error {
			change()
			return nil
		})
	} else {
		var reads atomic.Int32
		f.mu.Lock()
		f.beforeSessionGetCall = func(machine, id string) {
			if machine != "box" || id != agent.SessionID {
				return
			}
			n := reads.Add(1)
			if stage == "initial" && n == 1 || stage == "recheck" && n == 2 {
				change()
			}
		}
		f.mu.Unlock()
	}
	return s, f, &changed
}

func TestAgentInterruptOwnedFollowUpRechecksBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, stage string
		transfer    bool
		stops       int
	}{
		{"supervision changes", "recheck", true, 0}, {"target space changes", "recheck", false, 0},
		{"target space changes while stopping", "stopping", false, 1}, {"supervision changes while stopping", "stopping", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, changed := interruptBoundary(t, tc.transfer, tc.stage)
			_, err := s.runTool(t.Context(), "server", "conv1", "agent_interrupt", json.RawMessage(interruptFollowUp))
			if !changed.Load() || err == nil || len(f.interrupted()) != tc.stops || len(sentToAgent(f)) != 0 || len(s.pendingQuestions()) != 0 {
				t.Fatalf("changed=%v err=%v interrupts=%v sends=%q", changed.Load(), err, f.interrupted(), sentToAgent(f))
			}
		})
	}
}

func TestAgentInterruptBoundaryChangeDuringInitialCheckRequiresOwnerCard(t *testing.T) {
	for name, transfer := range map[string]bool{"supervision changes": true, "target space changes": false} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			s, f, mutated := interruptBoundary(t, transfer, "initial")
			done := make(chan error, 1)
			go func() {
				_, err := s.runTool(ctx, "server", "conv1", "agent_interrupt", json.RawMessage(interruptFollowUp))
				done <- err
			}()
			card, ok := awaitCard(s)
			if !ok || card.ToolName != "agent_interrupt" || card.SessionID != "conv1" || !card.OwnerProposal {
				t.Fatalf("expected an owner confirmation card when boundary changes during initial check, got %+v", card)
			}
			if !mutated.Load() {
				t.Fatal("test hook did not trigger the boundary change")
			}
			if len(f.interrupted()) != 0 || len(sentToAgent(f)) != 0 {
				t.Fatalf("interrupt or follow-up reached the node before confirmation: interrupts=%v sends=%q", f.interrupted(), sentToAgent(f))
			}
			if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: json.RawMessage(`{"allow":false}`)}); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil || len(f.interrupted()) != 0 || len(sentToAgent(f)) != 0 {
				t.Fatalf("declined interrupt: err=%v interrupts=%v sends=%q", err, f.interrupted(), sentToAgent(f))
			}
		})
	}
}

// agent_supervise makes an agent the main conversation did not hand out one of its supervised tasks (a todo with
// the agent, a card in the feed), whose report gets to the main conversation in a Supervision message; on its own task it
// sets the criteria; another conversation's task stays theirs, and only the main conversation supervises.
func TestAgentSuperviseAndReport(t *testing.T) {
	s, f := newQuietService(t)
	ctx := context.Background()
	f.setSessions("box", proto.Session{SessionID: "s1abcdef", MachineID: "box", Cwd: "/code/app", Agent: "claude", Title: "修登录页",
		Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: time.Now()})

	// Not supervised yet: a report reaches nobody, and says so without failing.
	if res := s.agentTool(ctx, "box", "s1abcdef", "report_to_supervisor", json.RawMessage(`{"kind":"question","text":"用哪个分支？"}`)); res.IsError {
		t.Fatalf("unsupervised report: %+v", res)
	}

	if _, err := runJSON(t, s, "conv2", "agent_supervise", map[string]any{"machine": "box", "session_id": "s1abcdef"}); err == nil {
		t.Fatal("supervised from another conversation")
	}
	res, err := runJSON(t, s, "conv1", "agent_supervise", map[string]any{"machine": "box", "session_id": "s1abcdef",
		"done_when": []string{"PR 合并到 master"}, "expect_minutes": 30})
	if err != nil {
		t.Fatal(err)
	}
	todo := onlyTodo(s)
	if !strings.Contains(res, todo.ID) || todo.Title != "修登录页" || todo.Origin != "conv1" || len(todo.Agents) != 1 ||
		todo.Agents[0].SessionID != "s1abcdef" {
		t.Fatalf("task: %s\n%+v", res, todo)
	}
	if v := todo.Supervision; v == nil || v.Supervisor != "conv1" || len(v.DoneWhen) != 1 || v.ExpectMinutes != 30 {
		t.Fatalf("supervision: %+v", todo.Supervision)
	}
	if !strings.Contains(feedKinds(s, "conv1"), "task") {
		t.Fatalf("feed: %s", feedKinds(s, "conv1"))
	}

	// Again on its own task: the criteria change, no second todo.
	if res, err := runJSON(t, s, "conv1", "agent_supervise", map[string]any{"machine": "box", "session_id": "s1abcdef",
		"done_when": []string{"PR 合并到 master", "截图贴进 PR"}}); err != nil || !strings.Contains(res, "already works for your task") {
		t.Fatalf("again: %s %v", res, err)
	}
	if v := todoNow(s, todo.ID).Supervision; len(v.DoneWhen) != 2 || v.ExpectMinutes != 30 {
		t.Fatalf("updated: %+v", v)
	}
	if n := len(s.book().ConversationHistory(ctx, "*")); n != 1 {
		t.Fatalf("%d todos", n)
	}

	// Its report goes to the main conversation as a Supervision message.
	args := `{"kind":"question","text":"两种走法：A 先灰度，B 直接全量。选哪个？","evidence":["https://github.com/o/r/pull/901"],"step":2,"steps":5}`
	if res := s.agentTool(ctx, "box", "s1abcdef", "report_to_supervisor", json.RawMessage(args)); res.IsError {
		t.Fatalf("report: %+v", res)
	}
	waitFor(t, "the message", func() bool { return len(f.notices()) == 1 })
	n := f.notices()[0]
	for _, want := range []string{"📋 督办", "任务「修登录页」", "Agent 主动向你汇报：要你拍板（第 2/5 步）", "A 先灰度，B 直接全量",
		"- https://github.com/o/r/pull/901", "验收标准用 task_get 取原文", "signal=report"} {
		if !strings.Contains(n, want) {
			t.Errorf("message lacks %q:\n%s", want, n)
		}
	}

	// A bad kind or an empty text is refused; too many reports in the window are too.
	for _, bad := range []string{`{"kind":"chat","text":"x"}`, `{"kind":"progress","text":"  "}`} {
		if res := s.agentTool(ctx, "box", "s1abcdef", "report_to_supervisor", json.RawMessage(bad)); !res.IsError {
			t.Fatalf("%s accepted", bad)
		}
	}
	for i := 1; i < reportLimit; i++ {
		if res := s.agentTool(ctx, "box", "s1abcdef", "report_to_supervisor", json.RawMessage(`{"kind":"progress","text":"在跑测试"}`)); res.IsError {
			t.Fatalf("report %d: %+v", i, res)
		}
	}
	if res := s.agentTool(ctx, "box", "s1abcdef", "report_to_supervisor", json.RawMessage(`{"kind":"progress","text":"在跑测试"}`)); !res.IsError {
		t.Fatal("the limit let one more through")
	}

	// Another conversation's task stays that conversation's.
	other, err := s.createTodo(ctx, "别人的", "x", "conv2", "")
	if err != nil {
		t.Fatal(err)
	}
	f.setSessions("box", proto.Session{SessionID: "s2abcdef", MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusIdle})
	if err := s.linkTodoAgent(ctx, other.ID, "box", "s2abcdef", "别人的", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	if _, err := runJSON(t, s, "conv1", "agent_supervise", map[string]any{"machine": "box", "session_id": "s2abcdef"}); err == nil ||
		!strings.Contains(err.Error(), "another conversation") {
		t.Fatalf("took another conversation's task: %v", err)
	}
}

// A newer report replaces only a waiting one of its own kind: a progress report does not push a question out.
func TestReportSignalIDs(t *testing.T) {
	q := supervisequeue.Signal{Todo: "todo_1", Kind: supervisequeue.SigReport, Report: supervisequeue.UpReportQuestion}
	p := supervisequeue.Signal{Todo: "todo_1", Kind: supervisequeue.SigReport, Report: supervisequeue.UpReportProgress}
	if q.ID() == p.ID() {
		t.Fatal("a progress report replaces a question")
	}
	if !relay.SignalClass(q).AtOnce() || relay.SignalClass(p).AtOnce() {
		t.Fatal("urgency")
	}
	if (supervisequeue.Signal{Todo: "todo_1", Kind: supervisequeue.SigIdle}).ID() != "todo_1|idle" || (supervisequeue.Signal{Todo: "todo_1", Kind: supervisequeue.SigParkedDue, Key: "k" + supervisequeue.WakeRefusalSuffix}).ID() != "todo_1|parked_due@k"+supervisequeue.WakeRefusalSuffix {
		t.Fatal("other signals' ids changed")
	}
}

// Two questions before the Supervision message goes are both in it, with both reports' evidence; a progress report beside
// them is its own entry.
func TestReportsOfAKindAreJoined(t *testing.T) {
	a := supervisequeue.Signal{Todo: "todo_1", Kind: supervisequeue.SigReport, Report: supervisequeue.UpReportQuestion, Key: "1", Detail: "用哪个分支？", Evidence: []string{"pr/1"},
		Step: 2, Steps: 5}
	b := supervisequeue.Signal{Todo: "todo_1", Kind: supervisequeue.SigReport, Report: supervisequeue.UpReportQuestion, Key: "2", Detail: "要不要先停写？", Evidence: []string{"pr/1", "log"}}
	g := supervisequeue.JoinReports(a, b)
	if !strings.Contains(g.Detail, "用哪个分支？") || !strings.Contains(g.Detail, "要不要先停写？") || len(g.Evidence) != 2 || g.Step != 2 || g.Key != "2" {
		t.Fatalf("joined: %+v", g)
	}
	merged := supervisequeue.MergeSignals([]supervisequeue.Signal{a}, []supervisequeue.Signal{b, {Todo: "todo_1", Kind: supervisequeue.SigReport, Report: supervisequeue.UpReportProgress, Key: "3", Detail: "跑测试"}})
	if len(merged) != 2 || !strings.Contains(merged[0].Detail, "用哪个分支？") || !strings.Contains(merged[0].Detail, "要不要先停写？") {
		t.Fatalf("merged: %+v", merged)
	}
}

// A report is the task's progress (step, kind, a line of its text) on the ledger the apps get, without touching what
// the ledger's review is keyed on; a ledger write afterwards keeps it.
func TestReportIsTheTasksProgress(t *testing.T) {
	s, _ := newQuietService(t)
	ctx := context.Background()
	todo, err := s.createTodo(ctx, "迁移数据库", "x", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	s.superviseTodo(ctx, todo.ID, "conv1", []string{"迁移完成"}, 0)
	if err := s.linkTodoAgent(ctx, todo.ID, "box", "s1abcdef", "迁移数据库", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	before := todoNow(s, todo.ID).Supervision.UpdatedAt
	res := s.agentTool(ctx, "box", "s1abcdef", "report_to_supervisor", json.RawMessage(`{"kind":"progress","text":"在跑迁移脚本\n第二行","step":3,"steps":5}`))
	if res.IsError {
		t.Fatalf("report: %+v", res)
	}
	v := todoNow(s, todo.ID).Supervision
	if p := v.Progress; p == nil || p.Kind != "progress" || p.Step != 3 || p.Steps != 5 || p.Text != "在跑迁移脚本 第二行" || p.At.IsZero() {
		t.Fatalf("progress: %+v", v.Progress)
	}
	if !v.UpdatedAt.Equal(before) {
		t.Fatal("the report moved the ledger's updated_at (the review key)")
	}
	if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *todobook.Supervision) bool { v.ExpectMinutes = 40; return true }); err != nil {
		t.Fatal(err)
	}
	if v := todoNow(s, todo.ID).Supervision; v.Progress == nil || v.Progress.Step != 3 || v.ExpectMinutes != 40 {
		t.Fatalf("after a ledger write: %+v", v)
	}
	raw, _ := json.Marshal(formatTodo(todoNow(s, todo.ID)))
	if !strings.Contains(string(raw), `"progress":{"kind":"progress","step":3,"steps":5`) {
		t.Fatalf("the apps do not get it: %s", raw)
	}
	// Progress stays off the conversation's stream; a question goes in it.
	if strings.Contains(feedKinds(s, "conv1"), "report") {
		t.Fatalf("a progress report is in the feed: %s", feedKinds(s, "conv1"))
	}
	if res := s.agentTool(ctx, "box", "s1abcdef", "report_to_supervisor", json.RawMessage(`{"kind":"question","text":"要不要先停写？"}`)); res.IsError {
		t.Fatalf("question: %+v", res)
	}
	if !strings.Contains(feedKinds(s, "conv1"), "report") {
		t.Fatalf("the question is not in the feed: %s", feedKinds(s, "conv1"))
	}
	if p := todoNow(s, todo.ID).Supervision.Progress; p.Kind != "question" || p.Step != 0 {
		t.Fatalf("progress after the question: %+v", p)
	}
}

// Redirecting the agent of this conversation's task shows in its feed as a line to the task, marked as cutting in.
func TestInterruptOfATaskIsInTheFeed(t *testing.T) {
	s, f := newQuietService(t)
	ctx := context.Background()
	working := boxAgent("s1abcdef")
	working.Status, working.State = proto.StatusWorking, proto.StateWorking
	f.setSessions("box", working)
	onBoxTask(t, s, working.SessionID, "conv1", false)
	if _, err := runJSON(t, s, "conv1", "agent_interrupt", map[string]any{"machine": "box", "session_id": "s1abcdef", "then": "先修测试"}); err != nil {
		t.Fatal(err)
	}
	items, _, err := s.feed(ctx, "conv1", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var routed string
	for _, it := range items {
		if it.Kind == feedRouted {
			routed = string(it.Body)
		}
	}
	if routed != `{"from":"assistant","interrupted":true,"machine_id":"box","session_id":"s1abcdef","text":"先修测试"}` {
		t.Fatalf("routed: %q (%s)", routed, feedKinds(s, "conv1"))
	}
	// Stopping without a new instruction adds nothing.
	n := len(items)
	if _, err := runJSON(t, s, "conv1", "agent_interrupt", map[string]any{"machine": "box", "session_id": "s1abcdef"}); err != nil {
		t.Fatal(err)
	}
	if items, _, _ := s.feed(ctx, "conv1", time.Time{}); len(items) != n {
		t.Fatalf("a bare stop added to the feed: %s", feedKinds(s, "conv1"))
	}
}

// Observe the settle wait on the bubble clock and the actual node calls, including sends the node queues.
func TestAgentInterruptReportsOnlyAnEndedTurnAsStopped(t *testing.T) {
	supervisedBubble(t, func(t *testing.T, s *Service, f *fakeHub, _ todobook.Todo) {
		working := boxAgent("s1abcdef")
		working.Status, working.State = proto.StatusWorking, proto.StateWorking
		const next = "先修测试"
		for _, tc := range []struct {
			stop, then string
			queued     bool
		}{
			{"pending", "", false}, {"pending", next, true}, {"caught up", next, false}, {"settled", next, true},
			{"background", "", false}, {"background", next, false}, {"background", next, true}, {"failed", "", false}, {"failed", next, false},
		} {
			f.setSessions("box", working)
			f.answerNode("session.interrupt", func(string, json.RawMessage) (any, error) {
				switch tc.stop {
				case "caught up":
					go f.setSessions("box", boxAgent(working.SessionID))
				case "background":
					return nil, &rpc.Error{Code: proto.CodeTurnOverBackground}
				case "failed":
					return nil, errors.New("stop failed")
				}
				return map[string]bool{"ok": true, "settled": tc.stop == "settled"}, nil
			})
			f.answerNode(DeviceSessionSend, func(string, json.RawMessage) (any, error) {
				return map[string]bool{"ok": true, "queued": tc.queued}, nil
			})
			before, stops, start := len(sendsTo(f, "box", working.SessionID)), len(f.interrupted()), time.Now()
			_, err := runJSON(t, s, "conv1", "agent_interrupt", map[string]any{"machine": "box", "session_id": working.SessionID, "then": tc.then})
			var want []string
			if tc.then != "" && tc.stop != "failed" {
				want = []string{prompts.MessageSourceText(tc.then, prompts.SentSource("conv1", tc.then))}
			}
			sent := sendsTo(f, "box", working.SessionID)[before:]
			if (err != nil) != (tc.stop == "failed") || !slices.Equal(f.interrupted()[stops:], []string{"box/s1abcdef"}) ||
				!slices.Equal(sent, want) || (time.Since(start) >= interruptSettleWait) != (tc.stop == "pending") {
				t.Fatalf("%+v: err=%v stops=%v sends=%q wait=%v", tc, err, f.interrupted()[stops:], sent, time.Since(start))
			}
		}
	})
}

// agent_send to an agent whose runtime only queued the message behind its turn says it is queued, not sent (#8097).
func TestAgentSendSaysQueued(t *testing.T) {
	s, f := newQuietService(t)
	f.setSessions("box", proto.Session{SessionID: "s1abcdef", MachineID: "box", Cwd: "/code/app", Agent: "pi",
		Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: time.Now()})
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Title: "Lead"}) // the caller relay_from names (#25790)
	var sent map[string]any
	f.answerNode(DeviceSessionSend, func(_ string, p json.RawMessage) (any, error) {
		return map[string]any{"ok": true, "queued": true}, json.Unmarshal(p, &sent)
	})
	res, err := runJSON(t, s, "conv1", "agent_send", map[string]any{"machine": "box", "session_id": "s1abcdef", "text": "看一下 CI"})
	if err != nil || !strings.HasPrefix(res, "Queued for") || sent["relay_from"] != "Lead" {
		t.Fatalf("queued: %s %v %v", res, err, sent)
	}
}

func TestAgentSendMessageAlias(t *testing.T) {
	for _, tc := range []struct {
		name string
		text any
		msg  any
		want string
	}{
		{name: "message only", msg: "  from alias  ", want: "  from alias  "},
		{name: "blank text", text: "  ", msg: "from alias", want: "from alias"},
		{name: "text wins", text: "from text", msg: "from alias", want: "from text"},
		{name: "text with unused non-string alias", text: "from text", msg: 42, want: "from text"},
		{name: "both blank", text: "", msg: " "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := newQuietService(t)
			f.setSessions("box", proto.Session{SessionID: "s1abcdef", MachineID: "box", Cwd: "/code/app",
				Agent: "pi", Status: proto.StatusIdle, UpdatedAt: time.Now()})
			args := map[string]any{"machine": "box", "session_id": "s1abcdef", "message": tc.msg}
			if tc.text != nil {
				args["text"] = tc.text
			}
			_, err := runJSON(t, s, "conv1", "agent_send", args)
			if tc.want == "" {
				if err == nil || err.Error() != "text is empty" || len(f.agentSent) != 0 {
					t.Fatalf("empty message: error = %v, sends = %v", err, f.agentSent)
				}
				return
			}
			if err != nil || len(f.agentSent) != 1 || agentWords(f.agentSent[0]) != tc.want {
				t.Fatalf("send error = %v, sends = %v; want text %q", err, f.agentSent, tc.want)
			}
		})
	}
}
