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
	seedRich := func(base []proto.Session) []proto.Session {
		out := slices.Clone(base)
		out[0].Subagents = []proto.Subagent{{
			ID:          "sub-1",
			ParentID:    "parent-0",
			SessionID:   "sess-000@sub-1",
			Description: "Initial subagent",
			Type:        "explore",
			Running:     false,
		}}
		out[0].Work = &proto.WorkState{
			Phase:         proto.WorkWorking,
			On:            proto.WaitUser,
			Wait:          "initial",
			InteractionID: "int-0",
			Agent: &proto.WorkAgent{
				MachineID: "box-a",
				SessionID: "sess-a",
				Label:     "agent-a",
			},
			Closeout: &proto.Closeout{Status: proto.CloseoutNotDone},
			TurnAt:   t0,
			ResetsAt: t0.Add(time.Minute),
			WakeAt:   t0.Add(2 * time.Minute),
		}
		out[0].Workflows = []proto.Workflow{{RunID: "wf_1", Running: false}}
		return out
	}
	cloneRich := func(l []proto.Session) []proto.Session {
		out := slices.Clone(l)
		out[0].Subagents = slices.Clone(out[0].Subagents)
		out[0].Workflows = slices.Clone(out[0].Workflows)
		w := *out[0].Work
		a := *w.Agent
		c := *w.Closeout
		w.Agent = &a
		w.Closeout = &c
		out[0].Work = &w
		return out
	}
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
		{"subagent running", func(l []proto.Session) []proto.Session { l[0].Subagents[0].Running = true; return l }},
		{"subagent parent_id", func(l []proto.Session) []proto.Session { l[0].Subagents[0].ParentID = "parent-next"; return l }},
		{"subagent session_id", func(l []proto.Session) []proto.Session { l[0].Subagents[0].SessionID = "sess-000@sub-2"; return l }},
		{"subagent description", func(l []proto.Session) []proto.Session {
			l[0].Subagents[0].Description = "Updated description"
			return l
		}},
		{"subagent type", func(l []proto.Session) []proto.Session { l[0].Subagents[0].Type = "research"; return l }},
		{"work phase", func(l []proto.Session) []proto.Session { l[0].Work.Phase = proto.WorkBlocked; return l }},
		{"work on", func(l []proto.Session) []proto.Session { l[0].Work.On = proto.WaitAgent; return l }},
		{"work deferred", func(l []proto.Session) []proto.Session { l[0].Work.Deferred = true; return l }},
		{"work wait", func(l []proto.Session) []proto.Session { l[0].Work.Wait = "approval"; return l }},
		{"work agent machine", func(l []proto.Session) []proto.Session { l[0].Work.Agent.MachineID = "box-b"; return l }},
		{"work agent session", func(l []proto.Session) []proto.Session { l[0].Work.Agent.SessionID = "sess-b"; return l }},
		{"work agent label", func(l []proto.Session) []proto.Session { l[0].Work.Agent.Label = "agent-b"; return l }},
		{"work interaction_id", func(l []proto.Session) []proto.Session { l[0].Work.InteractionID = "int-1"; return l }},
		{"work closeout status", func(l []proto.Session) []proto.Session { l[0].Work.Closeout.Status = proto.CloseoutDone; return l }},
		{"work turn_at", func(l []proto.Session) []proto.Session { l[0].Work.TurnAt = t0.Add(30 * time.Second); return l }},
		{"work resets_at", func(l []proto.Session) []proto.Session { l[0].Work.ResetsAt = t0.Add(5 * time.Minute); return l }},
		{"work wake_at", func(l []proto.Session) []proto.Session { l[0].Work.WakeAt = t0.Add(6 * time.Minute); return l }},
		{"pending interactions", func(l []proto.Session) []proto.Session { l[0].PendingInteractions = 1; return l }},
		{"blocking background task", func(l []proto.Session) []proto.Session {
			l[0].Background = []proto.BackgroundTask{{ID: "bg-1"}}
			return l
		}},
		{"workflow running", func(l []proto.Session) []proto.Session { l[0].Workflows[0].Running = true; return l }},
		{"children working", func(l []proto.Session) []proto.Session {
			l[0].Hierarchy = &proto.SessionHierarchy{Children: &proto.SessionChildren{Total: 1, Working: 1}}
			return l
		}},
		{"turn_error_resets_at", func(l []proto.Session) []proto.Session {
			ts := t0.Add(5 * time.Minute)
			l[0].TurnErrorResetsAt = &ts
			return l
		}},
		{"start_error", func(l []proto.Session) []proto.Session { l[0].StartError = "launch failed"; return l }},
		{"aliases", func(l []proto.Session) []proto.Session { l[0].SetAliases([]string{"alias-1"}); return l }},
		{"idle updated_at moves", func(l []proto.Session) []proto.Session { l[1].UpdatedAt = t0.Add(10 * time.Minute); return l }},
		{"session removed", func(l []proto.Session) []proto.Session { return l[:len(l)-1] }},
		{"empty list clears digest", func([]proto.Session) []proto.Session { return nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var f SessionChangeFilter
			base := seedRich(syntheticTreeSessions(4, t0))
			if !f.Changed("box-a", base) {
				t.Fatal("initial snapshot must report changed")
			}
			next := tc.mutate(cloneRich(base))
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
