package sidebar

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func syntheticTreeSessions(n int, t0 time.Time) []proto.Session {
	list := make([]proto.Session, n)
	for i := range list {
		state := proto.StateWorking
		status := proto.StatusWorking
		if i%2 == 1 {
			state = proto.StateIdle
			status = proto.StatusIdle
		}
		list[i] = proto.Session{
			MachineID:     "box-a",
			SessionID:     fmt.Sprintf("sess-%03d", i),
			Agent:         "codex",
			Launcher:      "codex",
			Title:         fmt.Sprintf("Synthetic task %d", i),
			State:         state,
			Status:        status,
			Cwd:           fmt.Sprintf("/work/repo-%d", i%4),
			Branch:        "main",
			UpdatedAt:     t0.Add(time.Duration(i) * time.Second),
			StateSince:    t0,
			Rev:           int64(100 + i),
			LastText:      "Streaming status output",
			ContextTokens: int32(10000 + i),
			ContextWindow: 200000,
		}
	}
	return list
}

func TestSessionChangeFilterSuppressesNonTreeChurn(t *testing.T) {
	t0 := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	var f SessionChangeFilter
	list := syntheticTreeSessions(12, t0)

	if !f.Changed("box-a", list) {
		t.Fatal("first list for machine must report changed")
	}
	if f.Changed("box-a", list) {
		t.Fatal("identical list must not report changed")
	}

	// Non-tree streaming fields (Rev, LastText, ContextTokens, PaneID, Model, UpdatedAt while working)
	// and list reordering must not trigger a direction tree rebuild.
	churn := slices.Clone(list)
	churn[0].Rev += 50
	churn[0].LastText = "Updated streaming chunk"
	churn[0].ContextTokens += 4096
	churn[0].PaneID = "w1:p9"
	churn[0].Model = "model-next"
	churn[0].UpdatedAt = t0.Add(45 * time.Second) // working session UpdatedAt churn
	churn[1].Rev += 10
	churn[1].LastText = "Preview text changed"
	slices.Reverse(churn)
	if f.Changed("box-a", churn) {
		t.Fatal("non-tree field churn and reordering must not invalidate direction tree")
	}
}

func TestSessionChangeFilterInvalidatesOnTreeChanges(t *testing.T) {
	t0 := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		mutate func([]proto.Session) []proto.Session
	}{
		{"state transition", func(l []proto.Session) []proto.Session { l[0].State = proto.StateNeedsYou; return l }},
		{"status transition", func(l []proto.Session) []proto.Session { l[0].Status = proto.StatusIdle; return l }},
		{"title rename", func(l []proto.Session) []proto.Session { l[0].Title = "Renamed task"; return l }},
		{"parent change", func(l []proto.Session) []proto.Session { l[0].ParentSessionID = "parent-1"; return l }},
		{"space change", func(l []proto.Session) []proto.Session { l[1].Space = "health"; return l }},
		{"archived change", func(l []proto.Session) []proto.Session { l[1].Archived = true; return l }},
		{"deleted tombstone", func(l []proto.Session) []proto.Session { l[1].SetDeleted(true); return l }},
		{"subagent running", func(l []proto.Session) []proto.Session {
			l[0].Subagents = []proto.Subagent{{ID: "sub-1", Running: true}}
			return l
		}},
		{"idle updated_at moves", func(l []proto.Session) []proto.Session { l[1].UpdatedAt = t0.Add(10 * time.Minute); return l }},
		{"session removed", func(l []proto.Session) []proto.Session { return l[:len(l)-1] }},
		{"empty list clears digest", func([]proto.Session) []proto.Session { return nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var f SessionChangeFilter
			base := syntheticTreeSessions(4, t0)
			if !f.Changed("box-a", base) {
				t.Fatal("initial snapshot must report changed")
			}
			next := tc.mutate(slices.Clone(base))
			if !f.Changed("box-a", next) {
				t.Fatalf("%s must invalidate direction tree", tc.name)
			}
		})
	}
}

func TestSessionChangeFilterConcurrentRace(t *testing.T) {
	t0 := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	var f SessionChangeFilter
	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			machine := fmt.Sprintf("box-%d", id%3)
			list := syntheticTreeSessions(16, t0)
			for i := range 100 {
				list[0].Rev = int64(i)
				if i%10 == 0 {
					list[0].Title = fmt.Sprintf("Title %d-%d", id, i)
				}
				_ = f.Changed(machine, list)
				if i%33 == 0 {
					f.Reset()
				}
			}
		}(g)
	}
	wg.Wait()
}

func BenchmarkSessionChangeFilter(b *testing.B) {
	t0 := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	var f SessionChangeFilter
	list := syntheticTreeSessions(200, t0)
	f.Changed("box-a", list)
	b.ReportAllocs()
	for b.Loop() {
		list[0].Rev++
		list[0].UpdatedAt = t0.Add(time.Second)
		if f.Changed("box-a", list) {
			b.Fatal("expected non-tree churn to be suppressed")
		}
	}
}
