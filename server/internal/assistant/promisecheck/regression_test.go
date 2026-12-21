package promisecheck

import (
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const timedPlan = "Next steps:\n- Review today\n- Submit tomorrow"
const ordinaryPair = "I'll check the draft. I'll review the summary."

func TestPromiseDetection(t *testing.T) {
	for _, group := range []struct {
		name         string
		replies      []string
		list, single int
	}{
		{"sequence before owner", []string{
			"接下来，我这样做：\n- 检查\n- 交付",
			"下面我们按这个顺序：\n1. 检查\n2. 交付",
			"随后我跟进：\n- 检查\n- 交付",
			"Next, I will handle these:\n- Review\n- Deliver",
		}, 2, 0},
		{"scheduled steps", []string{
			timedPlan, "**接下来分两步：**\n- 今晚检查\n- 明早交付",
			"接下来分2步：\n- 今天18:00前提交\n- 明早复查",
			"修复排期：\n- 16:30 核查\n- 下一版上线",
			"怎么修、什么时候上：\n- 今天检查\n- 18点提交",
			"Rollout plan:\n- Ship tonight\n- Verify next release",
		}, 2, 0},
		{"clock deadline", []string{
			"最晚今天 18:30 前，我会把检查接进流程。", "我会在 09:15 前接入。",
			"今晚20:00前我来上线。", "我明天8:30前补齐。", "我会在17:00前交付。",
			"18:00前我修完。", "我在10:15前核查。", "明天 11:00 我再复查。",
			"我14:30再查一次。", "15:10我再看一下。", "我会在16:40前发出。", "我18:00前提交。",
		}, 0, 1},
		{"questions and facts", []string{
			"前提是检查通过，我会在18:00前提交。", "我会在18:00前提交吗？", "如果通过，我会在18:00前提交。",
			"Next steps:\n- Format\n- Size", "背景：\n- 今天晴\n- 明天阴",
			"后续安排：\n- 今天 18:00 核查\n- 交付", "修复排期：\n- 明天检查\n- 明天检查\n- 发布",
			"下一步计划：\n- 今天检查\n其他：\n- 明天发出",
			"我来介绍评分标准：\n- 今天\n- 明天", "接下来我按评估维度打分：\n- 成本\n- 速度",
		}, 0, 0},
		{"instructions and suggestions", []string{
			"接下来你可以这样做：\n- 今天检查\n- 明天提交",
			"后续安排建议你自行处理：\n- 今天检查\n- 明天提交",
			"Next steps:\n- You should review today\n- You can submit tomorrow",
			"建议你在18:30前提交。", "请您在18:30前上线。",
		}, 0, 0},
		{"completed and reported", []string{
			"我18:30前已上线。", "我在18:30前已接入。", "我在18:30前已完成提交。",
			"我在18:30前提交了。", "我不会在18:30前提交。", "我在18:30前不提交。",
			"用户说我会在18:30前提交。", "主管汇报：我在18:30前上线。", "> 我会在18:30前修完。",
			"修复排期：\n- 今天已上线\n- 明天核查", "对方说：接下来我这样做：\n- 今天检查\n- 明天发出",
		}, 0, 0},
	} {
		t.Run(group.name, func(t *testing.T) {
			for _, reply := range group.replies {
				c := evaluateTurn(reply, nil)
				if len(c.list) != group.list || len(c.single) != group.single {
					t.Errorf("%q yielded %d list items and %d singles", reply, len(c.list), len(c.single))
				}
			}
		})
	}
}

func TestPartialSingleCoverage(t *testing.T) {
	for _, tc := range []struct {
		name, reply, tool, input, missing string
	}{
		{"first by count", ordinaryPair, "todo_create", "{}", "i'll review the summary"},
		{"second by exact title", ordinaryPair, "todo_create", `{"title":"I'll review the summary"}`, "i'll check the draft"},
		{"two plan entries", ordinaryPair, "task_plan", `{"tasks":[{},{}]}`, ""},
		{"legacy dispatch", "I'll check the draft.", "task_spawn", "{}", ""},
		{"reserve schedule", "I'll check the draft. I'll review daily.", "schedule_followup", `{"every":"24h"}`, "i'll check the draft"},
		{"exact schedule", "I'll check the draft daily. I'll review the summary daily.", "schedule_followup", `{"every":"24h","title":"I'll review the summary daily"}`, "i'll check the draft daily"},
		{"one schedule", "I'll check the draft daily. I'll review the summary daily.", "schedule_followup", `{"every":"24h"}`, "i'll review the summary daily"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := promiseTestItems(tc.tool, tc.input, false)
			c := evaluateTurn(tc.reply, items)
			var want []string
			if tc.missing != "" {
				want = []string{digest(tc.missing)}
			}
			if !slices.Equal(c.single, want) || len(c.resolved)+len(c.single) != len(untrackedPromises(tc.reply)) {
				t.Fatalf("unexpected pending or resolved counts %d, %d", len(c.single), len(c.resolved))
			}
		})
	}
}

func TestOneTimeScheduleLeavesCadence(t *testing.T) {
	for _, reply := range []string{"我会每天核查进度。", "I'll review weekly."} {
		m, b, h := testModule(t, reply, promiseTestItems("schedule_followup", `{"at":"2030-01-01T10:00:00Z"}`, false), true)
		m.Check(t.Context(), "box", "main")
		if h.count() != 1 || h.queued[0] != prompts.RenderCadenceCheck(string(b.Lang(t.Context()))) ||
			len(b.Logs()) != 1 || !strings.Contains(b.Logs()[0], "rule=single_cadence ") {
			t.Fatal("missing cadence notice or diagnostic")
		}
	}
}

func TestReminderRollback(t *testing.T) {
	for _, reply := range []string{timedPlan, timedPlan + "\nI'll check daily.", ordinaryPair} {
		m, b, h := testModule(t, "I'll check another draft.", nil, true)
		m.Check(t.Context(), "box", "main")
		key := "assistant.promise_check_seen." + digest("box/main")
		before, _ := b.MemStore().Raw(key)
		h.reply, h.queueErr = reply, errors.New("unavailable")
		m.Check(t.Context(), "box", "main")
		after, _ := b.MemStore().Raw(key)
		if string(before) != string(after) || h.count() != 1 {
			t.Fatal("failed notice changed earlier fingerprints")
		}
		h.queueErr = nil
		for range 2 {
			NewModule(b, h, m.ids).Check(t.Context(), "box", "main")
		}
		if h.count() != 2 {
			t.Fatal("expected one successful retry")
		}
	}
}

func TestReminderLoopGuard(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		for _, text := range []string{prompts.RenderPromiseCheckReminder(lang), prompts.RenderCadenceCheck(lang)} {
			item := proto.Item{Role: "user", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourceNotice}, Text: text}
			m, b, h := testModule(t, timedPlan+"\nI'll check daily.", []proto.Item{item}, true)
			m.Check(t.Context(), "box", "main")
			if h.count() != 0 || len(b.Logs()) != 0 || b.MemStore().Puts() != 0 {
				t.Fatal("notice triggered another check")
			}
		}
	}
}

func TestLaterCoverageAndSpacePrivacy(t *testing.T) {
	ctx := t.Context()
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip("database fixture unavailable")
	}
	d, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	store := repositorystore.New(d)
	t.Run("later write", func(t *testing.T) {
		for session, title := range map[string]string{"exact": "I'll review the summary", "category": "Summary"} {
			initial, b, h := testModule(t, ordinaryPair, promiseTestItems("todo_create", "{}", false), true)
			b.SetStore(store)
			b.SetSessions("box", proto.Session{MachineID: "box", SessionID: session, Assistant: true, Status: proto.StatusDone})
			m := NewModule(b, h, initial.ids)
			m.Check(ctx, "box", session)
			if logs := b.Logs(); len(logs) != 1 || !strings.Contains(logs[0], "K=2 M=1 untracked_count=1 ") {
				t.Fatal("incorrect partial coverage")
			}
			if n, _, _, err := store.PromiseReceipts(ctx, digest("box/"+session)); err != nil || n != 1 {
				t.Fatal(n, err)
			}
			h.reply = "Recorded."
			h.items = append(promiseTestItems("todo_create", `{"title":"`+title+`"}`, false), proto.Item{From: "promise_check"})
			m.Check(ctx, "box", session)
			if n, _, _, err := store.PromiseReceipts(ctx, digest("box/"+session)); err != nil || n != 0 || h.count() != 1 {
				t.Fatal(n, err, h.count())
			}
		}
	})
	t.Run("private space", func(t *testing.T) {
		if err := store.Transaction(ctx, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `INSERT INTO assistant_tracks(slug,title) VALUES ('sample-space','Private title')`); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO assistant_supervisors(conversation_id,scope,space_slug) VALUES ('sample-seat','space','sample-space')`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		initial, b, h := testModule(t, "", nil, true)
		b.SetStore(store)
		b.SetSessions("box", proto.Session{MachineID: "box", SessionID: "sample-seat", Assistant: true, Status: proto.StatusDone})
		m := NewModule(b, h, initial.ids)
		for _, tc := range []struct{ reply, rule string }{
			{"I'll check private-marker.", "single_followup"},
			{"I'll review private-marker daily.", "single_cadence"},
			{"Next steps:\n- Check private-marker today\n- Ship tomorrow", "list"},
		} {
			h.reply = tc.reply
			m.Check(ctx, "box", "sample-seat")
			logs := b.Logs()
			pattern := `^promise_check session_role=space K=\d+ M=0 untracked_count=\d+ fingerprint_hash=[a-f0-9]{64} rule=` + tc.rule + ` detections_total=\d+ untracked_total=\d+$`
			if len(logs) == 0 || !regexp.MustCompile(pattern).MatchString(logs[len(logs)-1]) {
				t.Fatal("unexpected diagnostic fields")
			}
		}
		n, _, labels, err := store.PromiseReceipts(ctx, digest("box/sample-seat"))
		if err != nil || n != 4 || len(labels) != n || strings.Join(labels, "") != "" || len(b.Logs()) != 3 {
			t.Fatal("space retained labels or emitted unexpected diagnostics")
		}
	})
}
