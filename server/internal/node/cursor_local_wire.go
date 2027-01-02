package node

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
	"github.com/nwverse/persona/server/internal/transcript"
)

// cursorHookSettings gathers the current launcher inventory; Cursor owns the enabled/opt-out/install decisions.
func (n *Node) cursorHookSettings() cursor.HooksSettings {
	return cursor.NewHooksSettings(n.home, n.dir, n.bin, n.sessionScope != nil, &n.managed, stableAgyHookBinIn)
}

// cursorInboxPolicy is the home-scoped Inbox proof Cursor's ACP adapter had through its former package callbacks.
// home is the bridge/evaluator home, exactly as before; the policy carries no launcher inventory or runtime registry.
type cursorInboxPolicy struct{}

func (cursorInboxPolicy) PathAllowed(home, arg, baseCwd string, recursive bool) bool {
	return (&Node{home: home}).inboxReadOnlyPathAllowed(arg, baseCwd, recursive)
}
func (cursorInboxPolicy) LocalBashAllowed(home, command, cwd, launchCwd string) bool {
	return (&Node{home: home}).inboxLocalReadOnlyBash(command, cwd, launchCwd, proto.AssistantLark{}, larkgate.LarkVerdict{})
}
func (cursorInboxPolicy) LocalCommandAllowed(home, name string, args []string, cwd string, piped bool) bool {
	return (&Node{home: home}).inboxReadOnlyLocalCommand(name, args, cwd, piped)
}

func (n *Node) setCursorHistory(on bool) (waitHooks func()) {
	waitHooks = func() {}
	if !n.cursor.SetHistoryEnabled(on) {
		return waitHooks
	}
	if on {
		waitHooks = n.cursor.EnsureHooksAsync(n.cursorHookSettings(), n.logf)
	}
	n.notifySessionsSoon()
	return waitHooks
}

func (n *Node) cursorSnapshot(id string) (*cursor.Snapshot, error) {
	botmux, _ := n.botmux().SessionID(id)
	return n.cursor.Snapshot(n.home, id, botmux)
}

func (source cursorCLI) CursorHistory(q historywire.Query, ownedOnly bool, runtimeIDs map[string]bool) []sessionhistory.Item[historywire.Row] {
	n := source.n
	chats := n.cursor.HistoryChats(n.home, q.In, ownedOnly, runtimeIDs, n.listPolicy.KeepSnapshot(), n.sessionScopeAllows, n.restBlocked)
	var out []sessionhistory.Item[historywire.Row]
	for _, ch := range chats {
		var r historywire.Row
		r.Session = cursor.Row(ch)
		r.Source = sessionexec.HistorySourceCursor
		r.ActiveAt = ch.Modified
		out = append(out, n.publisher().HistoryItem(r))
	}
	return sessionhistory.Sorted(out)
}

func (n *Node) cursorStored(method, id string) bool {
	return n.cursor.Stored(n.home, method, id, func() bool {
		_, live := n.agent(id)
		return live
	})
}

func (n *Node) publishCursorItems(id string, items []proto.Item, fromSeq, toSeq int, history string, reset bool) {
	if n.peer == nil {
		return
	}
	if reset {
		_ = n.peer.NotifyBulk(context.Background(), "session.items",
			withSpan(map[string]any{"session_id": id, "items": items}, transcript.Span{History: history, From: toSeq, To: toSeq}, true))
		return
	}
	_ = n.peer.NotifyBulk(context.Background(), "session.items",
		withSpan(map[string]any{"session_id": id, "items": nodekit.NonNilItems(items)}, transcript.Span{History: history, From: fromSeq, To: toSeq}, true))
}

func (n *Node) cursorUserInputs(ctx context.Context, id string, before int, metaOnly, highlights, includeEvents bool,
	pending, starred []string, read func(any) (json.RawMessage, error)) (proto.UserInputIndex, error) {
	return n.collectRuntimeUserInputsCoalesced(ctx, nil, 0, false, id, id, before, metaOnly, highlights, highlights && includeEvents, pending, starred, func(_ context.Context, req any) (json.RawMessage, error) { return read(req) }, nil)
}

func (n *Node) cursorNavigate(ctx context.Context, method string, params json.RawMessage, read func(any) (json.RawMessage, error)) (any, error) {
	return serveSessionNavigation(ctx, runtimeNavigation{node: n, read: read}, method, params)
}

func (n *Node) cursorOfflineCalls(ctx context.Context, method, id string, params json.RawMessage) (any, error) {
	snap := func() (*cursor.Snapshot, error) { return n.cursorSnapshot(id) }
	info := func() (any, error) { return n.cursor.InfoLookup(n.home, id) }
	if res, err, handled := n.cursor.ReadCalls(ctx, method, id, params, snap, info, true, n.cursorUserInputs, n.cursorNavigate, n.publishCursorItems); handled {
		return res, err
	}
	return nil, errRuntimeUnsupported(cursor.Label, "这个操作（只读）")
}

func (n *Node) cursorHookKind(req sockRequest) map[string]any {
	pane, ok, changed := n.cursor.ApplyHook(req.Input, req.Pane, n.home, n.cursorPreCompactPath(), n.activeCursorACPBridge(),
		time.Now(), n.ownPane)
	if !ok {
		return map[string]any{"ok": false}
	}
	if changed {
		if sig, ok := n.watcherSignal(host.ParsePane(pane).Kind); ok {
			sig.Poke(false)
		}
		n.notifySessionsSoon()
	}
	return map[string]any{"ok": true}
}

func (n *Node) cursorRecord(id string) (cursor.LaunchRecord, bool) {
	if n.state == nil {
		return nil, false
	}
	return n.state.Get(id)
}

func (n *Node) cursorPaneCall(ctx context.Context, method, id string, a host.Agent, params json.RawMessage) (any, error, bool) {
	snap := func() (*cursor.Snapshot, error) {
		cur, ok := n.agent(id)
		if !ok {
			cur = a
		}
		return n.cursor.PaneSnapshot(n.home, id, cur, n.cursorRecord)
	}
	info := func() (any, error) {
		native, path, _ := n.cursor.PaneLink(n.home, id, a, n.cursorRecord)
		res := map[string]any{"session_id": id, "agent": cursorAgent, "cwd": a.Cwd, "transcript_path": path,
			"context_tokens": 0, "output_tokens": 0, "compactions": 0, "turns": 0, "usage_unknown": true}
		if native != "" {
			res["native_session_id"] = native
		}
		return res, nil
	}
	if _, err := snap(); err != nil && method == "session.items" {
		var p cursor.ItemsParams
		_ = json.Unmarshal(params, &p)
		notice := i18n.T(i18n.From(ctx), "node-cursor.pane_unlinked")
		items := cursor.UnlinkedPaneItems(cursorAgent, notice, time.Now(), p.UserInputs)
		return map[string]any{"items": items, "has_more": false, "history": cursor.UnlinkedPaneHistory(cursorAgent, id), "to_seq": 1}, nil, true
	}
	return n.cursor.ReadCalls(ctx, method, id, params, snap, info, false, n.cursorUserInputs, n.cursorNavigate, n.publishCursorItems)
}

func (c cursorCLI) status(id string, a host.Agent, now time.Time, _ *listRound) string {
	n := c.n
	return n.cursor.PaneStatus(n.home, a, n.workSent.Status(a, now), now, func() string {
		if _, path, ok := n.cursor.PaneLink(n.home, id, a, n.cursorRecord); ok {
			return path
		}
		return ""
	})
}

func (n *Node) cursorApprovalCards(ctx context.Context) []proto.Interaction {
	v := n.panes.View()
	agents := v.Agents()
	now := time.Now()
	return n.cursor.ApprovalCards(ctx, agents, func(id string, a host.Agent) bool {
		return n.liveStatusIn(id, a, now, nil) == proto.StatusBlocked
	}, func(ctx context.Context, pane string) (string, error) {
		return n.readPane(ctx, pane, "visible", 60)
	})
}

func (n *Node) cursorAnswer(ctx context.Context, session, id string, createdAt time.Time, r proto.Resolution) error {
	err := n.cursor.Answer(ctx, session, id, createdAt, r, func() (host.Agent, bool) { return n.agent(session) },
		func(ctx context.Context, pane string) (string, error) {
			return n.readPane(ctx, pane, "visible", 60)
		}, n.execution().Writes(), n.paneIO(), &n.workSent,
		func(session, id string) { n.questionBook.Hold(session, id) },
		func(session, id string) { n.questionBook.Dismiss(session, id) })
	if err == nil {
		n.notifySessionsSoon()
	}
	return err
}

// cursorCLI is Cursor's CLI, whose panes Herdr drives.
type cursorCLI struct{ plainCLI }

func (cursorCLI) live(r *listedPane) liveRow { return cursorPaneRow{r} }

type cursorPaneRow struct{ *listedPane }

func (r cursorPaneRow) merge() {
	r.drivenByHost()
	r.covers = r.n.cursor.DecoratePane(&r.s, r.id, r.a, r.n.home, r.n.cursorRecord)
}

// linkedCursorPanes is, by the id Cursor's history lists a conversation under, the pane row running it.
func (p *listedPanes) LinkedCursorPanes() map[string]string {
	rows := p.rows
	linked := map[string]string{}
	for _, r := range rows {
		if _, ok := r.steps.(cursorPaneRow); ok && r.covers != "" {
			linked[r.covers] = r.id
		}
	}
	return linked
}
