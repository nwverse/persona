package fleetinventory

import (
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// SessionListSource is the minimal device registry surface needed to read a machine's
// physical session list and its connection freshness.
type SessionListSource interface {
	Summary(string) (devices.Summary, bool)
	Shown(string) (devices.Shown, bool)
	Sessions(string) ([]proto.Session, bool)
	AppendSessions([]proto.Session, string) ([]proto.Session, bool)
}

// AtomicSessionSnapshotter is an opt-in interface for test doubles that return a session
// list and its completeness under one lock. Production *devices.Devices is dispatched by
// concrete type so test wrappers embedding *devices.Devices never inherit its methods.
type AtomicSessionSnapshotter interface {
	AtomicSessionsSnapshot([]proto.Session, string) ([]proto.Session, bool, bool)
}

// AtomicSessionStateSnapshotter is an opt-in interface for test doubles that return a session
// list, whether the current live connection has supplied a snapshot, and whether that exact
// snapshot is complete under one lock.
type AtomicSessionStateSnapshotter interface {
	AtomicSessionsSnapshotState([]proto.Session, string) ([]proto.Session, bool, bool, bool)
}

// VersionedSessionSource is an opt-in interface for test doubles that expose a
// monotonic fleet-wide version counter advanced whenever any machine's session list
// or connection completeness state changes. Production *devices.Devices is dispatched
// by concrete type so wrappers embedding *devices.Devices never inherit its version.
type VersionedSessionSource interface {
	AtomicFleetSessionsVersion() uint64
}

// FleetSessionsVersion returns the monotonic fleet session version when devs tracks
// one (such as production *devices.Devices), or 0 when version tracking is unavailable.
func FleetSessionsVersion(devs SessionListSource) uint64 {
	if real, ok := devs.(*devices.Devices); ok {
		return real.FleetSessionsVersion()
	}
	if v, ok := devs.(VersionedSessionSource); ok {
		return v.AtomicFleetSessionsVersion()
	}
	return 0
}

// MachineSessionsVersion follows the same explicit opt-in as FleetSessionsVersion.
// Fleet-only sources still invalidate conservatively on any change.
func MachineSessionsVersion(devs SessionListSource, machine string) uint64 {
	if real, ok := devs.(*devices.Devices); ok {
		return real.MachineSessionsVersion(machine)
	}
	if v, ok := devs.(interface{ AtomicMachineSessionsVersion(string) uint64 }); ok {
		return v.AtomicMachineSessionsVersion(machine)
	}
	return FleetSessionsVersion(devs)
}

// DeviceSessionsComplete reports whether machine exists in devs and its current
// session list snapshot is complete enough to prune absent state marks, without
// cloning machine's session slice when devs is a concrete *devices.Devices.
func DeviceSessionsComplete(devs SessionListSource, machine string) (found, ready bool) {
	if real, ok := devs.(*devices.Devices); ok {
		found, _, complete := real.CurrentConnectionState(machine)
		return found, !found || complete
	}
	if snap, ok := devs.(AtomicSessionSnapshotter); ok {
		_, found, complete := snap.AtomicSessionsSnapshot(nil, machine)
		return found, !found || complete
	}
	_, found = devs.Sessions(machine)
	if !found {
		return false, true
	}
	return true, CurrentConnectionFresh(devs, machine)
}

// DeviceSessionsState reports whether machine exists in devs, whether its current live
// connection has supplied a snapshot, and whether that snapshot is complete, without
// cloning machine's session slice when devs is a concrete *devices.Devices.
func DeviceSessionsState(devs SessionListSource, machine string) (found, listed, ready bool) {
	if real, ok := devs.(*devices.Devices); ok {
		found, listed, complete := real.CurrentConnectionState(machine)
		return found, !found || listed, !found || complete
	}
	_, found, listed, ready = SnapshotDeviceSessionsState(devs, nil, machine)
	return found, listed, ready
}

// CurrentConnectionFresh reports whether machine has a live node connection that has
// listed sessions outside any reconnect/warm/reload grace window.
func CurrentConnectionFresh(devs SessionListSource, machine string) bool {
	if devs == nil || machine == "" {
		return true
	}
	if real, ok := devs.(*devices.Devices); ok {
		return real.CurrentConnectionListed(machine)
	}
	sum, ok := devs.Summary(machine)
	if !ok || !sum.Reachable {
		return false
	}
	shown, hasShown := devs.Shown(machine)
	return !hasShown || (shown.Listed && shown.Until.IsZero())
}

// SnapshotDeviceSessions reads machine's sessions and whether that exact snapshot is complete
// enough to prune absent state marks. Production *devices.Devices is dispatched by exact type
// so both values come from one lock acquisition without letting embedding wrappers bypass
// overridden Sessions methods; when machine is absent (removed), complete is true so callers
// can prune marks for deleted sessions.
func SnapshotDeviceSessions(devs SessionListSource, dst []proto.Session, machine string) ([]proto.Session, bool, bool) {
	if real, ok := devs.(*devices.Devices); ok {
		var list []proto.Session
		var found, complete bool
		if dst == nil {
			list, found, complete = real.SessionsSnapshot(machine)
		} else {
			list, found, complete = real.AppendSessionsSnapshot(dst, machine)
		}
		return list, found, !found || complete
	}
	if snap, ok := devs.(AtomicSessionSnapshotter); ok {
		list, found, complete := snap.AtomicSessionsSnapshot(dst, machine)
		return list, found, !found || complete
	}
	var list []proto.Session
	var found bool
	if dst == nil {
		list, found = devs.Sessions(machine)
	} else {
		list, found = devs.AppendSessions(dst, machine)
	}
	if !found {
		return list, false, true
	}
	return list, true, CurrentConnectionFresh(devs, machine)
}

// SnapshotDeviceSessionsState reads machine's sessions together with whether the current live
// connection has supplied a snapshot (listed) and whether that exact snapshot is complete enough
// to prune absent state marks (complete).
func SnapshotDeviceSessionsState(devs SessionListSource, dst []proto.Session, machine string) ([]proto.Session, bool, bool, bool) {
	if real, ok := devs.(*devices.Devices); ok {
		list, found, listed, complete := real.AppendSessionsSnapshotState(dst, machine)
		return list, found, !found || listed, !found || complete
	}
	if snap, ok := devs.(AtomicSessionStateSnapshotter); ok {
		list, found, listed, complete := snap.AtomicSessionsSnapshotState(dst, machine)
		return list, found, !found || listed, !found || complete
	}
	list, found, complete := SnapshotDeviceSessions(devs, dst, machine)
	if !found {
		return list, false, true, true
	}
	if complete {
		return list, true, true, true
	}
	return list, true, CurrentConnectionFresh(devs, machine), false
}
