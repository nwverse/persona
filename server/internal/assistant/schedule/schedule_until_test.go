//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestUntilExpiresAnIntervalThatIsAlreadyDue(t *testing.T) {
	h, loc := untilService(t)
	now := time.Date(2026, 11, 9, 10, 0, 0, 0, loc)
	at := now.Add(-time.Hour)
	end := now.Add(-time.Minute)
	setTasks(h, schedule.Task{ID: "p", Title: "巡检", Prompt: "看看", Repeat: schedule.RepeatInterval, EveryMinutes: 30,
		At: at, Until: end.UTC(), Enabled: true})

	h.schedule().RunDue(context.Background(), now)

	got, ok := taskByID(h, "p")
	reason := i18n.T(i18n.Default, "assistant-schedule.until")
	if !ok || got.Enabled || !got.At.Equal(at) || !got.LastRun.Equal(now.UTC()) || got.LastStatus != schedule.RunSkipped || got.LastError != reason {
		t.Fatalf("an interval whose end time has passed is turned off, not run: %+v", got)
	}
	runs := scheduleRuns(h)
	if len(runs) != 1 || runs[0].Status != schedule.RunSkipped || runs[0].Error != reason || runs[0].RefID != "p" ||
		runs[0].Kind != got.Kind() || runs[0].Title != "巡检" || !runs[0].Due.Equal(end.UTC()) ||
		!runs[0].At.Equal(now.UTC()) || !runs[0].Of.Equal(now.UTC()) || !runs[0].Ended {
		t.Fatalf("skipped run: %+v", runs)
	}
}

func TestUntilExpiresADailyThatIsNotDueYet(t *testing.T) {
	h, loc := untilService(t)
	now := time.Date(2026, 11, 9, 10, 0, 0, 0, loc)
	last := time.Date(2026, 11, 9, 9, 0, 0, 0, loc)
	end := time.Date(2026, 11, 9, 9, 30, 0, 0, loc)
	setTasks(h, schedule.Task{ID: "d", Title: "早报", Prompt: "x", Repeat: schedule.RepeatDaily, Time: "09:00", Enabled: true,
		LastRun: last.UTC(), Until: end.UTC()})

	h.schedule().RunDue(context.Background(), now)
	h.schedule().SchedState().Inflight.Wait()

	got, _ := taskByID(h, "d")
	reason := i18n.T(i18n.Default, "assistant-schedule.until")
	if got.Enabled || got.LastStatus != schedule.RunSkipped || got.LastError != reason {
		t.Fatalf("a daily task past its end time is turned off even when today's run already happened: %+v", got)
	}
	runs := scheduleRuns(h)
	if len(runs) != 1 || runs[0].Status != schedule.RunSkipped || runs[0].Error != reason || !runs[0].Due.Equal(end.UTC()) || runs[0].RefID != "d" {
		t.Fatalf("skipped run: %+v", runs)
	}
}

func TestUntilAtTheExactEndTimeDoesNotRun(t *testing.T) {
	h, _ := untilService(t)
	now := time.Now().UTC().Truncate(time.Second)
	at := now.Add(-time.Minute)
	setTasks(h, schedule.Task{ID: "p", Title: "巡检", Prompt: "w", Repeat: schedule.RepeatInterval, EveryMinutes: 30,
		At: at, Until: now, Enabled: true})

	h.schedule().RunDue(context.Background(), now)

	got, _ := taskByID(h, "p")
	if got.Enabled || !got.At.Equal(at) || got.LastStatus != schedule.RunSkipped {
		t.Fatalf("a run at exactly the end time does not go: %+v", got)
	}
}

func TestUntilInDescribeSchedule(t *testing.T) {
	h, loc := untilService(t)
	end := time.Date(2026, 12, 1, 18, 0, 0, 0, loc)
	hidden := time.Date(2026, 12, 2, 18, 0, 0, 0, loc)
	setTasks(h,
		schedule.Task{ID: "d", Title: "早报", Prompt: "x", Repeat: schedule.RepeatDaily, Time: "09:00", Enabled: true, Until: end.UTC()},
		schedule.Task{ID: "e", Title: "晚报", Prompt: "y", Repeat: schedule.RepeatDaily, Time: "21:00", Enabled: true},
		schedule.Task{ID: "f", Title: "一次", Prompt: "z", Repeat: schedule.RepeatOnce, At: time.Now().Add(time.Hour), Enabled: true, Until: hidden.UTC()},
	)
	text := h.schedule().DescribeSchedule(context.Background(), "")
	line := func(id string) string {
		t.Helper()
		for _, l := range strings.Split(text, "\n") {
			if strings.Contains(l, "- "+id+" ") {
				return l
			}
		}
		t.Fatalf("no line for %s in %s", id, text)
		return ""
	}
	if !strings.Contains(line("d"), ", until 2026-12-01 18:00") {
		t.Fatalf("daily: %s", text)
	}
	if strings.Contains(line("e"), ", until") || strings.Contains(line("f"), ", until") || strings.Contains(text, "2026-12-02 18:00") {
		t.Fatalf("end time showed where it should not: %s", text)
	}
}
