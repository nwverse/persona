//go:build !assistant_shard || assistant_tools_prompts

package assistant

// Golden tests for the text a tool answers the model with (docs/assistant/prompts.md, "Tool results"): each tool's
// main outcomes and refusals, whole, compared byte for byte with testdata/prompts/tool_results/<tool>.golden. The
// model reads this text like a prompt, so it is locked here once; behaviour tests assert what the tool did (the
// task's state, the cards and pushes that went out, whether it was refused) and leave the wording to these files.
// After changing a tool's answer on purpose, regenerate with
//
//	UPDATE_GOLDEN=1 go test ./internal/assistant -run Golden
//
// and read the diff before committing it. All inputs are placeholders.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// toolResults collects one tool's answers, one section per outcome, for its golden file.
type toolResults struct {
	t        *testing.T
	tool     string
	planned  int
	sections []string
	names    map[string]bool
}

func newToolResults(t *testing.T, tool string) *toolResults {
	return &toolResults{t: t, tool: tool, names: map[string]bool{}}
}

var (
	toolResultTodoID = regexp.MustCompile(`\btodo_[0-9a-f]{6,}\b`)
	toolResultTime   = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2} [A-Z][a-z]{2} \d{2}:\d{2}\b`) // toolTimeLayout
)

// add records outcome name's answer, or, when err is set, its refusal: the error text the model gets as an error
// result, marked [error] in the heading. Ids and clock times are replaced with placeholders: they differ on every run.
func (r *toolResults) add(name, res string, err error) {
	r.t.Helper()
	if r.names[name] {
		r.t.Fatalf("%s: outcome %q twice", r.tool, name)
	}
	r.names[name] = true
	heading, text := "## "+name, res
	if err != nil {
		heading, text = heading+" [error]", err.Error()
	}
	text = toolResultTodoID.ReplaceAllString(text, "todo_<id>")
	text = toolResultTime.ReplaceAllString(text, "<time>")
	r.sections = append(r.sections, heading+"\n"+text+"\n")
}

// run runs one outcome in its own subtest, so each has its own service and cleanup.
func (r *toolResults) run(name string, f func(t *testing.T) (string, error)) {
	r.t.Helper()
	r.planned++
	r.t.Run(name, func(t *testing.T) {
		res, err := f(t)
		r.add(name, res, err)
	})
}

// check compares every outcome with the tool's golden file once all of them ran; a narrower -run leaves the file
// alone.
func (r *toolResults) check() {
	r.t.Helper()
	if r.t.Failed() {
		return
	}
	if len(r.sections) != r.planned {
		r.t.Logf("%s: %d of %d outcomes ran; the golden is compared only when all do", r.tool, len(r.sections), r.planned)
		return
	}
	golden(r.t, "tool_results/"+r.tool, strings.Join(r.sections, "\n"))
}

// task_review's answers to a decision for the owner (needs_user, or a rework past its rounds that becomes one): how
// it reached the owner (a Lark card, a push, held for the briefing, the main conversation told) and when a default is
// taken; and its refusals of a decision.
func TestGoldenTaskReviewResults(t *testing.T) {
	needsLarkLayer(t)
	r := newToolResults(t, "task_review")
	rollout := func() map[string]any {
		return map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "verdict": "needs_user", "reason": "先灰度还是直接全量", "recommend": "先灰度 10%"}
	}
	r.run("needs_user, a Lark card and a push", func(t *testing.T) (string, error) {
		s, f, todo, _, _ := conclusionService(t, false)
		waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
		return reviewTask(t, s, todo.ID, rollout()), nil
	})
	r.run("needs_user, no Lark bot, a push", func(t *testing.T) (string, error) {
		s, f, todo := newSupervisedService(t)
		waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
		return reviewTask(t, s, todo.ID, rollout()), nil
	})
	r.run("needs_user on priority, its default taken after a day", func(t *testing.T) (string, error) {
		s, f, todo := newSupervisedService(t)
		waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
		return reviewErr(s, todo.ID, rolloutDecision())
	})
	r.run("needs_user, a reversible deadline", func(t *testing.T) (string, error) {
		s, f, todo, _, _ := conclusionService(t, false)
		waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
		args := rollout()
		args["deadline"], args["reversible"] = "2h", true
		return reviewTask(t, s, todo.ID, args), nil
	})
	r.run("needs_user, a deadline that cannot be undone", func(t *testing.T) (string, error) {
		s, f, todo := newSupervisedService(t)
		waitsForReview(t, s, f, todo.ID, "要删掉旧的生产库表吗？")
		args := dropTableDecision()
		args["deadline"], args["reversible"] = "20h", false
		return reviewErr(s, todo.ID, args)
	})
	r.run("needs_user that is never taken by default", func(t *testing.T) (string, error) {
		s, f, todo := newSupervisedService(t)
		waitsForReview(t, s, f, todo.ID, "要删掉旧的生产库表吗？")
		return reviewErr(s, todo.ID, dropTableDecision())
	})
	r.run("can_wait, held for the briefing", func(t *testing.T) (string, error) {
		s, f, todo, _, _ := conclusionService(t, false)
		briefingOn(s, true)
		waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
		return reviewTask(t, s, todo.ID, waitingDecision()), nil
	})
	r.run("can_wait, held with no briefing on", func(t *testing.T) (string, error) {
		s, f, todo, _, _ := conclusionService(t, false)
		briefingOn(s, false)
		waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
		return reviewTask(t, s, todo.ID, waitingDecision()), nil
	})
	canWaitIgnored := func(briefing func(*Service), args func() map[string]any) func(t *testing.T) (string, error) {
		return func(t *testing.T) (string, error) {
			s, f, todo, _, _ := conclusionService(t, false)
			briefing(s)
			waitsForReview(t, s, f, todo.ID, "两种走法。")
			return reviewTask(t, s, todo.ID, args()), nil
		}
	}
	on := func(s *Service) { briefingOn(s, true) }
	r.run("can_wait ignored, it cannot be undone", canWaitIgnored(on, func() map[string]any {
		a := dropTableDecision()
		a["can_wait"] = true
		return a
	}))
	r.run("can_wait ignored, a deadline within 12 hours", canWaitIgnored(on, func() map[string]any {
		a := waitingDecision()
		a["deadline"], a["reversible"] = "11h", true
		return a
	}))
	r.run("can_wait ignored, the briefing comes too late", canWaitIgnored(func(s *Service) { briefingIn(s, 14*time.Hour, true) }, waitingDecision))
	r.run("can_wait ignored, no briefing within 24 hours", canWaitIgnored(func(s *Service) {
		day := int(time.Now().Add(48 * time.Hour).In(s.location(context.Background())).Weekday())
		if day == 0 {
			day = 7
		}
		setTasks(s, schedule.Task{ID: "morning", Title: "morning", Prompt: "p", Repeat: schedule.RepeatDaily, Time: "12:00", Weekdays: []int{day}, Enabled: true, Facts: true})
	}, func() map[string]any {
		a := waitingDecision()
		a["deadline"], a["reversible"] = "120h", true
		return a
	}))
	r.run("can_wait ignored, the hold could not be kept", func(t *testing.T) (string, error) {
		s, f, todo, _, _ := conclusionService(t, false)
		briefingOn(s, true)
		waitsForReview(t, s, f, todo.ID, "两种走法。")
		st := acceptPutFails()
		if err := st.memStore.PutSetting(context.Background(), settingsKey, s.settings(context.Background())); err != nil {
			t.Fatal(err)
		}
		s.setStore(func() Store { return st })
		setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
		return reviewTask(t, s, todo.ID, waitingDecision()), nil
	})
	r.run("can_wait, held for a direction lead", func(t *testing.T) (string, error) {
		s, f, todo := newLeaderService(t)
		briefingOn(s, true)
		waitsForReview(t, s, f, todo.ID, "两种走法。")
		return reviewAs(s, "lead1", todo.ID, waitingDecision())
	})
	background := func(bot bool) func(t *testing.T) (string, error) {
		return func(t *testing.T) (string, error) {
			var s *Service
			var f *fakeHub
			var todo todobook.Todo
			if bot {
				s, f, todo, _, _ = conclusionService(t, false)
				s.noBackground = false
				f.mu.Lock()
				f.made = 100
				f.mu.Unlock()
			} else {
				s, f, todo = newBackgroundService(t)
			}
			waitsForReview(t, s, f, todo.ID, "Two ways: roll out to 10% first, or to everyone.")
			bg := withBackgroundBG1(t, s, f)
			wakeRound(s, supervisequeue.Signal{Todo: todo.ID, Kind: supervisequeue.SigReview, Key: "legacy-review"})
			waitFor(t, "the background supervisor's message", func() bool { return len(f.noticesTo(bg)) == 1 })
			raw, _ := json.Marshal(map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "todo_id": todo.ID, "verdict": "needs_user",
				"why_owner": "priority", "reason": "Roll out to 10% first or to everyone", "recommend": "10% first",
				"options": []map[string]string{{"label": "10% first", "leads_to": "a day of watching before everyone gets it"},
					{"label": "Everyone now", "leads_to": "ships today, a bad build reaches everyone"}},
				"cost_of_waiting": "the fix ships a day later"})
			res := s.Tool(context.Background(), ToolCall{Name: "task_review", Arguments: raw, MachineID: "server", SessionID: bg})
			if res.IsError {
				return "", fmt.Errorf("%s", toolText(res))
			}
			return toolText(res), nil
		}
	}
	r.run("needs_user from the background supervisor, a Lark card", background(true))
	r.run("needs_user from the background supervisor, no Lark bot", background(false))
	r.run("rework past its rounds with a decision, a Lark card", func(t *testing.T) (string, error) {
		s, f, todo, _, _ := conclusionService(t, false)
		waitsForReview(t, s, f, todo.ID, "补了一部分")
		if _, _, err := s.updateSupervision(context.Background(), todo.ID, func(v *todobook.Supervision) bool { v.Round = todobook.MaxReworkRounds; return true }); err != nil {
			t.Fatal(err)
		}
		return reviewTask(t, s, todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "verdict": "rework", "note": "把深色截图补上，再跑一遍 CI",
			"why_owner": "priority", "reason": "返工了 2 轮还没做完，接下来怎么办", "recommend": "再返工一轮",
			"options":         []map[string]string{{"label": "就这样收下", "leads_to": "缺深色截图，直接合并"}, {"label": "再返工一轮", "leads_to": "再等大约半小时"}},
			"cost_of_waiting": "PR 一直开着"}), nil
	})
	r.run("rework past the overall safety cap with a decision", func(t *testing.T) (string, error) {
		s, f, todo := newSupervisedService(t)
		waitsForReview(t, s, f, todo.ID, "round 10 done")
		if _, _, err := s.updateSupervision(context.Background(), todo.ID, func(v *todobook.Supervision) bool { v.Round = todobook.MaxTotalReworkRounds; return true }); err != nil {
			t.Fatal(err)
		}
		return reviewTask(t, s, todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "verdict": "rework", "rework_kind": reworkExternalInput, "note": "yet another PR review cycle",
			"why_owner": "priority", "reason": "Reached 10 rework rounds on this PR; continue or close?", "recommend": "Pause and review scope",
			"cost_of_waiting": "PR stays open",
			"options": []map[string]string{{"label": "Pause and review scope", "leads_to": "Owner resets direction"},
				{"label": "Drop PR", "leads_to": "Cancel task"}}}), nil
	})
	r.run("needs_user the owner already answered in the Agent conversation", func(t *testing.T) (string, error) {
		s, f, todo := newSupervisedService(t)
		waitsForReview(t, s, f, todo.ID, "Waiting on owner reply.")
		askedAt := time.Now().Add(time.Second).UTC()
		f.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) {
			return map[string]any{"items": []proto.Item{
				{ID: "i1", Role: "assistant", Kind: proto.KindText, Text: "Should we enable the daily schedule after the maintenance window?", TS: askedAt},
				{ID: "i2", Role: "user", Kind: proto.KindText, Text: "Yes, enable it right after maintenance.", TS: askedAt.Add(time.Second)},
			}}, nil
		})
		return reviewErr(s, todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "verdict": "needs_user", "why_owner": whyPriority,
			"reason": "Should we enable the daily schedule after the maintenance window?", "recommend": "Enable",
			"cost_of_waiting": "Delays schedule.",
			"options":         []map[string]string{{"label": "Enable", "leads_to": "Starts daily run."}, {"label": "Hold", "leads_to": "Stays manual."}}})
	})
	r.run("needs_user that is no decision", func(t *testing.T) (string, error) {
		s, f, todo := newSupervisedService(t)
		waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
		return reviewErr(s, todo.ID, map[string]any{"verdict": "needs_user", "note": "等用户恢复工具权限"})
	})
	r.run("needs_user without its reason", func(t *testing.T) (string, error) {
		s, f, todo := newSupervisedService(t)
		waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
		args := rolloutDecision()
		delete(args, "reason")
		return reviewErr(s, todo.ID, args)
	})
	r.run("the decision the owner handed back, asked again", func(t *testing.T) (string, error) {
		s, f, todo := newSupervisedService(t)
		waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
		if _, err := reviewErr(s, todo.ID, rolloutDecision()); err != nil {
			t.Fatal(err)
		}
		before := len(f.notices())
		if rec := answerAsk(s, todo.ID, map[string]string{"response": "decide_yourself"}); rec.Code != http.StatusOK {
			t.Fatalf("answer: %d %s", rec.Code, rec.Body.String())
		}
		waitFor(t, "the owner_cannot_answer message", func() bool { return len(f.notices()) > before })
		return reviewErr(s, todo.ID, rolloutDecision())
	})
	r.run("a review from a conversation that did not hand the task out", func(t *testing.T) (string, error) {
		s, _, todo := newSupervisedService(t)
		return reviewAs(s, "conv2", todo.ID, waitingPark())
	})
	r.run("can_wait on accepted", func(t *testing.T) (string, error) {
		s, f, todo := newSupervisedService(t)
		waitsForReview(t, s, f, todo.ID, "做完了。")
		return reviewErr(s, todo.ID, map[string]any{"verdict": "accepted", "can_wait": true})
	})
	r.run("accepted while the work waits on the owner", func(t *testing.T) (string, error) {
		s, f, todo := newSupervisedService(t)
		stopOnOwner(t, s, f, todo.ID)
		return reviewErr(s, todo.ID, map[string]any{"verdict": "accepted", "note": "草稿写好了"})
	})
	r.run("needs_user while the work waits on the owner", func(t *testing.T) (string, error) {
		s, f, todo := newSupervisedService(t)
		stopOnOwner(t, s, f, todo.ID)
		return s.runTool(context.Background(), "server", "conv1", "task_review", ownerDecision(todo.ID))
	})
	r.check()
}

// report_to_supervisor's answers to an Agent's report (noted, sent, held for the briefing or sent after all, nobody
// receives it, a subagent's done) and its refusals. Unlike task_review's, most outcomes run in order on one supervised
// task, each leaving the state the next one reads: a service per outcome would add lines the assistant root package's
// ratchet does not admit (docs/server/architecture.md "The assistant root package"). The calls are spread over the
// task's Agent s1 (7) and its subagent sub-1 (3), so neither comes near reportLimit.
func TestGoldenReportToSupervisorResults(t *testing.T) {
	needsBriefingModule(t) // the golden holds the queued answers of urgent:false, which need the module that lists them
	r := newToolResults(t, "report_to_supervisor")
	say := func(s *Service, session, args string) func(*testing.T) (string, error) {
		return func(*testing.T) (string, error) { // what the Agent gets: nobody to receive it is no error (agentTool)
			res := s.agentTool(context.Background(), "box", session, "report_to_supervisor", json.RawMessage(args))
			if res.IsError {
				return "", fmt.Errorf("%s", toolText(res))
			}
			return toolText(res), nil
		}
	}
	s, _, todo := newSupervisedService(t)
	if err := s.linkTodoAgentWithSource(context.Background(), todo.ID, "box", "sub-1", "Subagent", "/code/app", "claude", "", sourceSpawned, "box/s1"); err != nil {
		t.Fatal(err)
	}
	const later = `{"kind":"question","text":"Canary first, or all at once?","urgent":false}`
	r.run("progress, noted", say(s, "s1", `{"kind":"progress","text":"Running the migration","step":1,"steps":3}`))
	r.run("a question, sent", say(s, "s1", `{"kind":"question","text":"Canary first, or all at once?"}`))
	r.run("urgent on a blocked report, sent as usual", say(s, "sub-1", `{"kind":"blocked","text":"CI is red","urgent":false}`))
	r.run("nobody receives it, not a supervised task", say(s, "s9", `{"kind":"done","text":"Done."}`))
	r.run("nobody receives it, outside an agent session", say(s, "", `{"kind":"done","text":"Done."}`))
	r.run("an unknown kind", say(s, "s1", `{"kind":"chat","text":"x"}`))
	r.run("an empty text", say(s, "s1", `{"kind":"progress","text":"  "}`))
	briefingOn(s, true)
	r.run("urgent:false, queued for the briefing", say(s, "s1", later))
	r.run("urgent:false, already queued", say(s, "s1", later))
	for i := range laterMax {
		s.laterQueue(context.Background(), todo.ID, "box", "s1", fmt.Sprintf("Question %d", i), time.Now())
	}
	r.run("urgent:false, the queue is full", say(s, "s1", `{"kind":"question","text":"One more","urgent":false}`))
	briefingOn(s, false)
	r.run("urgent:false, no briefing lists it", say(s, "s1", `{"kind":"question","text":"Another one","urgent":false}`))
	r.run("an external wait without until", say(s, "sub-1", `{"kind":"progress","phase":"waiting","text":"Waiting for the build","wait_state":{"waiting_on":"external","wait_target":{"ref":"the build"},"reason":"The build must finish"}}`))
	r.run("findings on a task not started with multi_issue_report", say(s, "s1", `{"kind":"done","text":"Found one.","findings":[{"id":"logs","summary":"Missing detailed log","next":"Diagnose the missing log","source":"report#logs"}]}`))
	r.run("a subagent's done while its primary works", say(s, "sub-1", `{"kind":"done","text":"Sub-part finished"}`))
	rs, _ := reportingWithTask(t)
	agentTasksOn(t, rs)
	r.run("urgent:false on a reporting conversation's task", say(rs, "s1", later))
	r.check()
}

// Keep the real settle deadline in the answer. Only the two pending stops need a virtual clock.
func TestGoldenAgentInterruptResults(t *testing.T) {
	r := newToolResults(t, "agent_interrupt")
	const next = "Check the tests"
	agent := boxAgent("worker-1")
	working := agent
	working.Status, working.State = proto.StatusWorking, proto.StateWorking
	call := func(t *testing.T, s *Service, then string) (string, error) {
		return runJSON(t, s, "conv1", r.tool, map[string]any{"machine": "box", "session_id": agent.SessionID, "then": then})
	}
	s, f := newQuietService(t)
	record := func(name, then string, c proto.Session) {
		r.run(name, func(t *testing.T) (string, error) {
			f.setSessions("box", c)
			return call(t, s, then)
		})
	}
	record("idle", "", agent)
	record("idle, redirect", next, agent)
	record("stopped", "", working)
	record("stopped, sent", next, working)
	f.answerNode(DeviceSessionSend, func(string, json.RawMessage) (any, error) { return map[string]bool{"queued": true}, nil })
	record("stopped, queued", next, working)
	f.answerNode("session.interrupt", func(string, json.RawMessage) (any, error) { return nil, &rpc.Error{Code: proto.CodeTurnOverBackground} })
	record("background work", "", working)
	record("background work, queued", next, working)
	f.answerNode(DeviceSessionSend, nil)
	record("background work, sent", next, working)
	f.answerNode("session.interrupt", func(string, json.RawMessage) (any, error) { return map[string]bool{"not_running": true}, nil })
	record("node found no turn", "", working)
	record("node found no turn, redirect", next, working)
	for _, tc := range []struct{ name, then string }{{"still working", ""}, {"still working, queued", next}} {
		r.run(tc.name, func(t *testing.T) (out string, err error) {
			supervisedBubble(t, func(t *testing.T, s *Service, f *fakeHub, _ todobook.Todo) {
				f.setSessions("box", working)
				f.answerNode("session.interrupt", func(string, json.RawMessage) (any, error) { return map[string]bool{"ok": true}, nil })
				f.answerNode(DeviceSessionSend, func(string, json.RawMessage) (any, error) { return map[string]bool{"queued": true}, nil })
				out, err = call(t, s, tc.then)
			})
			return
		})
	}
	f.answerNode("session.interrupt", func(string, json.RawMessage) (any, error) { return nil, fmt.Errorf("stop failed") })
	record("stop failed", next, working)
	silent := s.nodeSilent("box", "session.interrupt", context.DeadlineExceeded)
	f.answerNode("session.interrupt", func(string, json.RawMessage) (any, error) { return nil, silent })
	record("no answer from node", "", working)
	f.answerNode("session.interrupt", nil)
	f.answerNode(DeviceSessionSend, func(string, json.RawMessage) (any, error) { return nil, fmt.Errorf("send failed") })
	record("stopped, send failed", next, working)
	record("idle, send failed", next, agent)
	f.answerNode(DeviceSessionSend, nil)
	offline, assistant, history, external := working, working, working, working
	offline.Status, offline.State = proto.StatusOffline, ""
	assistant.Assistant = true
	history.SourceKind, history.ReadOnlyReason = "codex_history", "history only"
	external.SourceKind, external.Capabilities = proto.SourceRuntime, &proto.SessionCapabilities{Read: true, Send: true, Interrupt: true}
	record("already stopped", next, offline)
	record("assistant", "", assistant)
	record("read only", "", history)
	record("external session", next, external)
	r.run("assignment unavailable", func(t *testing.T) (string, error) {
		s, f := newQuietServiceOn(t, newFailTodoLoadStore())
		f.setSessions("box", external)
		return call(t, s, next)
	})
	r.run("could not save the follow-up", func(t *testing.T) (string, error) {
		store := &memStore{}
		s, f := newQuietServiceOn(t, &memOver{memStore: store, putSetting: func(ctx context.Context, key string, v any) error {
			if key == sendsOutKey {
				return fmt.Errorf("write failed")
			}
			return store.PutSetting(ctx, key, v)
		}})
		f.setSessions("box", agent)
		done := time.Now().Add(-time.Minute)
		putTodo(s, todobook.Todo{ID: "todo_123456", Origin: "conv1", DoneAt: &done, DoneBy: db.DoneByReview,
			Supervision: &todobook.Supervision{Supervisor: "conv1", State: todobook.ReviewAccepted}, Agents: []todobook.TodoAgent{{MachineID: "box", SessionID: agent.SessionID}}})
		return call(t, s, next)
	})
	r.run("external assignment ended while stopping", func(t *testing.T) (string, error) {
		s, f := newQuietService(t)
		f.setSessions("box", external)
		task := onBoxTask(t, s, agent.SessionID, "conv1", false)
		f.beforeNodeCall("session.interrupt", func(ctx context.Context, _ DeviceCall) error {
			return s.ownerDoneTodo(ctx, task.ID, "closed while stopping")
		})
		return call(t, s, next)
	})
	onBoxTask(t, s, agent.SessionID, "conv2", false, "Run the tests")
	record("exit on another conversation's task", "/exit", working)
	for _, stage := range []string{"recheck", "stopping"} {
		r.run("boundary changed at "+stage, func(t *testing.T) (string, error) {
			s, f := newQuietService(t)
			f.setSessions("box", working)
			onBoxTask(t, s, agent.SessionID, "conv1", false)
			moved := working
			moved.Space = SpaceHealth
			if stage == "stopping" {
				f.beforeNodeCall("session.interrupt", func(context.Context, DeviceCall) error {
					f.setSessions("box", moved)
					return nil
				})
			} else {
				var reads atomic.Int32
				f.mu.Lock()
				f.beforeSessionGetCall = func(machine, id string) {
					if machine == "box" && id == agent.SessionID && reads.Add(1) == 2 {
						f.setSessions("box", moved)
					}
				}
				f.mu.Unlock()
			}
			return call(t, s, next)
		})
	}
	no := false
	unanswered := map[string]proto.Resolution{
		"expired":           {Dismiss: true, Reason: proto.DismissedExpired},
		"withdrawn":         {Dismiss: true, Reason: proto.DismissedWithdrawn},
		"cleared":           {Dismiss: true, Reason: proto.DismissedCleared},
		"denied for them":   {Allow: &no, AnsweredBy: proto.AnsweredByAssistant},
		"closed, no choice": {Dismiss: true},
	}
	for _, outcome := range []string{"declined", "expired", "withdrawn", "cleared", "denied for them", "closed, no choice",
		"idle", "background", "stopped", "disappeared"} {
		r.run("phone, "+outcome, func(t *testing.T) (string, error) {
			f := healthHub()
			f.devices = append(f.devices, Device{ID: "box", Name: "box", Online: true, Reachable: true})
			f.hello.Assistant.Machines = append(f.hello.Assistant.Machines, "box")
			c := working
			c.Space = SpaceHealth
			f.setSessions("box", c)
			s := newTestService(t, f)
			setSettings(t, s, func(v *Settings) { v.MachineID, v.Main = "server", "main-0000-0000" })
			testGo(t, func() {
				card, ok := awaitCard(s)
				if !ok || card.ToolName != r.tool {
					t.Error("missing interrupt card")
					return
				}
				answer := json.RawMessage(`{"allow":true}`)
				switch outcome {
				case "declined":
					answer = json.RawMessage(`{"allow":false}`)
				case "idle", "background":
					c.Status, c.State = proto.StatusIdle, proto.StateIdle
					if outcome == "background" {
						c.State, c.Background = proto.StateWorking, []proto.BackgroundTask{{ID: "job"}}
					}
					f.setSessions("box", c)
				case "stopped":
					f.setSessions("box", offline)
				case "disappeared":
					f.setSessions("box")
				default:
					answer, _ = json.Marshal(unanswered[outcome])
				}
				if _, err := s.Action(t.Context(), Action{Op: "answer", InteractionID: card.ID, Answer: answer}); err != nil {
					t.Error(err)
				}
			})
			return runJSON(t, s, "sleep-000-0000", r.tool, map[string]any{"machine": "box", "session_id": agent.SessionID})
		})
	}
	r.check()
}

func TestGoldenAgentModesResults(t *testing.T) {
	r := newToolResults(t, "agent_modes")
	ft, _ := switchRig(t)
	ft.f.hello.Locale = "en"
	ft.f.hello.Assistant.MachineID = "server"
	ft.d.add("server", "Server")
	base := proto.Session{
		SessionID: "s1abcdef01", MachineID: "mac", Cwd: "/code/app", Agent: "claude", Launcher: "claude",
		PermissionMode: "default", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now(),
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true, Modes: proto.CanModes(true), Model: proto.Bool(true)},
	}
	asst := base
	asst.SessionID, asst.Assistant = "a1abcdef01", true
	if macDev, ok := ft.s.fleetMachineByID("mac", false); ok {
		asst.Cwd = macDev.AssistantCwd()
	}
	stoppedCodex := base
	stoppedCodex.SessionID, stoppedCodex.Agent, stoppedCodex.Status = "s2abcdef01", "codex", proto.StatusOffline
	stoppedClaude := base
	stoppedClaude.SessionID, stoppedClaude.Status, stoppedClaude.State = "s8abcdef01", proto.StatusOffline, proto.StateOffline
	stoppedClaude.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true}
	ext := base
	ext.SessionID, ext.SourceKind, ext.StartedByPersona = "s3abcdef01", proto.SourceRuntime, false
	noModes := base
	noModes.SessionID, noModes.ReadOnlyReason = "s5abcdef01", "desktop app"
	noModes.Capabilities = &proto.SessionCapabilities{Read: true, Send: true, Modes: proto.CanModes(false), Model: proto.Bool(false)}
	paseo := base
	paseo.SessionID, paseo.Agent, paseo.Efforts = "s6abcdef01", "codex", []string{"low", "high"}
	paseo.Capabilities = &proto.SessionCapabilities{Read: true, Send: true, Modes: proto.CanModes(false), Model: proto.Bool(true), PermissionModes: proto.PermissionModeSetOf("default", proto.ModeBypass)}
	planSess := base
	planSess.SessionID, planSess.PermissionMode = "s9abcdef01", "plan"
	roSess := base
	roSess.SessionID = "srabcdef01"
	waitSess := base
	waitSess.SessionID = "swabcdef01"
	healthChat := proto.Session{SessionID: "health-chat", MachineID: "server", Cwd: "/home/me/.persona/health", Assistant: true, Space: SpaceHealth, Status: proto.StatusIdle, UpdatedAt: time.Now()}
	healthAgent := base
	healthAgent.SessionID, healthAgent.Space = "h1abcdef01", SpaceHealth
	defaultAgent := base
	defaultAgent.SessionID = "d1abcdef01"
	legacy := proto.Session{SessionID: "s7abcdef01", MachineID: "mac", Cwd: "/code/app", Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now()}
	ft.sessions("server", healthChat)
	ft.sessions("mac", base, asst, stoppedCodex, stoppedClaude, ext, noModes, paseo, planSess, roSess, waitSess, healthAgent, defaultAgent, legacy)
	todo := todobook.Todo{ID: "todo_ro_1", Origin: "conv1", Title: "Inspect code", CreatedAt: time.Now()}
	seedTodoMap(ft.s, map[string]*todobook.Todo{todo.ID: &todo})
	if err := ft.s.linkTodoAgentWithSource(t.Context(), todo.ID, "mac", roSess.SessionID, "", "", "", "", "manual", ""); err != nil {
		t.Fatal(err)
	}
	mustSaveTestPlan(t, ft.s, &TaskPlan{ID: "plan_ro", Conversation: "conv1", State: planStarted, Tasks: []PlanTask{{TodoID: todo.ID, Readonly: true}}})
	pendCard(ft.s, cardbooktest.Card{Ix: proto.Interaction{ID: "ix_wait", MachineID: "mac", SessionID: waitSess.SessionID, Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}})
	setNode := func(reply any, err error) {
		ft.f.nodes = map[string]nodeAnswer{DeviceSessionModes: func(string, json.RawMessage) (any, error) { return reply, err }}
	}
	call := func(conv string, args map[string]any) (string, error) { return runJSON(t, ft.s, conv, r.tool, args) }
	withCard := func(conv string, args map[string]any, ans proto.Resolution, mutate func()) (string, error) {
		testGo(t, func() {
			card, ok := awaitCard(ft.s)
			if !ok || card.ToolName != r.tool {
				t.Error("missing agent_modes card")
				return
			}
			if mutate != nil {
				mutate()
			}
			raw, _ := json.Marshal(ans)
			if _, err := ft.s.Action(t.Context(), Action{Op: "answer", InteractionID: card.ID, Answer: raw}); err != nil {
				t.Error(err)
			}
		})
		return call(conv, args)
	}
	yes, no := true, false
	for _, tc := range []struct {
		name, conv string
		args       map[string]any
		reply      any
		rpcErr     error
	}{
		{"updated model and effort", "conv1", map[string]any{"machine": "mac", "session_id": base.SessionID, "model": "opus", "effort": "high"}, map[string]any{"ok": true, "changed": true}, nil},
		{"already matched", "conv1", map[string]any{"machine": "mac", "session_id": base.SessionID, "model": "sonnet"}, map[string]any{"ok": true, "changed": false}, nil},
		{"effort queued", "conv1", map[string]any{"machine": "mac", "session_id": base.SessionID, "effort": "max"}, map[string]any{"ok": true, "changed": true, "pending_effort": "max"}, nil},
		{"model queued", "conv1", map[string]any{"machine": "mac", "session_id": base.SessionID, "model": "opus"}, map[string]any{"ok": true, "changed": true, "queued": true}, nil},
		{"codex model queued", "conv1", map[string]any{"machine": "mac", "session_id": paseo.SessionID, "model": "gpt-5"}, map[string]any{"ok": true, "changed": true, "applied": "queued"}, nil},
		{"saved for next start", "conv1", map[string]any{"machine": "mac", "session_id": stoppedClaude.SessionID, "model": "opus", "effort": "high"}, map[string]any{"ok": true, "changed": true, "applied": "resume"}, nil},
		{"already in permission_mode", "conv1", map[string]any{"machine": "mac", "session_id": planSess.SessionID, "permission_mode": "plan"}, nil, nil},
		{"no mode field", "conv1", map[string]any{"machine": "mac", "session_id": base.SessionID}, nil, nil},
		{"invalid effort", "conv1", map[string]any{"machine": "mac", "session_id": base.SessionID, "effort": "turbo"}, nil, nil},
		{"invalid permission_mode", "conv1", map[string]any{"machine": "mac", "session_id": base.SessionID, "permission_mode": "root"}, nil, nil},
		{"unknown field", "conv1", map[string]any{"machine": "mac", "session_id": base.SessionID, "model": "opus", "extra": true}, nil, nil},
		{"model control character", "conv1", map[string]any{"machine": "mac", "session_id": base.SessionID, "model": "op\nus"}, nil, nil},
		{"assistant conversation", "conv1", map[string]any{"machine": "mac", "session_id": asst.SessionID, "model": "opus"}, nil, nil},
		{"stopped non-claude session", "conv1", map[string]any{"machine": "mac", "session_id": stoppedCodex.SessionID, "model": "opus"}, nil, nil},
		{"external runtime session", "conv1", map[string]any{"machine": "mac", "session_id": ext.SessionID, "model": "opus"}, nil, nil},
		{"unresolved approval", "conv1", map[string]any{"machine": "mac", "session_id": waitSess.SessionID, "permission_mode": proto.ModeBypass}, nil, nil},
		{"read-only task", "conv1", map[string]any{"machine": "mac", "session_id": roSess.SessionID, "permission_mode": "acceptEdits"}, nil, nil},
		{"permission_mode unsupported by capability set", "conv1", map[string]any{"machine": "mac", "session_id": paseo.SessionID, "permission_mode": "plan"}, nil, nil},
		{"permission_mode disabled", "conv1", map[string]any{"machine": "mac", "session_id": noModes.SessionID, "permission_mode": "plan"}, nil, nil},
		{"model disabled", "conv1", map[string]any{"machine": "mac", "session_id": noModes.SessionID, "model": "opus"}, nil, nil},
		{"effort unsupported by list", "conv1", map[string]any{"machine": "mac", "session_id": paseo.SessionID, "effort": "xhigh"}, nil, nil},
		{"effort disabled", "conv1", map[string]any{"machine": "mac", "session_id": noModes.SessionID, "effort": "high"}, nil, nil},
		{"privacy space isolation", "conv1", map[string]any{"machine": "mac", "session_id": healthAgent.SessionID, "model": "opus"}, nil, nil},
		{"privacy space isolation, health to default", "health-chat", map[string]any{"machine": "mac", "session_id": defaultAgent.SessionID, "model": "opus"}, nil, nil},
		{"node rpc error", "conv1", map[string]any{"machine": "mac", "session_id": legacy.SessionID, "model": "opus"}, nil, &rpc.Error{Code: proto.CodeModesOnComputer, Message: "change modes on the computer"}},
	} {
		r.run(tc.name, func(*testing.T) (string, error) { setNode(tc.reply, tc.rpcErr); return call(tc.conv, tc.args) })
	}
	reset := func() {
		ft.sessions("mac", base, asst, stoppedCodex, stoppedClaude, ext, noModes, paseo, planSess, roSess, waitSess, healthAgent, defaultAgent, legacy)
	}
	for _, tc := range []struct {
		name, conv string
		args       map[string]any
		reply      any
		ans        proto.Resolution
		mutate     func()
	}{
		{"permission restart approved", "conv1", map[string]any{"machine": "mac", "session_id": base.SessionID, "permission_mode": proto.ModeBypass, "effort": "high"}, map[string]any{"ok": true, "changed": true, "applied": "restart"}, proto.Resolution{Allow: &yes}, nil},
		{"permission queued approved", "conv1", map[string]any{"machine": "mac", "session_id": base.SessionID, "permission_mode": "acceptEdits"}, map[string]any{"ok": true, "changed": true, "applied": "queued"}, proto.Resolution{Allow: &yes}, nil},
		{"permission declined", "conv1", map[string]any{"machine": "mac", "session_id": base.SessionID, "permission_mode": "acceptEdits"}, nil, proto.Resolution{Allow: &no}, nil},
		{"permission card answered by assistant", "conv1", map[string]any{"machine": "mac", "session_id": base.SessionID, "permission_mode": "acceptEdits"}, nil, proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant}, nil},
		{"permission card expired", "conv1", map[string]any{"machine": "mac", "session_id": base.SessionID, "permission_mode": "acceptEdits"}, nil, proto.Resolution{Dismiss: true, Reason: proto.DismissedExpired}, nil},
		{"permission card closed without choice", "conv1", map[string]any{"machine": "mac", "session_id": base.SessionID, "permission_mode": "acceptEdits"}, nil, proto.Resolution{Dismiss: true}, nil},
		{"health space model declined", "health-chat", map[string]any{"machine": "mac", "session_id": healthAgent.SessionID, "model": "opus"}, nil, proto.Resolution{Allow: &no}, nil},
		{"permission already matched after confirmation", "conv1", map[string]any{"machine": "mac", "session_id": base.SessionID, "permission_mode": "acceptEdits"}, nil, proto.Resolution{Allow: &yes}, func() {
			m := base
			m.PermissionMode = "acceptEdits"
			ft.sessions("mac", m, asst, stoppedCodex, stoppedClaude, ext, noModes, paseo, planSess, roSess, waitSess, healthAgent, legacy)
		}},
		{"target stopped during confirmation", "conv1", map[string]any{"machine": "mac", "session_id": base.SessionID, "permission_mode": "acceptEdits"}, nil, proto.Resolution{Allow: &yes}, func() {
			m := base
			m.Agent, m.Status = "codex", proto.StatusOffline
			ft.sessions("mac", m, asst, stoppedCodex, stoppedClaude, ext, noModes, paseo, planSess, roSess, waitSess, healthAgent, legacy)
		}},
		{"target disappeared during confirmation", "conv1", map[string]any{"machine": "mac", "session_id": base.SessionID, "permission_mode": "acceptEdits"}, nil, proto.Resolution{Allow: &yes}, func() {
			ft.sessions("mac", asst, stoppedCodex, stoppedClaude, ext, noModes, paseo, planSess, roSess, waitSess, healthAgent, legacy)
		}},
	} {
		r.run(tc.name, func(*testing.T) (string, error) {
			reset()
			setNode(tc.reply, nil)
			return withCard(tc.conv, tc.args, tc.ans, tc.mutate)
		})
	}
	r.check()
}
