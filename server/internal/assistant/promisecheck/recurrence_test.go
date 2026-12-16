package promisecheck

import (
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRecurringPromises(t *testing.T) {
	for _, tc := range []struct {
		reply, name, input string
		want               int
	}{
		{"我会每天 18:00 核查进度。", "schedule_followup", `{"cron":"0 9 * * *"}`, 1},
		{"I will review hourly.", "schedule_followup", `{"every":"24h"}`, 1},
		{"I will review monthly.", "schedule_followup", `{"cron":"0 9 1 * *"}`, 0},
		{"I'll handle these:\n- Review status\n- Send update\nI'll check daily.", "task_plan", `{"tasks":[{},{}]}`, 1},
		{"我会每天核查进度。", "schedule_followup", `{"at":"1d"}`, 1},
		{"我会每日跟进。", "schedule_followup", `{"every":"7d"}`, 1},
		{"我会每周复查。", "schedule_followup", `{"every":"7d"}`, 0},
		{"我每天检查一次。", "schedule_followup", `{"every":"24h"}`, 0},
		{"I'll check daily.", "mcp__persona__persona_tool_call", `{"name":"schedule_followup","arguments":{"at":"1d"}}`, 1},
		{"I will follow up every week.", "schedule_followup", `{"cron":"0 9 * * 2"}`, 0},
		{"I'll review weekly.", "schedule_followup", `{"cron":"0 9 * * *"}`, 1},
		{"私が毎日確認します。", "schedule_routine", `{"time":"09:00","weekdays":[2]}`, 1},
		{"私が毎週確認します。", "schedule_routine", `{"time":"09:00","weekdays":[2]}`, 0},
		{"私が確認します。", "", "", 1},
		{"I'll check daily.", "todo_create", `{}`, 1},
		{"I will check every day.", "schedule_followup", `{"cron":"0 9 * * *"}`, 0},
		{"我会每天核查。", "schedule_followup", `{"cron":"0 9 * * 1-5"}`, 1},
		{"主管建议我每天核查。", "", "", 0},
		{"If needed I'll check daily.", "", "", 0},
		{"You should check daily.", "", "", 0},
		{"私が毎週確認しました。", "", "", 0},
		{"私が毎週確認しません。", "", "", 0},
	} {
		m, _, h := testModule(t, tc.reply, promiseTestItems(tc.name, tc.input, false), true)
		m.Check(t.Context(), "box", "main")
		m.Check(t.Context(), "box", "main")
		if h.count() != tc.want {
			t.Errorf("%s %s: got %d want %d", tc.reply, tc.input, h.count(), tc.want)
		}
	}
}

func TestPromiseReceiptReconciliation(t *testing.T) {
	ctx := t.Context()
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip("database fixture unavailable")
	}
	database, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	store := repositorystore.New(database)
	reply := "I'll check private-marker daily."
	original, b, h := testModule(t, reply, promiseTestItems("schedule_followup", `{"at":"1d"}`, false), true)
	b.SetStore(store)
	b.SetSessions("box", proto.Session{MachineID: "box", SessionID: "receipt", Assistant: true, Status: proto.StatusDone})
	for range 2 {
		NewModule(b, h, original.ids).Check(ctx, "box", "receipt")
	}
	got := Recovery(ctx, store, "box", "receipt", "en")
	if !strings.Contains(got, "daily check") || strings.Contains(got, "private-marker") || h.count() != 1 || Recovery(ctx, store, "box", "other", "en") != "" {
		t.Fatal(got, h.count())
	}
	h.items = promiseTestItems("schedule_followup", `{"every":"1d"}`, true)
	NewModule(b, h, original.ids).Check(ctx, "box", "receipt")
	if Recovery(ctx, store, "box", "receipt", "en") == "" {
		t.Fatal("failed write cleared receipt")
	}
	h.items = promiseTestItems("schedule_followup", `{"every":"1d"}`, false)
	NewModule(b, h, original.ids).Check(ctx, "box", "receipt")
	if Recovery(ctx, store, "box", "receipt", "en") != "" {
		t.Fatal("matching schedule did not reconcile")
	}
	h.reply = "I'll handle these:\n- Verify shipment\n- Send update"
	h.items = nil
	NewModule(b, h, original.ids).Check(ctx, "box", "receipt")
	h.items = append(promiseTestItems("todo_create", `{"title":"Verify shipment"}`, false), proto.Item{From: "promise_check"})
	NewModule(b, h, original.ids).Check(ctx, "box", "receipt")
	if got := Recovery(ctx, store, "box", "receipt", "en"); !strings.Contains(got, "estimate 1") {
		t.Fatal(got)
	}
}
