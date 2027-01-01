package agy

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestScheduledBackgroundWaitBoundaries(t *testing.T) {
	start := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	due := start.Add(30 * time.Minute)
	timer := proto.BackgroundTask{Kind: proto.BackgroundTaskKindMonitor, StartedAt: start, ExpiresAt: &due}
	cron := proto.BackgroundTask{Kind: proto.BackgroundTaskKindMonitor, StartedAt: start, Description: "Cron: 30 * * * * Check status"}
	for _, tc := range []struct {
		name   string
		task   proto.BackgroundTask
		now    time.Time
		recent time.Time
		want   bool
	}{
		{"timer before deadline", timer, due.Add(-time.Nanosecond), start, true},
		{"timer at deadline", timer, due, start, false},
		{"cron before wake", cron, due.Add(-time.Nanosecond), start, true},
		{"cron missed wake", cron, due.Add(time.Minute), start, false},
		{"cron after wake and another completed turn", cron, due.Add(time.Minute), due, true},
		{"legacy timer", proto.BackgroundTask{Kind: proto.BackgroundTaskKindMonitor, StartedAt: start, Description: "timer: 30m, Prompt: Check status"}, due.Add(-time.Second), start, true},
		{"cron alias", proto.BackgroundTask{Kind: proto.BackgroundTaskKindMonitor, StartedAt: start, Description: "Cron: @hourly, Prompt: Check status"}, due, start, true},
		{"unknown cron", proto.BackgroundTask{Kind: proto.BackgroundTaskKindMonitor, StartedAt: start, Description: "Cron: hourly"}, due, start, false},
		{"unrelated monitor", proto.BackgroundTask{Kind: proto.BackgroundTaskKindMonitor, StartedAt: start, Description: "Watch build output"}, due, start, false},
		{"monitor that runs a command", proto.BackgroundTask{Kind: proto.BackgroundTaskKindMonitor, ExpiresAt: &due, Command: "watch build-status"}, start, start, false},
		{"terminal task in inventory", proto.BackgroundTask{Kind: proto.BackgroundTaskKindMonitor, ExpiresAt: &due, Status: proto.BackgroundTaskStatusCompleted}, start, start, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := []proto.Session{
				{Agent: AgentName, Status: proto.StatusDone, UpdatedAt: tc.recent, Background: []proto.BackgroundTask{tc.task}},
				{Agent: "claude", Status: proto.StatusDone, UpdatedAt: tc.recent, Background: []proto.BackgroundTask{tc.task}},
			}
			MarkScheduledBackgroundWaits(rows, tc.now)
			if rows[0].BackgroundWaiting != tc.want || rows[1].BackgroundWaiting {
				t.Fatalf("waiting = %v for Antigravity and %v for Claude, want %v and false", rows[0].BackgroundWaiting, rows[1].BackgroundWaiting, tc.want)
			}
		})
	}
}

func TestRapidScheduledBackgroundWait(t *testing.T) {
	start := time.Date(2026, 12, 30, 10, 10, 0, 0, time.UTC)
	deadline := start.Add(2 * time.Hour)
	temporal := []proto.BackgroundTask{
		{Kind: proto.BackgroundTaskKindMonitor, ExpiresAt: &deadline, StartedAt: start},
		{Kind: proto.BackgroundTaskKindMonitor, Description: "Timer: 2h", StartedAt: start},
		{Kind: proto.BackgroundTaskKindMonitor, Description: "Cron: 0 */2 * * * Check status", StartedAt: start},
	}
	active := []proto.BackgroundTask{
		{Kind: proto.BackgroundTaskKindShell, Command: "build"},
		{Kind: proto.BackgroundTaskKindAgent},
		{Kind: proto.BackgroundTaskKindWorkflow},
		{Kind: proto.BackgroundTaskKindMonitor, Description: "Watch build output"},
		{Kind: "future-kind"},
	}
	rapid.Check(t, func(t *rapid.T) {
		tasks := rapid.SliceOfN(rapid.SampledFrom(temporal), 1, 8).Draw(t, "schedules")
		for _, task := range rapid.SliceOfN(rapid.SampledFrom(active), 0, 8).Draw(t, "services") {
			task.Daemon = true
			tasks = slices.Insert(tasks, rapid.IntRange(0, len(tasks)).Draw(t, "service position"), task)
		}
		s := proto.Session{Agent: AgentName, UpdatedAt: start,
			Status:     rapid.SampledFrom([]string{proto.StatusDone, proto.StatusIdle}).Draw(t, "resting status"),
			Background: tasks,
		}
		assertWait := func(row proto.Session, want bool) {
			rows := []proto.Session{row}
			MarkScheduledBackgroundWaits(rows, start.Add(time.Minute))
			if got := rows[0].BackgroundWaiting; got != want {
				t.Fatalf("waiting = %v, want %v; status %q, tasks %+v", got, want, row.Status, row.Background)
			}
		}

		assertWait(s, true)
		work := rapid.SampledFrom(active).Draw(t, "active task")
		pos := rapid.IntRange(0, len(tasks)).Draw(t, "active task position")
		mixed := s
		mixed.Background = slices.Insert(slices.Clone(tasks), pos, work)
		assertWait(mixed, false)
		mixed.Background[pos].Daemon = true
		assertWait(mixed, true)

		mixed = s
		switch rapid.IntRange(0, 7).Draw(t, "foreground or other activity") {
		case 0:
			mixed.Status = proto.StatusWorking
		case 1:
			mixed.Status = proto.StatusBlocked
		case 2:
			mixed.Starting = true
		case 3:
			mixed.PendingInteractions = 1
		case 4:
			mixed.Subagents = []proto.Subagent{{Running: true}}
		case 5:
			mixed.Workflows = []proto.Workflow{{Status: proto.WorkflowRunning}}
		case 6:
			mixed.Background = slices.Repeat(temporal[:1], BackgroundMaxRunning)
		case 7:
			mixed.Compaction = &proto.Compaction{State: proto.CompactionRunning}
		}
		assertWait(mixed, false)

		mixed = s
		mixed.Background = slices.Clone(tasks)
		for i := range mixed.Background {
			mixed.Background[i].Daemon = true
		}
		assertWait(mixed, false)
		mixed.Background = nil
		assertWait(mixed, false)
	})
}
