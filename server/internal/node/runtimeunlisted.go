package node

import (
	"cmp"
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/stream"
	"github.com/nwverse/persona/server/internal/proto"
)

// A runtime that runs Claude Code's command line itself (Paseo) writes
// transcripts that say "sdk-cli", as a script running `claude -p` does, and the
// offline list leaves those out. While the runtime lists a session its row is
// the session. Once it no longer lists it only the transcript is left, and
// nothing in it says whose it was (#4521). The runtime names those transcripts
// with unlisted_transcripts; the retention rules live in runtimereg.

// setUnlistedLocked replaces the transcripts runtime id names as its own though it
// does not list them, and says whether they changed. Callers hold b.mu.

// leftUnlisted notes that runtime id has no connection any more: what it named stands for runtimereg.UnlistedKeep.
// Callers hold b.mu.

// another connection of the same runtime (it reconnected before the old one was gone)

// namesUnlisted: runtime rt names transcript id as a session of its own that it does not list.
// Callers hold b.mu.

// unlistedTranscripts is every transcript a runtime names as a session of its
// own that it does not list: the connected ones, and for runtimereg.UnlistedKeep those
// that left; nil when none does.

// Runtime worker pools (#23413). A runtime that runs its sessions in a bounded pool of workers (the Antigravity
// companion's shared worker pool, capped by PERSONA_AGY_SHARED_MAX) pushes runtime.pools whenever the pool's limit or
// occupancy changes: {"pools": [{"name", "limit", "busy", "waiting"}]}. The node keeps the last report of each
// connection and sends every pool, with the runtime's launchers, in its metrics sample (proto.MetricSample.RuntimePools),
// so the hub's admission gate can hold a start back while the pool is full instead of letting the runtime refuse it.
// A runtime on the socket is offered the push with the "runtime_pools" hello feature; an older node never sees it, and
// a daemon (a runtime the node dials, daemons.go) is not offered it: its workers run on another computer.
//
// The validate-and-bound rule lives in node/agentexec/runtimereg/pools.go.

// setPools replaces h's pools with its latest report.

// runtimePools is every connected runtime's last pool report, newest connection first per runtime, with the
// launchers whose starts take a slot from each pool.

type runtimeNavigation struct {
	node     *Node
	read     func(any) (json.RawMessage, error)
	serial   int
	gen      uint64
	scopeKey string
	validate func() error
}

func (r runtimeNavigation) nav() runtimeextras.RuntimeNavigation {
	return runtimeextras.NewRuntimeNavigation(
		r.read, r.validate,
		func(sid string, items []proto.Item, allow func() bool) []proto.Item {
			allowed := allow == nil || allow()
			return r.node.echoes.TagIfOwned(cmp.Or(r.scopeKey, sid), r.serial, r.gen, transcriptindex.EchoInRuntime, items, allowed)
		},
		func(sid string, items []proto.Item, allow func() bool) {
			r.node.toolViews.attachWithUsesOwnedIf(cmp.Or(r.scopeKey, sid), r.serial, r.gen, items, false, nil, allow)
		},
		func(sid string, items []proto.Item, allow func() bool) {
			r.node.ttft.annotateOwnedIf(cmp.Or(r.scopeKey, sid), r.serial, r.gen, items, false, allow)
		},
		func(items []proto.Item) { stream.MarkTextLang(items) },
	)
}

func (r runtimeNavigation) InputPreviews(ctx context.Context, p proto.InputPreviewRequest) (proto.InputPreviews, error) {
	return r.nav().InputPreviews(ctx, p)
}

func (r runtimeNavigation) ItemsWindow(ctx context.Context, p proto.ItemsWindowRequest) (proto.ItemsWindow, error) {
	return r.nav().ItemsWindow(ctx, p)
}

func (n *Node) enterRuntimeForeground(h *runtimeowner.Conn) func() {
	var releaseGlobal, releaseLocal func()
	if n != nil {
		releaseGlobal = n.runtimeBackfillGate.EnterForeground()
	}
	if h != nil {
		releaseLocal = h.EnterForeground()
	}
	return func() {
		if releaseLocal != nil {
			releaseLocal()
		}
		if releaseGlobal != nil {
			releaseGlobal()
		}
	}
}

func (n *Node) acquireRuntimeBackfill(ctx context.Context, h *runtimeowner.Conn) (func(), error) {
	if h == nil {
		if n == nil {
			return func() {}, nil
		}
		return n.runtimeBackfillGate.AcquireBackfill(ctx, runtimereg.NodeBackfillLimit)
	}
	var global *runtimereg.ReadGate
	if n != nil {
		global = &n.runtimeBackfillGate
	}
	return h.AcquireBackfill(ctx, global)
}

// A runtime's session listed under an id of its own whose conversation is a
// Claude transcript here went by other ids on this machine: the transcript's
// and the sessions Paseo forked it from. The fork-line cache, reader and alias
// merge rules live in runtimereg; this file keeps the node transcript-path wiring.

func (n *Node) AliasesOf(id, t string, earlier []string, listed func(string) bool) []string {
	var line []string
	if p := n.ownTranscriptPath(t); p != "" && n.runtimes != nil {
		line = n.runtimes.ForkLineCache().Line(p, n.ownTranscriptPath, validID)
	}
	return runtimereg.AliasesOf(id, t, earlier, listed, line)
}
