package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func writeAppCheckpointMeta(t *testing.T, dataDir, day, stage string) {
	t.Helper()
	dir := curate.DailyCheckpointDir(dataDir, day)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	meta := curate.DailyCheckpointMeta{
		Version: curate.DailyCheckpointVersion, Day: day, PromptVer: schema.DailyPrompt,
		Ruleset: schema.Ruleset, Stage: stage, Finished: false,
	}
	b, _ := json.Marshal(meta)
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTickRunsUnfinishedDaysOldestFirstSingleFlight(t *testing.T) {
	a, st := toolApp(t)
	a.c.Live = &curate.Live{}
	now := time.Date(2026, 12, 25, 4, 0, 0, 0, time.UTC)
	a.c.Now = func() time.Time { return now }
	a.c.Loc = time.UTC
	a.c.Cfg.DailyAt = ""
	a.c.Cfg.WeeklyAt = ""
	a.c.Cfg.FastMinutes = 0
	a.c.Cfg.BackfillDays = 0
	a.c.Cfg.RerunRange = ""
	a.hubLoc = time.UTC

	writeAppCheckpointMeta(t, st.Dir, "2026-12-23", curate.DailyStageS2)
	writeAppCheckpointMeta(t, st.Dir, "2026-12-24", curate.DailyStageS1)

	var mu sync.Mutex
	var started []string
	inFlight := false
	a.startPassForTest = func(_ context.Context, kind, period string) bool {
		if kind != "daily" {
			t.Errorf("start kind = %q, want daily", kind)
		}
		mu.Lock()
		defer mu.Unlock()
		if inFlight {
			t.Error("overlapping daily starts")
		}
		inFlight = true
		started = append(started, period)
		inFlight = false
		return true
	}

	a.tick(context.Background())
	if err := os.RemoveAll(curate.DailyCheckpointDir(st.Dir, "2026-12-23")); err != nil {
		t.Fatal(err)
	}
	a.tick(context.Background())
	mu.Lock()
	got := slices.Clone(started)
	mu.Unlock()
	want := []string{"2026-12-23", "2026-12-24"}
	if !slices.Equal(got, want) {
		t.Fatalf("daily start order = %v, want %v", got, want)
	}
}

func TestTickDoesNotOvertakeBlockedOldestDay(t *testing.T) {
	a, st := toolApp(t)
	a.c.Live = &curate.Live{}
	now := time.Date(2026, 12, 25, 4, 0, 0, 0, time.UTC)
	a.c.Now = func() time.Time { return now }
	a.c.Loc = time.UTC
	a.c.Cfg.DailyAt = ""
	a.c.Cfg.WeeklyAt = ""
	a.c.Cfg.FastMinutes = 0
	a.c.Cfg.BackfillDays = 0
	a.c.Cfg.RerunRange = ""
	a.hubLoc = time.UTC
	writeAppCheckpointMeta(t, st.Dir, "2026-12-23", curate.DailyStageS2)
	writeAppCheckpointMeta(t, st.Dir, "2026-12-24", curate.DailyStageS1)
	var started []string
	a.startPassForTest = func(_ context.Context, _ string, period string) bool {
		started = append(started, period)
		return true
	}
	a.dailyBackoff = map[string]dailyBackoffState{"2026-12-23": {nextTry: now.Add(time.Hour)}}
	a.tick(context.Background())
	if len(started) != 0 {
		t.Fatalf("newer daily overtook a blocked oldest day: %v", started)
	}
	delete(a.dailyBackoff, "2026-12-23")
	a.tick(context.Background())
	if !slices.Equal(started, []string{"2026-12-23"}) {
		t.Fatalf("after the block cleared, starts = %v, want only 2026-12-23", started)
	}
}

func TestUnfinishedDailyPreemptsHistoryLane(t *testing.T) {
	a, st := toolApp(t)
	a.c.Live = &curate.Live{}
	now := time.Date(2026, 12, 25, 4, 0, 0, 0, time.UTC)
	a.c.Now = func() time.Time { return now }
	a.c.Loc = time.UTC
	a.c.Cfg.DailyAt = ""
	a.c.Cfg.WeeklyAt = ""
	a.c.Cfg.FastMinutes = 0
	a.c.Cfg.BackfillDays = 0
	a.c.Cfg.RerunRange = ""
	a.hubLoc = time.UTC
	writeAppCheckpointMeta(t, st.Dir, "2026-12-23", curate.DailyStageS2)

	a.startPassForTest = func(context.Context, string, string) bool { return true }
	a.tick(context.Background())

	hl := curate.DefaultHistoryLane()
	hl.Enabled = true
	hl.Mode = curate.HistoryModeShadow
	hl.Windows = []string{"00:00-23:59"}
	a.c.UpdateConfig(func(cf *curate.Config) { cf.HistoryLane = hl })
	a.histSeams = &historyRunSeams{
		Caller:       &wiringFakeCaller{},
		Now:          func() time.Time { return now },
		Sleep:        func(context.Context, time.Duration) error { return nil },
		MemorySample: func() int64 { return 64 },
	}
	a.histMu.Lock()
	a.histLastDiscover = now
	a.histMu.Unlock()
	a.maybeRunHistory(context.Background())
	a.histMu.Lock()
	running := a.histRunning
	a.histMu.Unlock()
	if running {
		t.Fatal("history lane started while an unfinished daily pass was runnable")
	}
	if !a.historyYieldsForDailyResume(now) {
		t.Fatal("history yield predicate = false, want true")
	}
}

func TestUnfinishedCheckpointWarningAppearsInStatusAndUI(t *testing.T) {
	a, st := toolApp(t)
	a.c.Live = &curate.Live{}
	days := []string{"2026-12-19", "2026-12-20", "2026-12-21", "2026-12-22", "2026-12-23", "2026-12-24"}
	for _, day := range days {
		writeAppCheckpointMeta(t, st.Dir, day, curate.DailyStageS2)
	}
	status, err := call(t, a, "enkeep_rerun_status", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Unfinished daily checkpoints: count=6/7", "level=WARN", "bytes=", "days=2026-12-19"} {
		if !strings.Contains(status, want) {
			t.Errorf("rerun status missing %q:\n%s", want, status)
		}
	}
	view, err := a.health(context.Background(), &ext.UIRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(view); err != nil {
		t.Fatalf("health view: %v", err)
	}
	raw, _ := json.Marshal(view)
	page := string(raw)
	if !strings.Contains(page, "Unfinished daily checkpoints") || !strings.Contains(page, "count=6/7") {
		t.Fatalf("health page missing unfinished-checkpoint warning: %s", page)
	}
}
