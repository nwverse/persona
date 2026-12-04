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
		disabled          bool
		want              int
	}{
		{name: "hit", reply: "我会跟进报告落地。", want: 1},
		{name: "no promise", reply: "报告已经完成。"},
		{name: "recorded", reply: "我会跟进报告落地。", tool: "todo_create"},
		{name: "leader", reply: "我会跟进主管报告落地。", want: 1},
		{name: "ordinary", reply: "我会跟进普通任务落地。"},
		{name: "disabled", reply: "我会跟进报告落地。", disabled: true},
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
					items = append(items, promiseTestItems(tc.tool, `{}`, false)...)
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
