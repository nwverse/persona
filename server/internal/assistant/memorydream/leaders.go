package memorydream

import (
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
)

// LeaderMachineInfo resolves a host machine's reachability and the assistant working directory used as the dream
// sink. The root supplies it from its device/space lookup so the component stays free of Service/node wiring.
type LeaderMachineInfo func(machine string) (online bool, cwd string)

// LeaderTargetsFromSeats maps active supervision seats to dream candidates. The root resolves seats through the
// supervised directory (never by reading the frozen cfg.Leaders reference); this component owns the scope rules.
// Space supervisors, outside directions and the main chat are excluded. The same-machine/online/busy/cap selection
// is applied afterward by selectDreamLeaders.
func LeaderTargetsFromSeats(seats []supervisionstore.Record, main, assistantMachine string, info LeaderMachineInfo) []DreamLeaderTarget {
	out := make([]DreamLeaderTarget, 0, len(seats))
	for _, seat := range seats {
		if seat.ID == "" || seat.ID == main || !seat.IsDirection() || len(seat.Outside) > 0 {
			continue
		}
		host := seat.MachineID
		if host == "" {
			host = assistantMachine
		}
		online, cwd := false, ""
		if info != nil {
			online, cwd = info(host)
		}
		out = append(out, DreamLeaderTarget{Machine: host, Session: seat.ID, Cwd: cwd, Online: online})
	}
	return out
}
