package node

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexrewrite"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codextakeover/codexhandoff"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/stream"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// readErr is the error a read of session id's history (session.items, session.item, session.image,
// session.visualization) answers: no transcript is codeNotFound, which the hub serves as 404 not_found (apierr.Call),
// not a 502 internal error (#9551), with why in data.reason (readReason), which the hub words (#11388). The message
// stays the one the node has always given. Sends, rewinds and the other callers of file keep the plain error: the
// manager takes a not_found send as "the session is gone" and withdraws its card (assistant sessionNotFound), which a
// missing file alone must not do.
func (n *Node) readErr(id string, err error) error {
	var nt stream.Missing
	if !errors.As(err, &nt) {
		return err
	}
	re := &rpc.Error{Code: codeNotFound, Message: nt.Error()}
	if reason := n.readReason(id, nt.ID()); reason != "" {
		re.Data, _ = json.Marshal(map[string]string{"reason": reason})
	}
	return re
}

// readReason is why the node has no transcript of session id to read (missing: the session whose transcript it looked
// for): proto.NotFoundNoTranscript for a session it knows (knownSession), proto.NotFoundUnknownSession for one it has
// no record of. A subagent ("<session>@<agent>") goes by its session. None until the node's records have come from the
// hub on this connection (RecordsLoaded: a session missing from them may still be Persona's), nor for a session an
// Agent runtime runs: registered ownership, a transcript the runtime names, or a runtime assistant conversation. The
// runtime-shaped id test is only a fallback for an unrecorded id: the node's own record can use that shape too (#11470).
func (n *Node) readReason(id, missing string) string {
	if parent, _, ok := subagentlife.SplitID(id); ok && parent == missing {
		id = parent
	}
	session, _, _ := strings.Cut(id, stream.SubagentSep)
	_, _, runtimeOwned := n.runtimes.Belongs(session)
	if id != missing || runtimeOwned || n.runtimeAssistant(session) || n.runtimes.TranscriptOf(id) != "" {
		return ""
	}
	if n.KnownSession(id) || n.StartingSession(id) {
		return proto.NotFoundNoTranscript
	}
	if runtimeowner.SessionID(session) || !n.RecordsLoaded() {
		return ""
	}
	return proto.NotFoundUnknownSession
}

// sessionStopCheck runs only on an explicit native session.info probe. A transcript or retained launch identifies the session.
func (n *Node) sessionStopCheck(ctx context.Context, id string) (devicewire.SessionStopCheck, error) {
	out := devicewire.SessionStopCheck{SessionID: wireids.SessionID(id)}
	if n.state == nil || n.codexPool == nil || n.hosts == nil {
		return out, nil
	}
	var history *proto.Session
	var missing bool
	if !n.execution().ObserveIdle(ctx, id, func(ctx context.Context) bool {
		st, saved := n.state.Get(id)
		path := n.TranscriptPath(id)
		src, registered, opaqueUnregistered, ok := n.codexPool.ResolveStopSource(id, path)
		if !ok {
			return false
		}
		missing = !saved && !registered && path == ""
		if path != "" {
			if codexrewrite.RolloutID(path) == "" || codexhistory.RolloutThreadID(src.Home(), path) != src.Thread() {
				return false
			}
		} else if _, codex := n.codexArgv(st.Launcher()); !missing && (st.StartedAt().IsZero() || !codex) {
			return false
		}
		archived := path != "" && codexPathArchived(src.Home(), path, nil)
		if !n.stopInventoryClear(ctx, id, archived) || n.RefreshHostInventory(ctx, true) != nil || !n.codexStopUnheld(ctx, id, src, opaqueUnregistered) {
			return false
		}
		history = nodekit.StoppedHistory(id, path, st.StopCause(), st.IsSubagent())
		now, ok := n.state.Get(id)
		_, nowRegistered := n.codexPool.Source(id)
		return saved == ok && now.StartedAt().Equal(st.StartedAt()) && now.StopCauseAt() == st.StopCauseAt() &&
			n.stopInventoryClear(ctx, id, archived) && (!opaqueUnregistered || !nowRegistered)
	}) {
		return out, nil
	}
	if missing {
		return out, n.readErr(id, stream.NotFound(id))
	}
	out.ConfirmedStopped, out.History = true, history
	return out, nil
}

// stopBaseClear checks the non-list guards shared by stopInventoryClear and workspace release.
func (n *Node) stopBaseClear(ctx context.Context, id string, allowStartWindow bool) bool {
	if !n.RecordsLoaded() || n.isAssistantSession(id) || n.runtimeAssistant(id) || n.desktopSession(id) ||
		n.switching().UnderWay(id) || n.sessionLaunch.Resumes().Settling(id, time.Now()) || n.startingSessionHoldAfter(id, 0) ||
		n.codexLoaded(id) || !allowStartWindow && n.withinStartWindowAfter(id, 0) ||
		n.sessionLaunch.Branches(&n.mu, n.state).Pending(id) || n.ResolveAlias(id) != id || n.CodexBlocked(id) ||
		n.runtimes.TranscriptOf(id) != "" || n.runtimes.UnlistedTranscripts()[id] || n.resumePending(id) {
		return false
	}
	_, _, known := n.runtimes.Belongs(id)
	return !known && ctx.Err() == nil
}

// Recheck after the slow host, process and app-server reads.
func (n *Node) stopInventoryClear(ctx context.Context, id string, archived bool) bool {
	incomplete := n.listing().Incomplete(nil, false)
	if !n.stopBaseClear(ctx, id, false) || !n.publisher().Ready() || n.sessionScope != nil ||
		incomplete && !archived || n.runtimes.HasPreHelloConn() || n.paneFromMetadata(id) != "" {
		return false
	}
	// Check freshness and positive evidence from the same publication.
	list, at := n.inventory.Probe()
	return (archived || sessionexec.FreshProbeInventory(at, time.Now())) &&
		!sessionexec.InventoryContains(list, id) && ctx.Err() == nil
}

func (n *Node) resumePending(id string) bool {
	if codexhandoff.UnconfirmedResume(id).Pending() {
		return true
	}
	return n.books().Switches().Resumed(id) || n.panes.View().Claimed(id)
}

// knownSession reports whether the node knows session id, including headless, live, registered, and Persona sessions.
func (n *Node) KnownSession(id string) bool {
	if n.isAssistantSession(id) {
		return true
	}
	if _, live := n.agent(id); live {
		return true
	}
	if _, known := n.codexPool.Source(id); known {
		return true
	}
	_, known := n.state.Get(id)
	return known
}

// A missing transcript reads as empty during a live start, a first-message wait,
// a recent failure's display window or the initial start window (#11388, #11450).
func (n *Node) StartingSession(id string) bool {
	return n.startingSessionHoldAfter(id, 0) || n.codexLoaded(id) || n.withinStartWindowAfter(id, 0)
}

// startingSessionHoldAfter excludes the passive initial start window and shared Codex daemon cache.
func (n *Node) startingSessionHoldAfter(id string, stoppedAt int64) bool {
	n.mu.Lock()
	proc := n.processes.Has(id)
	n.mu.Unlock()
	if _, live := n.agent(id); proc || live || n.processes.ExternalStartPending(id) || n.sessionLaunch.Known(id) ||
		n.sessionLaunch.Recent().Within(id, time.Now(), n.startWait(), stoppedAt) {
		return true
	}
	if st, ok := n.state.Get(id); ok && (st.AwaitingFirstMessage() || codexask.IsWaitID(id) && st.Pane() != "") {
		return true
	}
	_, live := n.outsideClaude(id)
	return live
}

func (n *Node) withinStartWindowAfter(id string, stoppedAt int64) bool {
	st, ok := n.state.Get(id)
	return ok && !st.StartedAt().IsZero() && st.StartedAt().UnixNano() >= stoppedAt && time.Since(st.StartedAt()) < n.startWait()
}

// codexLoaded: a ready Codex app-server of this machine has session id's thread loaded (codexOwner), with or without
// a rollout yet.
func (n *Node) codexLoaded(id string) bool {
	if n.codexPool == nil {
		return false
	}
	_, _, err := n.codexPool.Owner(id)
	return err == nil
}

// RecordsLoaded: this connection has the hub's copy of the node's records (stateReady): not while it loads, nor after
// a load that failed and is tried again (reloadState) with none of them. A node outside Serve (a test, a command) has
// them once it is not loading.
func (n *Node) RecordsLoaded() bool {
	if n.state.IsLoading() {
		return false
	}
	if n.stateReady == nil {
		return true
	}
	select {
	case <-n.stateReady:
		return true
	default:
		return false
	}
}
