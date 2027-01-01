package updateprogram

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestIndependentTurnAcrossHubChecks(t *testing.T) {
	base := proto.Session{SessionID: "external", SourceKind: proto.SourceRuntime, SourceInstanceID: "observer",
		Status: proto.StatusWorking, State: proto.StateWorking, Capabilities: &proto.SessionCapabilities{IndependentTurn: true}}
	for _, tc := range []struct {
		name   string
		change func(*proto.Session)
		block  bool
	}{
		{"observed", func(*proto.Session) {}, false},
		{"legacy", func(s *proto.Session) { s.Capabilities = nil }, true},
		{"managed", func(s *proto.Session) { s.StartedByPersona = true }, true},
		{"assistant", func(s *proto.Session) { s.Assistant = true }, true},
		{"terminal", func(s *proto.Session) { s.SourceKind = "" }, true},
		{"no instance", func(s *proto.Session) { s.SourceInstanceID = "" }, true},
		{"starting", func(s *proto.Session) { s.Starting = true }, true},
		{"card", func(s *proto.Session) { s.PendingInteractions = 1 }, true},
		{"queued", func(s *proto.Session) { s.Queued = []string{"next"} }, true},
		{"background", func(s *proto.Session) { s.BackgroundWorking = true }, true},
		{"unknown state", func(s *proto.Session) { s.State = "unknown" }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := base
			tc.change(&s)
			rows := []proto.Session{s}
			m := MachineActivity{ID: "box", Info: idleNodeInfo(), Sessions: rows}
			restart := ActivityBusy(BusyFleet{Machines: []MachineActivity{m}})
			for _, ordinary := range []bool{false, true} {
				source := NewIdleSource(&switchProbePeer{}, time.Time{}, "owner", m, nil, true, true, ordinary)
				if (len(restart) > 0) != tc.block || (source.refusal != "") != tc.block {
					t.Fatalf("ordinary=%v restart=%v refusal=%q", ordinary, restart, source.refusal)
				}
			}
			if !proto.BlocksPlannedSwitch(rows[0]) || rows[0].Status != proto.StatusWorking {
				t.Fatal("actual work disappeared outside the Hub switch")
			}
		})
	}
}
