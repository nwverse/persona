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

type sessionListSnapshotter interface {
	SessionsSnapshot(string) ([]proto.Session, bool, bool)
	AppendSessionsSnapshot([]proto.Session, string) ([]proto.Session, bool, bool)
}

type currentConnectionListState interface {
	CurrentConnectionListed(string) bool
}

type completeSessionListState interface {
	CurrentConnectionListComplete(string) bool
}

// CurrentConnectionFresh reports whether machine has a live node connection that has
// listed sessions outside any reconnect/warm/reload grace window.
func CurrentConnectionFresh(devs SessionListSource, machine string) bool {
	if devs == nil || machine == "" {
		return true
	}
	if live, ok := devs.(currentConnectionListState); ok {
		return live.CurrentConnectionListed(machine)
	}
	sum, ok := devs.Summary(machine)
	if !ok || !sum.Reachable {
		return false
	}
	shown, hasShown := devs.Shown(machine)
	return !hasShown || (shown.Listed && shown.Until.IsZero())
}

// SnapshotDeviceSessions reads machine's sessions and whether that exact snapshot is complete
// enough to prune absent state marks. When devs implements atomic snapshotting, both values
// come from one lock acquisition; when machine is absent (removed), complete is true so
// callers can prune marks for deleted sessions.
func SnapshotDeviceSessions(devs SessionListSource, dst []proto.Session, machine string) ([]proto.Session, bool, bool) {
	if snap, ok := devs.(sessionListSnapshotter); ok {
		var list []proto.Session
		var found, complete bool
		if dst == nil {
			list, found, complete = snap.SessionsSnapshot(machine)
		} else {
			list, found, complete = snap.AppendSessionsSnapshot(dst, machine)
		}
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
	if check, ok := devs.(completeSessionListState); ok {
		return list, true, check.CurrentConnectionListComplete(machine)
	}
	return list, true, CurrentConnectionFresh(devs, machine)
}
