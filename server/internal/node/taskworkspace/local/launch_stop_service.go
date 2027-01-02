package local

import (
	"context"
	"os"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// WithLaunchEvidence binds the read-only evidence sources used by launch-stop
// verification and the wire reason the root stop writer stores.
func (n *Service) WithLaunchEvidence(runtime RuntimeLaunchSource, records LaunchRecordSource, codex CodexStopSource, reason string) *Service {
	if n != nil {
		n.launch = &launchPorts{reason: reason, runtime: runtime, records: records, codex: codex}
	}
	return n
}

// LaunchStopped decides whether a workspace launch is positively stopped and
// safe to clear. Live holders, active app-server turns and ambiguous ownership
// fail closed. The root only supplies runtime, record and Codex evidence.
func (n *Service) LaunchStopped(ctx context.Context, root, id string, confirmedStarted, releasingTask bool) bool {
	if n.launch == nil || n.launch.runtime == nil || n.launch.records == nil || n.sessions == nil {
		return false
	}
	rt, known, runtimeID := n.launch.runtime.Route(id)
	if !known && !runtimeID {
		return n.terminalLaunchStopped(ctx, root, id, confirmedStarted, releasingTask)
	}
	if err := n.launch.records.RefreshForLaunch(ctx); err != nil {
		return false
	}
	if n.launch.runtime.AgentLive(id) || n.launch.runtime.Held(id) {
		return false
	}
	if known {
		return n.runtimeLaunchStopped(ctx, root, rt, id, confirmedStarted)
	}
	return n.unregisteredRuntimeLaunchStopped(ctx, root, id, confirmedStarted)
}

func (n *Service) confirmRuntimeStopped(ctx context.Context, rt RuntimeSession, id string, stale *proto.Session) bool {
	if rt == nil {
		return false
	}
	closed, notFound, sameOwner, listed, row, held, err := rt.ConfirmClosed(ctx, id)
	if stale != nil {
		// A cached list can outlive session.close across a reconnect. Only an
		// explicit close from the same owner can override an unchanged idle row.
		return RuntimeConfirmMatchesStale(err, closed, sameOwner, listed, row, *stale, held)
	}
	return !listed && (notFound || err == nil && closed)
}

func (n *Service) runtimeLaunchStopped(ctx context.Context, root string, rt RuntimeSession, id string, confirmedStarted bool) bool {
	if rt == nil {
		return false
	}
	row, rowOK, listed, closed, cause, hasCause := rt.StopFacts(id)
	return EvaluateRuntimeLaunchStopped(ctx, root, confirmedStarted, n.launch.reason,
		func() (proto.Session, bool) { return row, rowOK }, func() bool { return listed },
		func() bool { return closed }, func() (proto.StopCause, bool) { return cause, hasCause },
		func() bool { return n.launch.records.StateStamp(id).Stopped() },
		func(ctx context.Context, stale *proto.Session) bool {
			return n.confirmRuntimeStopped(ctx, rt, id, stale)
		},
		func() bool { return n.launch.runtime.Held(id) })
}

func (n *Service) unregisteredRuntimeLaunchStopped(ctx context.Context, root, id string, confirmedStarted bool) bool {
	starting := n.launch.runtime.CompanionStarting(id)
	pending := n.launch.runtime.PendingByPrefix(id)
	conns := n.launch.runtime.OwnersByPrefix(id)
	return EvaluateUnregisteredRuntimeLaunchStopped(ctx, confirmedStarted, starting, pending,
		n.launch.records.StateStamp(id).Stopped(), len(conns),
		func(i int) bool {
			if conns[i] == nil {
				return false
			}
			_, ok, _, _, _, _ := conns[i].StopFacts(id)
			return ok
		},
		func(ctx context.Context, i int) bool {
			return n.runtimeLaunchStopped(ctx, root, conns[i], id, confirmedStarted)
		},
		func(ctx context.Context, i int) bool {
			return n.confirmRuntimeStopped(ctx, conns[i], id, nil)
		},
		func() bool { return n.launch.runtime.Held(id) })
}

func (n *Service) terminalLaunchStopped(ctx context.Context, root, id string, confirmedStarted, releasingTask bool) bool {
	p := n.launch
	if p == nil || p.records == nil || p.codex == nil || n.sessions == nil {
		return false
	}
	return EvaluateTerminalLaunchStopped(ctx, NewTerminalStopProbe(
		root, id, confirmedStarted, releasingTask, p.reason,
		p.records.RefreshForLaunch, func() bool { return p.records.SwitchingUnderWay(id) },
		func() LaunchStateStamp { return p.records.StateStamp(id) },
		func(at int64) bool { return p.records.StartingHoldAfter(id, at) },
		func(at int64) bool { return p.records.WithinStartWindow(id, at) },
		func() bool { return p.codex.CodexLoaded(id) }, func() bool { return p.codex.AppServerActive(id) },
		func(ctx context.Context, at int64) bool {
			return p.codex.StopProof(ctx, id, true, at, false)
		},
		func(ctx context.Context) []proto.Session { return n.sessions.Sessions(ctx, false) },
		func(ctx context.Context, inWindow bool) bool {
			return p.codex.StopProof(ctx, id, false, 0, inWindow)
		},
		func() bool {
			if !confirmedStarted {
				return false
			}
			recordsLoaded, starting, transcript, desktop := p.records.UnlistedSession(id)
			return recordsLoaded && !starting && transcript == "" && !desktop
		},
		func() (string, error) { return p.records.SessionFileCwd(id) },
		func() (bool, string, bool) { return p.codex.UnlistedCodex(id) },
		func(err error) string { return p.records.NotFoundReason(id, err) },
	))
}

// WorkspaceTerminalIn reports whether any terminal pane's working directory is
// root or inside it. Pane directories are observations owned by the panes owner.
func (n *Service) WorkspaceTerminalIn(root string) bool {
	return AnyPathInside(n.sessions.WorkspacePaneCwds(), root)
}

// CheckoutOwner formats the session or agent that owns a checkout directory.
func (n *Service) CheckoutOwner(at string) string {
	id, name := n.sessions.WorkspaceAgent(at)
	if name != "" {
		return name + " (" + id + ")"
	}
	return id
}

// BackendOrcaStart reports whether an Orca backend workspace index exists for
// the session pane. The index path is owned by this service's session helper.
func (n *Service) BackendOrcaStart(id, pane string) bool {
	if host.ParsePane(pane).Kind != host.Orca {
		return false
	}
	index, err := n.BackendSessionIndex(id)
	if err != nil {
		return false
	}
	info, err := os.Lstat(index)
	return err == nil && info.Mode().IsRegular()
}
