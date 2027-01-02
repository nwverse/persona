package node

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/stream"
	"github.com/nwverse/persona/server/internal/proto"
)

// The live status-line parser, host eligibility, read bounds and change/retry
// merge state machine live in node/agentexec/claude (statusline.go, liveflow.go).
// This file keeps the watch-pump orchestration and wire push adapters.

// liveEveryNanos is how often a watched, working Claude's status line is read (in whole ticks of the watch pump,
// session_watch.go). It is atomic because a pump goroutine can read it while a test overrides it after a prior test's
// pump is still starting.
var liveEveryNanos atomic.Int64

func init() { liveEveryNanos.Store(int64(time.Second)) }

// liveEvery is the current status-line cadence.
func liveEvery() time.Duration { return time.Duration(liveEveryNanos.Load()) }

// liveTicks is liveEvery in ticks of the watch pump (at least one).
func liveTicks() int { return max(1, int(liveEvery()/watchEvery)) }

// livePort adapts the Node status-line effects to claude.LivePort.
type livePort struct{ n *Node }

func (p livePort) LivePane(id string) string { return p.n.livePane(id) }

func (p livePort) PluginCompactionLive(id string, now time.Time) *proto.SessionLive {
	return p.n.pluginCompactionLive(id, now)
}

func (p livePort) ReadLive(ctx context.Context, pane string) (*proto.SessionLive, bool) {
	return p.n.readLive(ctx, pane)
}

func (p livePort) PushLive(id string, l *proto.SessionLive) { p.n.pushLive(id, l) }

// pumpLive runs one status-line tick for a watch via claude.PumpLive.
func (n *Node) PumpLive(w *stream.Watch[watchCLI]) {
	claude.PumpLive(w.Context(), w.ID(), &w.Local().live, livePort{n})
}

// pluginCompactionLive is what Persona's plugin reported a pane-less outside Claude is compacting, refreshed every
// few seconds so clients keep the line. The pump calls it only when no readable pane exists. A report whose process
// exited, or whose end was lost past peer.PluginCompactionTTL, is no live line.
func (n *Node) pluginCompactionLive(id string, now time.Time) *proto.SessionLive {
	c, ok := n.ccPlugins.Compaction(id)
	if !ok {
		return nil
	}
	if now.Sub(c.Started) >= peer.PluginCompactionTTL || !processAlive(c.Pid, c.ProcStart) {
		n.ccPlugins.EndCompaction(id, c.Pid)
		return nil
	}
	elapsed := claude.CompactionElapsedSeconds(now, c.Started, peer.PluginCompactionEveryS)
	return &proto.SessionLive{
		Verb:     "Compacting conversation",
		ElapsedS: elapsed,
		At:       now.UTC().Format(time.RFC3339),
	}
}

// wakeCompactionLive lets a compaction report update its watched session now, rather than at the next live tick.
func (n *Node) wakeCompactionLive(id string) {
	n.mu.Lock()
	w := n.watchBook.ActiveValue(id)
	n.mu.Unlock()
	if w != nil {
		go n.PumpLive(w)
	}
}

// setLive pushes l as the watch's status line through the tracker's ordering lock.
func (n *Node) setLive(w *stream.Watch[watchCLI], l *proto.SessionLive) {
	w.Local().live.Emit(l, func(emit *proto.SessionLive) { n.pushLive(w.ID(), emit) })
}

// endLive: the watch ended (session.unwatch, or its connection closed). A line that went out ends with null.
func (n *Node) EndLive(w *stream.Watch[watchCLI]) {
	w.Local().live.End(func(frame *proto.SessionLive) { n.pushLive(w.ID(), frame) })
}

func (n *Node) pushLive(id string, l *proto.SessionLive) {
	if n.peer != nil {
		_ = n.peer.Notify("session.live", map[string]any{"session_id": id, "live": l})
	}
}

// livePane is the pane whose status line is read for session id: "" when it is not a working Claude on a screen
// readLive can read (then the line is null).
func (n *Node) livePane(id string) string {
	a, found := n.agent(id)
	if !found || a.Agent != "claude" || a.AgentStatus != proto.StatusWorking || a.PaneID == "" ||
		!claude.IsLiveHost(n.hosts.Ref(a.PaneID).Kind) || n.isAssistantSession(id) {
		return ""
	}
	return a.PaneID
}

// readLive is the status line on pane now: nil when it shows none; ok is false when the screen could not be read (keep
// what was sent; a failing read is not logged, it would be every second).
func (n *Node) readLive(ctx context.Context, pane string) (*proto.SessionLive, bool) {
	rctx, cancel := context.WithTimeout(ctx, claude.LiveReadTimeout)
	defer cancel()
	before := n.books().Picks().BeforeRead(pane)
	text, err := n.readPane(rctx, pane, "visible", claude.LiveLines)
	if err != nil {
		return nil, false
	}
	n.correctMode(pane, before, text)
	l, ok := claude.ParseStatus(text)
	if !ok {
		return nil, true
	}
	l.At = time.Now().UTC().Format(time.RFC3339)
	return &l, true
}
