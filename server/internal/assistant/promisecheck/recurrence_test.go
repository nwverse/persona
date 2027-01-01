package promisecheck

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestRecurringPromises(t *testing.T) {
	for _, tc := range []struct {
		reply, name, input string
		want               int
	}{
		{"我会每天 18:00 核查进度。", "schedule_followup", `{"cron":"0 9 * * *"}`, 1},
		{"I will review hourly.", "schedule_followup", `{"every":"24h"}`, 1},
		{"I will review hourly.", "schedule_followup", `{"cron":"0 9-18 * * 1-5","prompt":"Review"}`, 1},
		{"I will review hourly.", "schedule_followup", `{"cron":"0 * * 1-6 *","prompt":"Review"}`, 1},
		{"I will review hourly.", "schedule_followup", `{"cron":"0 * * * *","prompt":"Review"}`, 0},
		{"I will review hourly.", "schedule_followup", `{"cron":"@hourly","prompt":"Review"}`, 0},
		{"I will review monthly.", "schedule_followup", `{"cron":"0 9 1 * *"}`, 0},
		{"I will review monthly.", "schedule_followup", `{"cron":"0 9 31 * *"}`, 0},
		{"I will review monthly.", "schedule_followup", `{"cron":"0 9 1 1-11 *"}`, 1},
		{"I will check every day.", "schedule_followup", `{"cron":"0 9 * 1-11 *"}`, 1},
		{"I will follow up every week.", "schedule_followup", `{"cron":"0 9 * 1-5 1"}`, 1},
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

func TestCadenceNounsPreserveOneOffs(t *testing.T) {
	for _, reply := range []string{
		"I'll check the daily logs.", "I'll review a weekly report.", "I'll check this monthly bill.", "I'll check today's daily logs.",
		"I'll review the weekly report.", "I will implement the daily summary feature.", "我会看一下每日简报。", "我会检查每周报告。", "我会查看每月账单。", "等会儿我再看一下每日简报。",
	} {
		t.Run(reply, func(t *testing.T) {
			if got := evaluateTurn(reply, nil); len(got.single) != 1 || got.labels[got.single[0]] != "follow-up" {
				t.Fatalf("lost or promoted ordinary promise: %+v", got)
			}
			for _, tool := range []string{"todo_create", "schedule_followup"} {
				if got := evaluateTurn(reply, promiseTestItems(tool, `{"at":"1d"}`, false)); len(got.single) != 0 {
					t.Fatal("ordinary write did not cover promise", got)
				}
			}
		})
	}
}

func TestOwnedCadenceAcrossClausesAndPeriods(t *testing.T) {
	for _, reply := range []string{
		"已完成部署，我会每天 18:00 核查。", "我会每天核查，不会漏掉。", "我会每天 18:00 核查，不会漏掉。", "I'll check daily and not miss it.",
		"I'll check v1.2 daily.", "I'll review foo.go daily.", "Complete. I'll check daily.", "I'll check the weekly report daily.",
	} {
		t.Run(reply, func(t *testing.T) {
			got := evaluateTurn(reply, promiseTestItems("schedule_followup", `{"at":"1d"}`, false))
			if len(got.single) != 1 || got.labels[got.single[0]] != "daily check" {
				t.Fatalf("missed cadence: %+v", got)
			}
			if covered := evaluateTurn(reply, promiseTestItems("schedule_followup", `{"cron":"0 18 * * *"}`, false)); len(covered.single) != 0 {
				t.Fatal("compatible cadence rejected")
			}
		})
	}
	for _, s := range []string{"我不会每天核查。", "我每天不核查。", "I'll not review weekly.", "I will never check daily.", "私が毎週確認しません。"} {
		if len(untrackedPromises(s)) != 0 {
			t.Error(s)
		}
	}
	if got := untrackedPromises("I'll check v1.2 daily. I will review foo.go weekly."); len(got) != 2 || !strings.Contains(got[0], "v1.2") || !strings.Contains(got[1], "foo.go") {
		t.Fatal(got)
	}
}

func TestScheduleForms(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
		ok                bool
	}{
		{"schedule_followup", `{"every":"1W"}`, "weekly check", true},
		{"schedule_followup", `{"every":"1D"}`, "daily check", true},
		{"schedule_routine", `{"time":"9:00"}`, "daily check", true},
		{"schedule_followup", `{"cron":"0 9 31 * *"}`, "monthly", true},
		{"schedule_followup", `{"cron":"0 9 30 * *"}`, "monthly", true},
		{"schedule_followup", `{"cron":"0 9 1 */2 *"}`, "monthly", false},
	} {
		if matchesCadence(tc.name, []byte(tc.input), tc.want, "") != tc.ok {
			t.Error(tc)
		}
	}
}

func TestReminderAndLaterWritesReconcileShortTitles(t *testing.T) {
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
	for _, tc := range []struct {
		sid, reply, tool, input string
		reminder                bool
	}{
		{"daily", "I'll check progress daily.", "schedule_followup", `{"title":"Status","every":"24h"}`, true},
		{"weekly", "我会每周核查交付结果。", "schedule_routine", `{"time":"9:00","weekdays":[2],"title":"Progress"}`, false},
		{"recurring", "I'll check regularly.", "schedule_followup", `{"every":"2h","prompt":"Check"}`, true},
		{"todo", "I will implement the migration.", "todo_create", `{"title":"Migration"}`, true},
		{"update", "I'll review the results.", "todo_update", `{"remind":"1h"}`, false},
		{"park", "I'll check progress.", "task_review", `{"verdict":"parked","until":"2030-01-01T00:00:00Z"}`, true},
		{"dispatch", "I'll check the examples.", "agent_send", `{"task":{"title":"Examples"}}`, false},
		{"question", "I will follow up on the selection.", "ask_user", `{"question":"Which option?"}`, true},
	} {
		t.Run(tc.sid, func(t *testing.T) {
			original, b, h := testModule(t, tc.reply, nil, true)
			b.SetStore(store)
			b.SetSessions("box", proto.Session{MachineID: "box", SessionID: tc.sid, Assistant: true, Status: proto.StatusDone})
			check := func(want int) {
				NewModule(b, h, original.ids).Check(ctx, "box", tc.sid)
				n, _, _, err := store.PromiseReceipts(ctx, digest("box/"+tc.sid))
				if err != nil || n != want {
					t.Fatalf("got %d, want %d, err %v", n, want, err)
				}
			}
			check(1)
			h.reply = "Recorded."
			origin := proto.Item{Role: "user"}
			if tc.reminder {
				origin.From = "promise_check"
			}
			if tc.sid == "daily" {
				for _, input := range []string{`{"at":"1d"}`, `{"every":"7d"}`, `{"every":"24h","enabled":false}`} {
					h.items = append([]proto.Item{origin}, promiseTestItems(tc.tool, input, false)...)
					check(1)
				}
			}
			h.items = append([]proto.Item{origin}, promiseTestItems(tc.tool, tc.input, true)...)
			check(1)
			h.items = append([]proto.Item{origin}, promiseTestItems(tc.tool, tc.input, false)...)
			check(0)
			if h.count() != 1 {
				t.Fatal("reminder feedback loop")
			}
		})
	}
}

func TestInvalidWritesNeverReconcile(t *testing.T) {
	for _, tc := range []struct{ tool, input string }{
		{"todo_update", `{"remind":""}`}, {"todo_update", `{"title":"rename"}`}, {"task_review", `{"verdict":"parked"}`}, {"agent_send", `{"message":"ok"}`}, {"schedule_routine", `{"enabled":false}`},
	} {
		got := evaluateTurn("Recorded.", promiseTestItems(tc.tool, tc.input, false))
		if len(got.actions) != 0 {
			t.Fatal(tc)
		}
	}
}

func TestMatchesCadenceClockAndWeekdays(t *testing.T) {
	for _, tc := range []struct {
		name, tool, input, want, promise string
		ok                               bool
	}{
		{"fullwidth colon mismatch", "schedule_followup", `{"cron":"0 9 * * *"}`, "daily check", "我会每天 18：00 核查进度。", false},
		{"fullwidth colon match", "schedule_followup", `{"cron":"0 18 * * *"}`, "daily check", "我会每天 18：00 核查进度。", true},
		{"recurring cron clock mismatch", "schedule_followup", `{"cron":"0 9 * * 1,3,5"}`, "recurring check", "我会定期在 18:00 核查。", false},
		{"recurring cron clock match", "schedule_followup", `{"cron":"0 18 * * 1,3,5"}`, "recurring check", "我会定期在 18:00 核查。", true},
		{"routine duplicate weekdays not daily", "schedule_routine", `{"time":"09:00","weekdays":[1,1,1,1,1,1,1]}`, "daily check", "", false},
		{"routine all 7 weekdays with dup is daily", "schedule_routine", `{"time":"09:00","weekdays":[1,2,3,4,5,6,7,7]}`, "daily check", "", true},
		{"routine duplicate single weekday is weekly", "schedule_routine", `{"time":"09:00","weekdays":[2,2]}`, "weekly check", "", true},
		{"routine out-of-range weekday rejected", "schedule_routine", `{"time":"09:00","weekdays":[9]}`, "weekly check", "", false},
		{"routine zero weekday rejected for recurring", "schedule_routine", `{"time":"09:00","weekdays":[0]}`, "recurring check", "", false},
		{"every without at fails explicit clock", "schedule_followup", `{"every":"24h"}`, "daily check", "我会每天 18:00 核查进度。", false},
		{"every with relative at fails explicit clock", "schedule_followup", `{"every":"24h","at":"1d"}`, "daily check", "我会每天 18:00 核查进度。", false},
		{"every with wrong rfc3339 clock fails", "schedule_followup", `{"every":"24h","at":"2026-01-02T09:00:00Z"}`, "daily check", "我会每天 18:00 核查进度。", false},
		{"every with matching rfc3339 clock passes", "schedule_followup", `{"every":"24h","at":"2026-01-02T18:00:00Z"}`, "daily check", "我会每天 18:00 核查进度。", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := matchesCadence(tc.tool, []byte(tc.input), tc.want, tc.promise); got != tc.ok {
				t.Fatalf("matchesCadence(%s, %s, %q, %q) = %v, want %v", tc.tool, tc.input, tc.want, tc.promise, got, tc.ok)
			}
		})
	}
}

func TestMatchesCadenceWeekdaysRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		days := rapid.SliceOfN(rapid.IntRange(-1, 9), 0, 10).Draw(t, "weekdays")
		want := rapid.SampledFrom([]string{"daily check", "weekly check", "recurring check"}).Draw(t, "want")
		raw, err := json.Marshal(map[string]any{"time": "09:00", "weekdays": days})
		if err != nil {
			t.Fatal(err)
		}
		valid := true
		uniq := map[int]bool{}
		for _, d := range days {
			if d < 1 || d > 7 {
				valid = false
			} else {
				uniq[d] = true
			}
		}
		var expect bool
		if valid {
			n := len(uniq)
			if len(days) == 0 {
				n = 7
			}
			switch want {
			case "recurring check":
				expect = true
			case "daily check":
				expect = n == 7
			case "weekly check":
				expect = n == 1
			}
		}
		if got := matchesCadence("schedule_routine", raw, want, ""); got != expect {
			t.Fatalf("weekdays=%v want=%q: got=%v expect=%v", days, want, got, expect)
		}
	})
}

func TestMatchesCadenceCron(t *testing.T) {
	for _, tc := range []struct {
		name, cron, want, promise string
		ok                        bool
	}{
		// Hourly coverage and false-positive regressions
		{"hourly plain", "0 * * * *", "hourly", "", true},
		{"hourly alias", "@hourly", "hourly", "", true},
		{"hourly non-zero minute", "30 * * * *", "hourly", "", true},
		{"hourly business hours rejected", "0 9-18 * * 1-5", "hourly", "", false},
		{"hourly daytime only rejected", "0 9-18 * * *", "hourly", "", false},
		{"hourly first ten hours rejected", "0 0-9 * * *", "hourly", "", false},
		{"hourly partial months rejected", "0 * * 1-6 *", "hourly", "", false},
		{"hourly weekdays only rejected", "0 * * * 1-5", "hourly", "", false},
		{"hourly partial dom rejected", "0 * 25-31 * *", "hourly", "", false},
		{"hourly Vixie OR all dom", "0 * 1-31 * 1", "hourly", "", true},
		{"hourly Vixie OR all dow", "0 * 15 * 0-6", "hourly", "", true},
		{"hourly Vixie OR misses Sun 31st", "0 * 1-30 * 1-6", "hourly", "", false},
		{"hourly explicit clock matches minute", "30 * * * *", "hourly", "我会每小时 09:30 核查。", true},
		{"hourly explicit clock wrong minute", "0 * * * *", "hourly", "我会每小时 09:30 核查。", false},
		// Daily coverage
		{"daily plain", "0 9 * * *", "daily check", "", true},
		{"daily alias", "@daily", "daily check", "", true},
		{"daily midnight alias", "@midnight", "daily check", "", true},
		{"daily weekdays rejected", "0 9 * * 1-5", "daily check", "", false},
		{"daily partial year rejected", "0 9 * 1-11 *", "daily check", "", false},
		{"daily Vixie OR all dom", "0 9 1-31 * 1", "daily check", "", true},
		{"daily Vixie OR all dow", "0 9 15 * 0-6", "daily check", "", true},
		{"daily twice a day rejected", "0 9,18 * * *", "daily check", "我会每天 18:00 核查进度。", false},
		// Weekly coverage
		{"weekly plain", "0 9 * * 2", "weekly check", "", true},
		{"weekly sunday 7", "0 9 * * 7", "weekly check", "", true},
		{"weekly alias", "@weekly", "weekly check", "", true},
		{"weekly partial year rejected", "0 9 * 1-5 1", "weekly check", "", false},
		{"weekly Vixie AND odd Mondays rejected", "0 9 */2 * 1", "weekly check", "", false},
		{"weekly Vixie OR 13th or Friday rejected", "0 9 13 * 5", "weekly check", "", false},
		{"weekly star step 1 allowed", "0 9 */1 * 2", "weekly check", "", true},
		// Monthly coverage (preserving day 29–31 short-month skipping)
		{"monthly 1st", "0 9 1 * *", "monthly", "", true},
		{"monthly alias", "@monthly", "monthly", "", true},
		{"monthly 29th", "0 9 29 * *", "monthly", "", true},
		{"monthly 29th missing feb rejected", "0 9 29 1,3-12 *", "monthly", "", false},
		{"monthly 30th", "0 9 30 * *", "monthly", "", true},
		{"monthly 31st", "0 9 31 * *", "monthly", "", true},
		{"monthly 31st explicit 31-day months", "0 9 31 1,3,5,7,8,10,12 *", "monthly", "", true},
		{"monthly 31st missing dec rejected", "0 9 31 1,3,5,7,8,10 *", "monthly", "", false},
		{"monthly 1st missing dec rejected", "0 9 1 1-11 *", "monthly", "", false},
		{"monthly yearly alias rejected", "@yearly", "monthly", "", false},
		// Recurring check & explicit clock
		{"recurring business hours", "0 9-18 * * 1-5", "recurring check", "", true},
		{"recurring multi-hour clock match", "0 9,18 * * 1,3,5", "recurring check", "我会定期在 18:00 核查。", true},
		{"recurring multi-hour clock mismatch", "0 9,18 * * 1,3,5", "recurring check", "我会定期在 12:00 核查。", false},
		// Empty want fails closed
		{"empty want rejected", "0 9 * * *", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(map[string]any{"cron": tc.cron})
			if err != nil {
				t.Fatal(err)
			}
			if got := matchesCadence("schedule_followup", raw, tc.want, tc.promise); got != tc.ok {
				t.Fatalf("matchesCadence(cron=%q, want=%q, promise=%q) = %v, want %v", tc.cron, tc.want, tc.promise, got, tc.ok)
			}
		})
	}
	if matchesCadence("schedule_followup", []byte(`{"every":"24h"}`), "", "") {
		t.Fatal("empty want matched every=24h")
	}
}

func TestMatchesCadenceCronRapid(t *testing.T) {
	allHours := make([]int, 24)
	for h := range 24 {
		allHours[h] = h
	}
	type cronCase struct {
		expr    string
		want    string // exact unbroken cadence ("hourly", "daily check", "weekly check", "monthly"), or "" if custom
		hours   []int
		minutes []int
	}
	cases := []cronCase{
		{"@hourly", "hourly", allHours, []int{0}},
		{"@daily", "daily check", []int{0}, []int{0}},
		{"@midnight", "daily check", []int{0}, []int{0}},
		{"@weekly", "weekly check", []int{0}, []int{0}},
		{"@monthly", "monthly", []int{0}, []int{0}},
		{"@yearly", "", []int{0}, []int{0}},
		{"0 * * * *", "hourly", allHours, []int{0}},
		{"30 * * * *", "hourly", allHours, []int{30}},
		{"0 9-18 * * 1-5", "", []int{9, 10, 11, 12, 13, 14, 15, 16, 17, 18}, []int{0}},
		{"0 * * 1-6 *", "", allHours, []int{0}},
		{"0 * * * 1-5", "", allHours, []int{0}},
		{"0 9 * * *", "daily check", []int{9}, []int{0}},
		{"0 9 * 1-11 *", "", []int{9}, []int{0}},
		{"0 9 * * 1-5", "", []int{9}, []int{0}},
		{"0 9 1-31 * 1", "daily check", []int{9}, []int{0}},
		{"0 9 15 * 0-6", "daily check", []int{9}, []int{0}},
		{"0 9 1-30 * 1-6", "", []int{9}, []int{0}},
		{"0 9 * * 2", "weekly check", []int{9}, []int{0}},
		{"0 9 * * 7", "weekly check", []int{9}, []int{0}},
		{"0 9 * 1-5 1", "", []int{9}, []int{0}},
		{"0 9 */2 * 1", "", []int{9}, []int{0}},
		{"0 9 13 * 5", "", []int{9}, []int{0}},
		{"0 9 */1 * 2", "weekly check", []int{9}, []int{0}},
		{"0 9 1 * *", "monthly", []int{9}, []int{0}},
		{"0 9 29 * *", "monthly", []int{9}, []int{0}},
		{"0 9 29 1,3-12 *", "", []int{9}, []int{0}},
		{"0 9 30 * *", "monthly", []int{9}, []int{0}},
		{"0 9 31 * *", "monthly", []int{9}, []int{0}},
		{"0 9 31 1,3,5,7,8,10 *", "", []int{9}, []int{0}},
		{"0 9,18 * * 1,3,5", "", []int{9, 18}, []int{0}},
		{"0,30 * * * *", "", allHours, []int{0, 30}},
		{"0 9 29 2 *", "", []int{9}, []int{0}},
	}
	wants := []string{"hourly", "daily check", "weekly check", "monthly", "recurring check", ""}
	var matched, rejected int
	rapid.Check(t, func(t *rapid.T) {
		tc := rapid.SampledFrom(cases).Draw(t, "cron")
		want := rapid.SampledFrom(wants).Draw(t, "want")
		withClock := rapid.Bool().Draw(t, "with_clock")
		conflict := rapid.SampledFrom([]string{"", "", "", "at", "every", "disabled"}).Draw(t, "conflict")
		promise := ""
		var clockH, clockM int
		if withClock {
			clockH = rapid.SampledFrom([]int{0, 9, 12, 18, 23}).Draw(t, "hour")
			clockM = rapid.SampledFrom([]int{0, 15, 30}).Draw(t, "minute")
			promise = fmt.Sprintf("I will check at %02d:%02d.", clockH, clockM)
		}
		payload := map[string]any{"cron": tc.expr}
		switch conflict {
		case "at":
			payload["at"] = "1d"
		case "every":
			payload["every"] = "24h"
		case "disabled":
			payload["enabled"] = false
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		clockOK := !withClock || (slices.Contains(tc.hours, clockH) && slices.Contains(tc.minutes, clockM))
		cadenceOK := want == "recurring check" || (want != "" && tc.want == want)
		expect := conflict == "" && clockOK && cadenceOK
		if got := matchesCadence("schedule_followup", raw, want, promise); got != expect {
			t.Fatalf("cron=%q want=%q promise=%q conflict=%q: got=%v expect=%v",
				tc.expr, want, promise, conflict, got, expect)
		}
		if expect {
			matched++
		} else {
			rejected++
		}
	})
	if matched == 0 || rejected == 0 {
		t.Fatalf("rapid coverage imbalanced: matched=%d rejected=%d", matched, rejected)
	}
}
