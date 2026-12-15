package promisecheck

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestListShadow(t *testing.T) {
	ctx := context.Background()
	for _, role := range []string{"main", "direction", "space"} {
		for _, lead := range []string{"**接下来我会补做：**", "We'll follow up:", "私が対応します："} {
			t.Run(role+"/"+lead, func(t *testing.T) {
				reply := lead + "\n1. Check private-marker\n2. Review changes\n3. Send summary\n4. Update notes\n5. Verify results"
				m, b, h := testModule(t, reply, promiseTestItems("todo_create", "{}", false), true)
				var leaders []string
				if role == "direction" {
					leaders = []string{"main"}
				}
				m.seats = m.seats.Shared(new(supervisionstore.Cache), leaders, func(_ context.Context, add func(string, string, string)) {
					if role == "space" {
						add("private-space", "main", "private-title")
					}
				}, nil)
				m.Check(ctx, "box", "main")
				logs := b.Logs()
				pattern := "^promise_check shadow session_role=" + role + " K=5 M=1 untracked_count=4 fingerprint_hash=[a-f0-9]{64} matched_rule=first_person_list detections_total=1 untracked_total=4$"
				if len(logs) != 1 || !regexp.MustCompile(pattern).MatchString(logs[0]) || h.count() != 0 {
					t.Fatalf("unexpected shadow output %v", logs)
				}
				all, err := b.MemStore().SettingsPrefix(ctx, "")
				key := fmt.Sprintf("assistant.promise_check_seen.%x", sha256.Sum256([]byte("box/main")))
				var seen map[string]bool
				if err != nil || len(all) != 1 || json.Unmarshal(all[key], &seen) != nil || len(seen) != 5 {
					t.Fatalf("unexpected receipts %v", all)
				}
				for hash := range seen {
					if ok, _ := regexp.MatchString("^[a-f0-9]{64}$", hash); !ok {
						t.Fatal("non-hash receipt")
					}
				}
				h.reply = "待我补做：\n- SEND summary\n* Check   private-marker"
				h.items = nil
				restarted := NewModule(b, h, m.ids)
				restarted.Check(ctx, "box", "main")
				if len(b.Logs()) != 1 {
					t.Fatal("replay counted")
				}
				h.reply += "\n- Publish report"
				restarted.Check(ctx, "box", "main")
				if logs := b.Logs(); len(logs) != 2 || !strings.Contains(logs[1], "K=3 M=0 untracked_count=1 ") || h.count() != 0 {
					t.Fatal(logs)
				}
			})
		}
	}
}

func TestListCoverage(t *testing.T) {
	var items []proto.Item
	for i, tool := range []string{"todo_create", "task_plan", "ask_user", "schedule_followup", "schedule_routine", "todo_update", "task_review"} {
		pair := promiseTestItems(tool, `{"remind":"tomorrow","verdict":"parked","until":"tomorrow"}`, false)
		for j := range pair {
			pair[j].ToolUseID = fmt.Sprint(i)
		}
		items = append(items, pair[0], pair[1], pair[1])
		if got := actionCount(items, true); got != i+1 {
			t.Fatalf("%s: %d", tool, got)
		}
	}
	for _, n := range []int{2, 7} {
		m, b, h := testModule(t, "I'll check:\n- Review notes\n- Send update", items[:3*n], true)
		m.Check(context.Background(), "box", "main")
		if len(b.Logs()) != 0 || h.count() != 0 {
			t.Fatal("covered list")
		}
	}
	for _, pair := range [][]proto.Item{promiseTestItems("todo_create", "{}", true), promiseTestItems("task_spawn", "{}", false), promiseTestItems("todo_update", `{"remind":""}`, false), promiseTestItems("task_review", `{"verdict":"needs_user"}`, false)} {
		if actionCount(pair, true) != 0 {
			t.Fatal("invalid carrier")
		}
	}
	for _, recorded := range []bool{false, true} {
		var actions []proto.Item
		if recorded {
			actions = items[:2]
		}
		m, b, h := testModule(t, "I'll check tomorrow.\n- Review notes", actions, true)
		m.Check(context.Background(), "box", "main")
		if len(b.Logs()) != 0 || (h.count() == 1) == recorded {
			t.Fatal("single promise changed")
		}
	}
}

func TestListExclusions(t *testing.T) {
	for group, heads := range map[string][]string{
		"user":     {"出行前待办", "我来列出你要做的事", "请您按以下操作", "You should", "Your checklist", "あなたが行うこと"},
		"reported": {"主管建议我来", "主管汇报：我将", "对方计划我来", "Agent 报告：我会", "Supervisor reported: I'll", "上司の報告：私が"},
		"choices":  {"我来列方案", "我会给出选项", "我们来对比备选", "I'll list options", "We'll discuss alternatives", "私が比較する案A・案B"},
		"finished": {"今日已完成", "本轮已处理", "已完成以下", "Completed", "Done", "私が完了しました"},
		"reminder": {"我来补做", "待我补做", "I'll check", "We’ll follow up", "こちらで対応", "私が行います"},
		"other":    {"Hello", "Thanks", "How are you?", "Good morning", "Nice work", "Facts", "Examples", "Background", "Reference", "History", "我觉得", "我知道", "私は学生です", "I like", "We know", "> I'll check", "```\nI'll check", "~~~\n我来补做", "    我来补做", "「私が行います」"},
	} {
		for i, head := range heads {
			t.Run(fmt.Sprintf("%s/%d", group, i), func(t *testing.T) {
				item := proto.Item{Role: "user", Kind: proto.KindText}
				if group == "reminder" {
					item.From = "promise_check"
				}
				m, b, h := testModule(t, head+":\n- Check details\n- Send update", []proto.Item{item}, true)
				m.Check(context.Background(), "box", "main")
				if len(b.Logs()) != 0 || h.count() != 0 {
					t.Fatal("unexpected detection")
				}
			})
		}
	}
}
