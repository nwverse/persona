package node

import (
	"context"
	"encoding/json"
	"iter"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart/codexterminal"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/proto"
)

// newRecords is a store of session records that takes a waiting Codex and a Cursor pane found by the node for no start
// of Persona's.
func newRecords() *record.Store {
	return record.New(codexask.IsWaitID, func(id string) bool { return codexask.IsWaitID(id) || cursor.EIsCursorSessionID(id) })
}

// recentCodexThreads are the recent rollouts of the Codex homes pane may write to. A rollout is read, and its public id
// registered, only when a rule asks.
func (n *Node) RecentThreads(pane string) iter.Seq[codexask.LazyThread] {
	return func(yield func(codexask.LazyThread) bool) {
		scanBy := time.Now().Add(n.CodexHomeListBudget())
		for _, home := range n.codexRolloutHomes(pane) {
			for _, r := range n.firstMessageRollouts(home, scanBy) {
				if !yield(codexask.NewLazyThread(r.Cwd, r.Mtime, r.Sub,
					func() (time.Time, string) { return codexterminal.ThreadStart(r.Path) },
					func() string { return n.codexPool.PublicID(home, r.ID) })) {
					return
				}
			}
		}
	}
}

// sendFirstCodexCall is session.send to a waiting row: the first message, once per client_msg_id, answered with the
// session of the thread it began ("session", left out when it could not be told apart). The apps' echo of the
// message is the thread's: its first line carries the client_msg_id as a message to the thread would (echo.go).
func (n *Node) sendFirstCodexCall(ctx context.Context, w *panes.Wait, params json.RawMessage, text string, images []proto.Image) (any, error) {
	var opts inputwire.SendOptions
	_ = json.Unmarshal(params, &opts)
	var meta struct {
		Source *proto.MessageSource `json:"message_source"`
	}
	_ = json.Unmarshal(params, &meta)
	var s *proto.Session
	sent := time.Now()
	err := n.execution().Deliveries().Once(string(opts.ClientMsgID), func() error {
		var err error
		s, err = n.deliverFirst(ctx, w, firstMessage{n, opts, meta.Source}, text, images)
		return err
	})
	if err != nil {
		return nil, err
	}
	out := map[string]any{"ok": true}
	if s != nil && s.SessionID != w.ID() {
		out["session"] = s
		if string(opts.ClientMsgID) != "" && n.echoes.Expect(transcriptindex.EchoRecord{SessionID: s.SessionID, ClientMsgID: string(opts.ClientMsgID), Text: text, Source: meta.Source, SentAt: sent}) {
			if cur, ok := n.echoes.Record(s.SessionID, string(opts.ClientMsgID)); ok {
				n.messages().Notify(cur)
			}
		}
	}
	return out, nil
}

func (n *Node) waitDriver() codexterminal.WaitDriver {
	return codexterminal.WaitDriver{
		Composer:    n.composer(),
		Home:        n.home,
		DefaultHome: n.codexHome(),
		Peer:        n.peer,
		State:       n.state,
		Panes:       &n.panes,
		Exec:        n.execution(),
		Pool:        n.codexPool,
		Scan:        &n.waitScan,
		WaitGrants:  readonlyreport.NewWaitGrants(&n.reportGrants, n.serveCtx),
		Files:       n,
		Binding:     n,
		Rows:        terminalPaneHost{n},
	}
}

// paneOf is the pane bound to session id, "" for none. The pane book owns the
// deterministic lookup (it prefers a scan's rename first, otherwise the lowest pane).
func (n *Node) paneOf(id string) string {
	return n.panes.View().PaneOf(id, "")
}

func (n *Node) RealPath(path string) string { return realPath(path) }
func (n *Node) PromoteWaiting(w *panes.Wait, thread string) bool {
	state := n.state
	var attached bool
	if state == nil {
		n.mu.Lock()
		grants := readonlyreport.NewWaitGrants(&n.reportGrants, n.serveCtx) // the look outlasts its connection by a round
		attached = n.panes.Promote(grants, w, thread, time.Now())
		n.mu.Unlock()
	} else {
		attached = state.PromoteWait(w, thread, func(promote func(*panes.PaneBook, panes.GrantStore, time.Time)) {
			n.mu.Lock()
			defer n.mu.Unlock()
			grants := readonlyreport.NewWaitGrants(&n.reportGrants, n.serveCtx)
			promote(&n.panes, grants, time.Now())
		})
	}

	return attached
}

func (n *Node) TerminalOwner(thread string) string {
	n.mu.Lock()
	v := n.panes.View()
	mark := n.terminals.Owner(n.state, v, v.Agent(thread))
	n.mu.Unlock()

	return mark
}

func (n *Node) MarkWaitingTab(ctx context.Context, pane, id string) {
	if h, ref, err := n.paneHost(pane); err == nil {
		if launch, ok := h.(host.Launcher); ok {
			n.reclaimer().MarkTab(ctx, launch, ref, id)
		}
	}
}

func (n *Node) NameTab(ctx context.Context, pane, id string) { n.reclaimer().NameTab(ctx, pane, id) }
func (n *Node) NormalizedThread(pane, raw string) string {
	return readonlyreport.NormalizeCodexThread(pane, raw, n.codexPublicForPane)
}
func (p terminalPaneHost) PaneAgent(ctx context.Context, pane string) (*host.Agent, error) {
	return p.n.paneIO().PaneAgent(ctx, pane)
}

func (p terminalPaneHost) SessionRow(id string, a host.Agent) *proto.Session {
	return p.n.sessionFor(id, a)
}

func (p terminalPaneHost) Changed()                          { p.n.notifySessions() }
func (p terminalPaneHost) Refresh(ctx context.Context) error { return p.n.refreshHosts(ctx) }

type firstMessage struct {
	node   *Node
	opts   inputwire.SendOptions
	source *proto.MessageSource
}

// The input lease serializes sends from all clients. Only the holder may
// choose between the original waiting row and a newly attached thread.
func (n *Node) deliverFirst(ctx context.Context, w *panes.Wait, m firstMessage, text string, images []proto.Image) (*proto.Session, error) {
	unlock, err := n.execution().InputTurn(ctx, w.ID(), &n.sessionLaunch, n.books().Switches())
	if err != nil {
		return nil, err
	}
	defer unlock()
	return n.waitDriver().DeliverFirst(ctx, w, text, images, m)
}
func (m firstMessage) Redirect(ctx context.Context, id, text string, images []proto.Image) error {
	n := m.node
	return n.messages().SendWithSource(id, string(m.opts.ClientMsgID), text, len(images), n.messages().Base(id), m.source, nil, func() error { return n.sender().Send(ctx, id, text, images, m.opts) })
}
func (m firstMessage) Stopped(id string) error                   { return termflow.StoppedRefusal(id) }
func (m firstMessage) Exit(ctx context.Context, id string) error { return m.node.stops().Exit(ctx, id) }
