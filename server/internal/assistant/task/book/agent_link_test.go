package book

import (
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestRecordAgentLinkRetainsRound(t *testing.T) {
	now := time.Now().UTC()
	task := Todo{Agents: []TodoAgent{{MachineID: "box", SessionID: "worker", LinkedAt: now, Title: "name"}}}
	refreshAt := now.Add(time.Minute)
	before := task.RecordAgentLink(TodoAgent{MachineID: "box", SessionID: "worker", LinkedAt: refreshAt})
	if !before.Equal(now) || len(task.Agents) != 1 || task.Agents[0].Title != "name" ||
		!task.Agents[0].LinkedAt.Equal(now) || !task.Agents[0].ResumeInvalidatedAt.Equal(refreshAt) {
		t.Fatalf("refresh overwrote continuing link or missed ResumeInvalidatedAt: %+v", task.Agents)
	}
	// Relinking after release must advance LinkedAt to the new binding generation.
	relAt := now.Add(2 * time.Minute)
	relinkAt := now.Add(3 * time.Minute)
	task.Agents[0].ReleasedAt = &relAt
	if got := task.RecordAgentLink(TodoAgent{MachineID: "box", SessionID: "worker", LinkedAt: relinkAt}); !got.IsZero() || !task.Agents[0].LinkedAt.Equal(relinkAt) || task.Agents[0].ReleasedAt != nil {
		t.Fatalf("relink after release did not advance LinkedAt: prior=%v agent=%+v", got, task.Agents[0])
	}
}

func TestReleaseSessionRevision(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		active := rapid.Bool().Draw(rt, "another worker")
		local := rapid.Bool().Draw(rt, "local")
		waiting := rapid.Bool().Draw(rt, "waiting")
		task := Todo{StateRevision: 7, Agents: []TodoAgent{{MachineID: "box", SessionID: "a"}}}
		if active {
			task.Agents = append(task.Agents, TodoAgent{MachineID: "box", SessionID: "b"})
		}
		if waiting {
			task.Supervision = &Supervision{State: ReviewNeedsUser}
		}
		want := int64(7)
		if local && !active && !waiting {
			want++
		}
		now := time.Now()
		if !task.ReleaseSession("box", "a", now, now, local) || task.ReleaseSession("box", "a", now, now, local) {
			rt.Fatal("release must be idempotent")
		}
		ApplyLinkRevisions(map[string]*Todo{"work": &task}, map[string]int64{"work": 6})
		if task.StateRevision != want {
			rt.Fatalf("revision=%d want %d", task.StateRevision, want)
		}
	})
}
