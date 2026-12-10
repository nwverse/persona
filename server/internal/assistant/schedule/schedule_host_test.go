//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/schedulebackoff"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A run that ends after a newer run or skip of its task started is history only: the slow 09:01 run (an assistant
// that takes a while to give up) records its failure after the 11:00 skip, and the task still says skipped (#556).
func TestALateRunDoesNotOverwriteANewerStatus(t *testing.T) {
	f := newFakeHub()
	f.settings = &Settings{Timezone: "Asia/Shanghai"}
	h := newStorelessService(t, f)
	loc, _ := time.LoadLocation("Asia/Shanghai")
	at := func(hh, mm int) time.Time { return time.Date(2026, 10, 26, hh, mm, 0, 0, loc) }
	setTasks(h, schedule.Task{ID: "r", Title: "早报", Prompt: "x", Repeat: schedule.RepeatDaily, Time: "09:00", Enabled: true,
		LastRun: at(11, 0).UTC(), LastStatus: schedule.RunSkipped, LastError: "Persona 停机，错过了时间"})

	h.schedule().RecordRun(schedule.ScheduleRun{Kind: "routine", RefID: "r", Status: schedule.RunFailed, Error: "assistant machine is not configured", Of: at(9, 1).UTC()})
	r, _ := taskByID(h, "r")
	if r.LastStatus != schedule.RunSkipped || r.LastError != "Persona 停机，错过了时间" {
		t.Fatalf("the late run overwrote the newer status: %+v", r)
	}
	sc := h.schedule().LoadSchedule(context.Background())
	sc.Mu.Lock()
	n := len(sc.Runs)
	sc.Mu.Unlock()
	if n != 1 {
		t.Fatalf("the late run is not in the history: %d runs", n)
	}
	// The run of the current LastRun, and "Run now" (started after it), do set it.
	h.schedule().RecordRun(schedule.ScheduleRun{Kind: "routine", RefID: "r", Status: schedule.RunOK, SessionID: "s2", Of: at(11, 0).UTC()})
	if r, _ := taskByID(h, "r"); r.LastStatus != schedule.RunOK || r.LastSessionID != "s2" {
		t.Fatalf("the latest run's status: %+v", r)
	}
	h.schedule().RecordRun(schedule.ScheduleRun{Kind: "routine", RefID: "r", Status: schedule.RunFailed, Error: "x", Manual: true, Of: at(11, 30).UTC()})
	if r, _ := taskByID(h, "r"); r.LastStatus != schedule.RunFailed {
		t.Fatalf("立即运行 after it: %+v", r)
	}
}

// A hub set up before kept its morning / evening briefing prompts as they were saved: one byte for byte an earlier default gets the
// current default when the schedule is read, so the morning briefing puts what waits on the owner first. One the owner changed,
// even by a character, and another task holding the old text, are left alone.
func TestUpgradeDefaultRoutines(t *testing.T) {
	formerM, formerE := prompts.FormerMorningRoutines(), prompts.FormerEveningRoutines()
	edited := formerM[0] + "\n另外提醒我喝水。"
	tasks := []schedule.Task{
		{ID: "morning", Repeat: schedule.RepeatDaily, Prompt: formerM[0]},
		{ID: "evening", Repeat: schedule.RepeatDaily, Prompt: formerE[0]},
		{ID: "rt_mine", Repeat: schedule.RepeatDaily, Prompt: formerM[1]},
	}
	if !schedule.UpgradeDefaultRoutines(tasks) {
		t.Fatal("nothing upgraded")
	}
	if tasks[0].Prompt != prompts.RenderMorningRoutine() || tasks[1].Prompt != prompts.RenderEveningRoutine() {
		t.Fatalf("the defaults are current: %q / %q", tasks[0].Prompt, tasks[1].Prompt)
	}
	if tasks[2].Prompt != formerM[1] {
		t.Fatal("another task holding the old text is not the default one: left alone")
	}
	if schedule.UpgradeDefaultRoutines(tasks) {
		t.Fatal("current prompts are not upgraded again")
	}
	mine := []schedule.Task{{ID: "morning", Repeat: schedule.RepeatDaily, Prompt: edited}, {ID: "evening", Repeat: schedule.RepeatDaily, Prompt: formerE[0] + " "}}
	if schedule.UpgradeDefaultRoutines(mine) || mine[0].Prompt != edited {
		t.Fatalf("an edited prompt is never touched: %q", mine[0].Prompt)
	}
	for _, p := range append(formerM, formerE...) {
		if !strings.HasPrefix(p, "给我今天的早报") && !strings.HasPrefix(p, "今天的晚间回顾") {
			t.Fatalf("a former default is what hubs saved: %q", p)
		}
	}
}

func TestStoredMorningBriefingUpgrade(t *testing.T) {
	raw, err := os.ReadFile("../compat/routine_morning_former4.md")
	if err != nil {
		t.Fatal(err)
	}
	previous := strings.TrimSuffix(string(raw), "\n")
	custom := previous + " "
	for _, tc := range []struct {
		name       string
		prompt     string
		wantPrompt string
		wantFacts  bool
	}{
		{name: "previous default", prompt: previous, wantPrompt: prompts.RenderMorningRoutine(), wantFacts: true},
		{name: "edited by one byte", prompt: custom, wantPrompt: custom},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store := &flakyScheduleStore{data: map[string][]byte{}}
			task := schedule.Task{ID: "morning", Title: "My morning", Repeat: schedule.RepeatDaily, Time: "08:45", Prompt: tc.prompt}
			if err := store.PutSetting(ctx, schedule.TasksKey, []schedule.Task{task}); err != nil {
				t.Fatal(err)
			}
			h := newServiceOn(t, newFakeHub(), store)
			if got, ok := taskByID(h, task.ID); !ok || got.Prompt != tc.wantPrompt || got.Facts != tc.wantFacts {
				t.Fatalf("loaded morning: found %t, facts %t, prompt %q", ok, got.Facts, got.Prompt)
			}
			var saved []schedule.Task
			if _, err := store.Setting(ctx, schedule.TasksKey, &saved); err != nil {
				t.Fatal(err)
			}
			if len(saved) != 1 || saved[0].Prompt != tc.wantPrompt || saved[0].Facts != tc.wantFacts ||
				saved[0].Title != task.Title || saved[0].Time != task.Time || saved[0].Enabled != task.Enabled {
				t.Fatalf("saved schedule: %+v", saved)
			}
		})
	}
}

func TestDefaultMorningBriefingReadsCalendarWithoutScheduling(t *testing.T) {
	prompt := prompts.RenderMorningRoutine()
	if !strings.Contains(prompt, "今天的日程（飞书日历 + iPhone 日历，合并去重）") || !strings.Contains(prompt, "需要准备的会") {
		t.Fatalf("morning briefing must summarize today's calendar and flag meetings that need prep: %q", prompt)
	}
	if strings.Contains(prompt, "schedule_followup") {
		t.Fatalf("the default morning briefing must not schedule meeting prep: %q", prompt)
	}
}
