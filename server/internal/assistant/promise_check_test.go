package assistant

import (
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/proto"
	"testing"
	"time"
)

func TestPromiseCheckMatching(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"我会跟进这份报告的落地。", true}, {"下一步我去实现提醒。", true}, {"我来盯后续结果。", true},
		{"I'll follow up on the report.", true}, {"I will monitor the rollout.", true},
		{"已经完成。", false}, {"我会解释这个概念。", false}, {"我不会跟进。", false},
		{"如果你同意，我会跟进。", false}, {"我会跟进吗？", false}, {"> 我会跟进。", false},
		{"```\n我会跟进。\n```", false}, {"示例：`我会跟进`", false}, {"他说「我会跟进」。", false},
		{"I will monitor if you approve.", false}, {"我会跟进，如果你同意。", false}, {"I will monitoring.", false}, {"我会继续解释。", false}, {"I will not follow up.", false}, {"If approved, I'll follow up.", false},
	} {
		t.Run(tc.text, func(t *testing.T) {
			if got := len(untrackedPromises(tc.text)) > 0; got != tc.want {
				t.Fatalf("match=%v want=%v", got, tc.want)
			}
		})
	}
}

// These observed sentences contain only generic product terminology; session metadata stays out of fixtures.
const observedDeferredDrillPromise = "之后再安排「部署失败自动叫醒 Agent」的实际演练和验收。"
const observedDeferredCardPromise = "白天我把「装不装别名改动」和「采集鉴权怎么修」整理成卡片发给你。"

func TestPromiseCheckDeferredMatching(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       bool
	}{
		{"observed arrangement", observedDeferredDrillPromise, true},
		{"observed owner update", observedDeferredCardPromise, true},
		{"daytime tell", "白天我来核对结果并告诉你。", true},
		{"morning send", "明早我把报告发给你。", true},
		{"morning tell", "明早，我来告诉你结果。", true},
		{"later send", "之后我把结论整理好发给你。", true},
		{"later handle", "之后我来把结果发给你。", true},
		{"morning arrangement", "明早再安排一次检查。", true},
		{"quoted owner", "用户原话：" + observedDeferredCardPromise, false},
		{"quoted sentence", "「" + observedDeferredDrillPromise + "」", false},
		{"quoted block", "> " + observedDeferredCardPromise, false},
		{"code example", "```\n" + observedDeferredCardPromise + "\n```", false},
		{"conditional", "如果你同意，明早我把报告发给你。", false},
		{"question", "明早我把报告发给你吗？", false},
		{"someone else", "明早你把报告发给我。", false},
		{"no concrete arrangement", "之后再安排。", false},
		{"no owner update", "白天我把报告整理好。", false},
		{"negated send", "明早我把报告整理好，但不会发给你。", false},
		{"negated tell", "之后我来检查，但不会告诉你结果。", false},
		{"already sent", "白天我把报告发给你了。", false},
		{"already told", "白天我来告诉你了。", false},
		{"already arranged", "之后再安排好了。", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := len(untrackedPromises(tc.text)) > 0; got != tc.want {
				t.Fatalf("match=%v want=%v text=%q", got, tc.want, tc.text)
			}
		})
	}
}

func promiseTestItems(name, input string, failed bool) []proto.Item {
	return []proto.Item{{Kind: "tool_use", ToolName: name, ToolUseID: "call-1", ToolInput: json.RawMessage(input)}, {Kind: "tool_result", ToolUseID: "call-1", IsError: failed}}
}
func TestPromiseCheckActions(t *testing.T) {
	for _, name := range []string{"todo_create", "todo_update", "task_plan", "schedule_followup", "ask_user", "task_spawn", "agent_start", "mcp__persona__todo_create", "agent_send"} {
		input := `{}`
		if name == "agent_send" {
			input = `{"task":{"title":"Follow up"}}`
		}
		t.Run(name, func(t *testing.T) {
			if !promiseActionInTurn(promiseTestItems(name, input, false)) {
				t.Fatal("successful action omitted")
			}
			if promiseActionInTurn(promiseTestItems(name, input, true)) {
				t.Fatal("failed action counted")
			}
		})
	}
	if promiseActionInTurn(promiseTestItems("agent_send", `{"text":"hello"}`, false)) {
		t.Fatal("plain reply counted as task")
	}
}
func TestPromiseCheckSettledLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name, reply, tool string
		disabled, failed  bool
		want              int
	}{
		{name: "hit", reply: "我会跟进报告落地。", want: 1},
		{name: "no promise", reply: "报告已经完成。"},
		{name: "recorded", reply: "我会跟进报告落地。", tool: "todo_create"},
		{name: "leader", reply: "我会跟进主管报告落地。", want: 1},
		{name: "ordinary", reply: "我会跟进普通任务落地。"},
		{name: "disabled", reply: "我会跟进报告落地。", disabled: true},
		{name: "deferred arrangement", reply: observedDeferredDrillPromise, want: 1},
		{name: "deferred owner update", reply: observedDeferredCardPromise, want: 1},
		{name: "deferred todo recorded", reply: observedDeferredCardPromise, tool: "todo_create"},
		{name: "deferred scheduled", reply: observedDeferredDrillPromise, tool: "schedule_followup"},
		{name: "deferred failed todo", reply: observedDeferredCardPromise, tool: "todo_create", failed: true, want: 1},
		{name: "deferred quoted", reply: "用户原话：" + observedDeferredCardPromise},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := workService(t)
			setSettings(t, s, func(v *Settings) {
				v.Main = "main"
				v.MainMachineID = "box"
				v.MachineID = "box"
				if tc.name == "leader" || tc.name == "ordinary" {
					v.Main = "other"
				}
				if tc.name == "leader" {
					v.Leaders = []string{"main"}
				}
				if tc.disabled {
					off := false
					v.PromiseCheck = &off
				}
			})
			if tc.name == "leader" {
				_ = s.directionOf("main")
				s.directions.mu.Lock()
				s.directions.m["main"] = &direction{MachineID: "box", By: directionByUser, At: time.Now()}
				s.directions.mu.Unlock()
			}
			c := stopped("main", tc.reply)
			c.Assistant = true
			c.UpdatedAt = time.Now().UTC()
			f.sessions["box"] = []proto.Session{c}
			f.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) {
				items := []proto.Item{{Role: "user", Kind: proto.KindText, Text: "Check this report."}}
				if tc.tool != "" {
					items = append(items, promiseTestItems(tc.tool, `{}`, tc.failed)...)
				}
				items = append(items, proto.Item{Role: "assistant", Kind: proto.KindText, Text: tc.reply})
				return map[string]any{"items": items}, nil
			})
			ctx := context.Background()
			if !tc.disabled && !s.promiseCheckEnabled(ctx) {
				t.Fatal("default must be on")
			}
			if tc.name == "hit" {
				s.turnEnded(ctx, SessionRef{MachineID: "box", SessionID: "main"}, false)
				waitFor(t, "promise advisory after turn end", func() bool {
					s.relays.mu.Lock()
					defer s.relays.mu.Unlock()
					for _, msg := range s.relays.st.Queue["main"] {
						if msg.Tool == "promise_check" {
							return true
						}
					}
					return false
				})
				current, ok := s.session(ctx, "box", "main")
				if !ok || current.LastText != tc.reply || current.Status != c.Status {
					t.Fatal("advisory changed or blocked the reply")
				}
			}
			for i := 0; i < 2; i++ {
				s.promiseCheckSettled(ctx, "box", "main")
			}
			s.relays.mu.Lock()
			n := len(s.relays.st.Queue["main"])
			s.relays.mu.Unlock()
			if n != tc.want {
				t.Fatalf("queued %d reminders want %d", n, tc.want)
			}
			c.UpdatedAt = c.UpdatedAt.Add(time.Minute)
			f.sessions["box"] = []proto.Session{c}
			s.promiseCheckSettled(ctx, "box", "main")
			s.relays.mu.Lock()
			n = len(s.relays.st.Queue["main"])
			s.relays.mu.Unlock()
			if n != tc.want {
				t.Fatalf("duplicate across turns: %d", n)
			}
		})
	}
}

func TestPromiseCheckSettings(t *testing.T) {
	s, _ := workService(t)
	ctx := context.Background()
	var setting *ownSetting
	for _, o := range s.ownSettings() {
		if o.Key == "assistant.promise_check" {
			copy := o
			setting = &copy
			break
		}
	}
	if setting == nil {
		t.Fatal("setting absent")
	}
	if got, err := setting.get(ctx); err != nil || got != "true" {
		t.Fatalf("default %q %v", got, err)
	}
	change, err := setting.set(ctx, json.RawMessage("false"))
	if err != nil || change == nil || change.apply == nil || change.cardText == nil {
		t.Fatalf("missing ordinary approval: %v", err)
	}
	if !s.promiseCheckEnabled(ctx) {
		t.Fatal("changed before approval")
	}
	if _, err := change.apply(ctx); err != nil {
		t.Fatal(err)
	}
	if s.promiseCheckEnabled(ctx) {
		t.Fatal("approved setting not saved")
	}
	if _, err := setting.set(ctx, json.RawMessage(`"false"`)); err == nil {
		t.Fatal("accepted non-boolean")
	}
}
