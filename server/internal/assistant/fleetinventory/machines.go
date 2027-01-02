package fleetinventory

import (
	"sync"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
)

// HasRoot checks logical root IDs, which can differ from the machines hosting their segments.
func HasRoot(rows []db.LogicalConversation, machine string) bool {
	for i := range rows {
		if rows[i].MachineID == machine {
			return true
		}
	}
	return false
}

// FoldMachinePresence decides which machines to keep using one logical read, deferred
// until the first machine missing from the physical table. A failed read leaves absence unknown.
func FoldMachinePresence(physicalHas func(string) bool, read func() ([]db.LogicalConversation, error)) func(string) bool {
	load := sync.OnceValues(func() (map[string]struct{}, error) {
		rows, err := read()
		if err != nil {
			return nil, err
		}
		roots := make(map[string]struct{}, len(rows))
		for i := range rows {
			roots[rows[i].MachineID] = struct{}{}
		}
		return roots, nil
	})
	return func(machine string) bool {
		if physicalHas(machine) {
			return true
		}
		roots, err := load()
		_, rooted := roots[machine]
		return err != nil || rooted
	}
}

// ProjectMachines keeps physical machine entries with their own physical online and
// reachability state, and appends removed logical roots whose active segments have a
// physical summary.
func ProjectMachines(out []devices.Summary, rows []db.LogicalConversation, summary func(string) (devices.Summary, bool)) []devices.Summary {
	seen := map[string]bool{}
	for i := range out {
		seen[out[i].ID] = true
	}
	for i := range rows {
		c := &rows[i]
		if seen[c.MachineID] {
			continue
		}
		if active, ok := c.Active(); ok {
			if m, ok := summary(active.MachineID); ok {
				m.ID = c.MachineID
				out = append(out, m)
				seen[c.MachineID] = true
			}
		}
	}
	return out
}

// ResolvePhysicalSummary returns the physical summary for machine with its canonical ID,
// preserving its own physical online and reachability state instead of inheriting liveness
// from a logical conversation's active segment on another host.
func ResolvePhysicalSummary(machine string, canonical func(string) string, summary func(string) (devices.Summary, bool), _ func(string) (string, bool)) (devices.Summary, bool) {
	m, ok := summary(machine)
	if !ok {
		return devices.Summary{}, false
	}
	m.ID = canonical(machine)
	return m, true
}

// ActiveMachine returns the physical machine hosting the first active segment for a logical root.
func ActiveMachine(rows []db.LogicalConversation, machine string) (string, bool) {
	for i := range rows {
		if rows[i].MachineID == machine {
			if active, ok := rows[i].Active(); ok {
				return active.MachineID, true
			}
		}
	}
	return "", false
}

// ProjectedSummary returns the physical summary of the first active segment for a root,
// using the root ID in the returned copy.
func ProjectedSummary(rows []db.LogicalConversation, machine string, summary func(string) (devices.Summary, bool)) (devices.Summary, bool) {
	if active, ok := ActiveMachine(rows, machine); ok {
		m, found := summary(active)
		m.ID = machine
		return m, found
	}
	return devices.Summary{}, false
}

// OnlineTarget finds an online physical host for a logical root on another machine.
func OnlineTarget(rows []db.LogicalConversation, machine string, summary func(string) (devices.Summary, bool)) (string, bool) {
	for i := range rows {
		c := &rows[i]
		if c.MachineID != machine {
			continue
		}
		if active, ok := c.Active(); ok && active.MachineID != machine {
			if target, found := summary(active.MachineID); found && target.Online {
				return active.MachineID, true
			}
		}
	}
	return "", false
}

// EachMachine calls f with the id of every one of computers. Nil computers have none.
func EachMachine(computers Computers, f func(machine string)) {
	if computers == nil {
		return
	}
	for _, computer := range computers.List() {
		f(computer.ID)
	}
}
