package book

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type deletedGates map[string]bool

func (g deletedGates) Gate(id string) bool { return g[id] }

func TestPlanRequestGateReadsTheRequestNotThePiece(t *testing.T) {
	for _, tc := range []struct {
		name          string
		piece, root   *Todo
		deleted       deletedGates
		partOf, wants string
	}{
		{"saved edge under a gated request", &Todo{PartOf: "root", After: []string{"a"}}, &Todo{RequireAcceptedAfter: true}, nil, "", "root"},
		{"saved edge under a deleted gated request", &Todo{PartOf: "root", After: []string{"a"}}, nil, deletedGates{"root": true}, "", "root"},
		{"the piece's own flag is not its request's", &Todo{PartOf: "root", After: []string{"a"}, RequireAcceptedAfter: true}, &Todo{}, nil, "", ""},
		{"a move out of the gated request keeps its gate", &Todo{PartOf: "root", After: []string{"a"}}, &Todo{RequireAcceptedAfter: true}, nil, "other", "root"},
		{"no edge", &Todo{PartOf: "root"}, &Todo{RequireAcceptedAfter: true}, nil, "", ""},
	} {
		rows := map[string]*Todo{"piece": tc.piece, "root": tc.root, "other": {}}
		if tc.root == nil {
			delete(rows, "root")
		}
		if got := PlanRequestGate(rows, tc.deleted, "piece", "", tc.partOf, nil); got != tc.wants {
			t.Errorf("%s: gate %q, want %q", tc.name, got, tc.wants)
		}
	}
}

func TestStoppedHoldersCountsAnArchivedSession(t *testing.T) {
	rows := map[string]*Todo{"t": {ID: "t", Agents: []TodoAgent{{MachineID: "box", SessionID: "s1", Cwd: "/work"}}}}
	row := proto.Session{SessionID: "s1", Status: proto.StatusIdle}
	if got := StoppedHolders(rows, "box", []proto.Session{row}); len(got) != 0 {
		t.Fatalf("a live session let go of its folder: %+v", got)
	}
	row.Archived = true
	if got := StoppedHolders(rows, "box", []proto.Session{row}); len(got) != 1 || got[0].Cwd != "/work" {
		t.Fatalf("an archived session still holds its folder: %+v", got)
	}
}

func TestOpenTodoLikeMatchesTheDueTime(t *testing.T) {
	at := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	later := at.Add(time.Hour)
	rows := map[string]*Todo{"t": {ID: "t", Title: "Pay rent", DueAt: &at}}
	for due, want := range map[*time.Time]bool{nil: false, &at: true, &later: false} {
		if _, ok := OpenTodoLike(rows, "Pay rent", "", "", "", due); ok != want {
			t.Errorf("due %v: found %v, want %v", due, ok, want)
		}
	}
}
