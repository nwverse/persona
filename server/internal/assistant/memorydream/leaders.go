package memorydream

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
)

// LeadersSwitchKey is the opt-in store setting for feeding direction-leader corrections into memory dreaming.
// It lives in the component's own settings key rather than the root Settings profile, so the root package needs no
// new profile field. Unset or unreadable defaults to off.
const LeadersSwitchKey = "assistant.memory_dreaming_leaders"

// leadersEnabled reads the opt-in switch from the component store. Failing closed (missing key or read error) keeps
// the pass off.
func leadersEnabled(ctx context.Context, store Store) bool {
	if store == nil {
		return false
	}
	var on bool
	ok, err := store.Setting(ctx, LeadersSwitchKey, &on)
	if err != nil || !ok {
		return false
	}
	return on
}

// LeaderTargetsFromSeats maps active supervision seats to dream candidates using the same scope rules the root used
// before the mapping moved into the component: only active direction seats, excluding the main chat, space
// supervisors and outside directions. The seats come from the root's own supervisionstore.Directory, which already
// applies the restricted-origin safety filter at load time, so this does not re-implement that filtering.
func LeaderTargetsFromSeats(seats []supervisionstore.Record, main, assistantMachine string) []DreamLeaderTarget {
	out := make([]DreamLeaderTarget, 0, len(seats))
	for _, seat := range seats {
		if seat.ID == "" || seat.ID == main || !seat.IsDirection() || len(seat.Outside) > 0 {
			continue
		}
		host := seat.MachineID
		if host == "" {
			host = assistantMachine
		}
		out = append(out, DreamLeaderTarget{Machine: host, Session: seat.ID})
	}
	return out
}

// leaderTargets reads active seats through the shared supervised directory and maps them in the component. The
// directory is the same value the root constructs with its restricted-origin closure; no second safety filter is
// written here. Online/cwd are resolved by the caller through Host, which already exposes Device/SpaceCwd.
func leaderTargets(ctx context.Context, dir supervisionstore.Directory, b Binding) []DreamLeaderTarget {
	seats, err := dir.ActiveSupervisors(ctx)
	if err != nil {
		return nil
	}
	return LeaderTargetsFromSeats(seats, b.main, b.machine)
}
