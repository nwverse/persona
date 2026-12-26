package node

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A start already gave its prompt to Codex as an argument. Leaving its dialog open would let it run that prompt
// later without a task tracking it. Close that start's pane before answering, including after cancellation. Unlike
// closeNewTab, failure is retained and reported: a retry must finish this cleanup before creating another pane.
//
// The node keeps its own lowercase-field shape so the white-box cleanup tests keep their keyed literals; the
// codexstart engine works on the exported AbandonedStart alias mapped at the boundary.
type codexAbandonedStart struct {
	launch    host.Launcher
	created   *host.Created
	workspace string
	session   string // only a fresh thread explicitly identified by this pane
	// thread is session's when the start made it and its first message never went in: closed only while nobody has used it.
	thread *codexPreparedThread
}

func (s codexAbandonedStart) used(n *Node) bool {
	c, t, err := n.codexOwner(s.session)
	return s.thread != nil && (!codexstart.Unused(s.thread.path, codexRolloutReader) || err == nil && (t.turn != "" ||
		codexstart.HasTurn(s.thread.raw, c.wire.call, func(err error) bool { return errors.As(err, new(*codexError)) })))
}

func (s codexAbandonedStart) leaf() codexstart.AbandonedStart {
	return codexstart.NewAbandonedStart(s.launch, s.created, s.workspace, s.session)
}

// dropCodexStart closes the tab of a start that failed and puts away the thread it made: prepared, or the one the start
// names. What could not be closed is kept, so that the next start of the same kind (key) finishes it first.
func (n *Node) dropCodexStart(ctx context.Context, key string, start codexAbandonedStart, prepared *codexPreparedThread) error {
	_, isOrca := start.launch.(*orcaHost)
	b, closed := localws.LaunchFrom(ctx), !isOrca
	if b != nil && b.Fresh() && isOrca && !start.used(n) {
		closed = n.closeRejectedBackendTab(ctx, start.launch, start.created, start.workspace)
	}
	if err := n.closeFailedCodexStart(ctx, start); errors.Is(err, codexstart.ErrUsed) {
		return err
	} else if err != nil {
		n.mu.Lock()
		if n.codexAbandoned == nil {
			n.codexAbandoned = map[string][]codexAbandonedStart{}
		}
		n.codexAbandoned[key] = append(n.codexAbandoned[key], start)
		n.mu.Unlock()
		return err
	}
	rejected := start.session
	if prepared != nil {
		rejected = prepared.public
		if start.thread != nil {
			prepared.path = "" // it was archived just now, or Codex did not answer
		}
		prepared.discard()
	}
	if b != nil && closed {
		if err := b.ClearConfirmedClosedLaunch(rejected); err != nil {
			n.logf("codex failed start pane %s: clear backend launch: %v", start.created.Pane.String(), err)
		}
	}
	return nil
}

// firstMessageFailed ends a start whose thread and terminal are there, but whose first message was refused with err. A
// thread that nobody has used is closed and put away again, so that nothing stays behind that nobody looks after, and
// the refusal says that it is safe to start again. One that was used, or could not be put away whole, stays: the refusal
// names it, and is one that nobody repeats by itself. A message that may have gone in leaves everything as it is.
func (n *Node) firstMessageFailed(ctx context.Context, key string, start codexAbandonedStart, prepared *codexPreparedThread, err error) error {
	var refused *rpc.Error
	if adoptedPane(ctx) != nil || !errors.As(err, &refused) || deliveredOf(refused) == deliveredUnknown {
		return err
	}
	lang, words := i18n.From(ctx), i18n.Args{"reason": refused.Message, "session": prepared.public, "pane": start.created.Pane.String()}
	dropErr := n.dropCodexStart(ctx, key, start, prepared)
	if dropErr == nil {
		return &rpc.Error{Code: refused.Code, Message: i18n.T(lang, "node-codex-start.first_message_put_away", words), Data: refused.Data}
	}
	words["why"] = dropErr.Error()
	if errors.Is(dropErr, codexstart.ErrUsed) {
		words["why"] = i18n.T(lang, "node-codex-start.first_message_used")
	}
	return refusal(proto.CodeAgentStartStalled, i18n.T(lang, "node-codex-start.first_message_left", words), nil)
}

// closeAbandonedCodex serializes cleanup only when failed panes are pending. Independent starts do not hold
// this lock while creating their tabs or waiting for threads, and can add failures while a cleanup is in flight.
func (n *Node) closeAbandonedCodex(ctx context.Context, key string) error {
	n.mu.Lock()
	pending := len(n.codexAbandoned[key]) > 0
	n.mu.Unlock()
	if !pending {
		return nil
	}
	defer n.execution().Writes().Take("codex-cleanup:" + key)()
	for {
		n.mu.Lock()
		starts := slices.Clone(n.codexAbandoned[key])
		n.mu.Unlock()
		if len(starts) == 0 {
			return nil
		}
		var failures []error
		for _, start := range starts {
			if err := n.closeFailedCodexStart(ctx, start); err != nil && !errors.Is(err, codexstart.ErrUsed) {
				failures = append(failures, err)
				continue
			}
			n.mu.Lock()
			n.codexAbandoned[key] = slices.DeleteFunc(n.codexAbandoned[key], func(s codexAbandonedStart) bool {
				return s.created == start.created
			})
			if len(n.codexAbandoned[key]) == 0 {
				delete(n.codexAbandoned, key)
			}
			n.mu.Unlock()
		}
		if len(failures) > 0 {
			return errors.Join(failures...)
		}
		// A concurrent start may have added another failed cleanup while these panes were closing.
	}
}

// The first message can be incomplete, so matching it cannot identify an orphan.
// Accept only the thread named by this pane, with a rollout begun by this launch;
// never infer ownership from a common directory or a matching first line.
func (n *Node) failedCodexSession(ctx context.Context, pane string, began time.Time) string {
	held := n.codexHeldThreads()
	id := ""
	if threads := held.byPane[pane]; len(threads) == 1 {
		id = threads[0].id
	} else if len(threads) > 1 {
		return "" // no unique writer identity
	} else {
		a, err := n.paneAgent(ctx, pane)
		if err != nil || a == nil || a.Agent != "codex" || !validID(a.SessionID()) {
			return ""
		}
		id = n.codexPublicID(n.codexPaneHome(pane), a.SessionID())
	}
	if owner := held.owner[id]; owner != "" && owner != pane {
		return ""
	}
	home, thread, ok := n.codexThread(id)
	if !ok {
		return ""
	}
	at, _ := codexThreadStart(rolloutPath(home, thread))
	if at.IsZero() || at.Before(began.Add(-2*time.Second)) || !n.claimCodexThread(pane, id) {
		return ""
	}
	return id
}

func (n *Node) codexCleanupPorts(ctx context.Context) codexstart.CleanupPorts {
	return codexstart.CleanupPorts{
		Logf:                  n.logf,
		PaneGone:              n.abandonedPaneGoneLeaf,
		DeleteAgent:           n.deleteFailedAgent,
		StopState:             func(session string) { n.state.stopped(session, proto.StopExit) },
		NativeArchive:         n.nativeArchiveLeaf,
		ArchiveBusyCode:       nativeArchiveBusy,
		AgentPane:             n.agentPaneForCleanup,
		Interrupt:             n.interruptCodex,
		Unclaim:               n.unclaimCodexThread,
		Notify:                n.notifySessions,
		CleanupFailedMessage:  cleanupFailedMessage(ctx),
		CleanupTimeoutMessage: cleanupTimeoutMessage(ctx),
	}
}

func cleanupFailedMessage(ctx context.Context) func(pane, reason string) string {
	return func(pane, reason string) string {
		return i18n.T(i18n.From(ctx), "node-codex-start.cleanup_failed", i18n.Args{"pane": pane, "reason": reason})
	}
}

func cleanupTimeoutMessage(ctx context.Context) func(reason string) string {
	return func(reason string) string {
		return i18n.T(i18n.From(ctx), "node-codex-start.session_cleanup_failed", i18n.Args{"reason": reason})
	}
}

// closeFailedCodexStart delegates the close/archive state machine to the
// codexstart cleanup core; the Node supplies the archive/agent/state ports.
func (n *Node) closeFailedCodexStart(ctx context.Context, start codexAbandonedStart) error {
	ports := n.codexCleanupPorts(ctx)
	if start.thread == nil {
		return codexstart.CloseFailed(ctx, start.leaf(), ports)
	}
	unlock, free := n.execution().Writes().TryTake(start.session) // nothing goes in between the last look and the end
	if !free {
		return codexstart.ErrUsed // something is under way in it, such as a Clear Context that starts it again here
	}
	defer unlock()
	return codexstart.CloseUnused(ctx, start.leaf(), ports, func() bool { return start.used(n) })
}

func (n *Node) deleteFailedAgent(session, pane string) {
	n.mu.Lock()
	if a, ok := n.agents[session]; ok && a.PaneID == pane {
		delete(n.agents, session)
	}
	n.readonlyRegistryLocked().RevokeSession(session)
	n.mu.Unlock()
}

func (n *Node) nativeArchiveLeaf(ctx context.Context, id string) error {
	_, err := n.nativeArchive(ctx, id, true)
	return err
}

func (n *Node) agentPaneForCleanup(id string) (string, bool) {
	a, live := n.agent(id)
	return a.PaneID, live
}

func (n *Node) abandonedPaneGoneLeaf(ctx context.Context, start codexstart.AbandonedStart) bool {
	return abandonedCodexPaneGone(ctx, codexAbandonedStart{
		launch:    start.Launch,
		created:   start.Created,
		workspace: start.Workspace,
		session:   start.Session,
	})
}

func abandonedCodexPaneGone(ctx context.Context, start codexAbandonedStart) bool {
	h, ok := start.launch.(*herdrHost)
	if !ok {
		return false
	}
	target, err := h.Target(ctx, start.created.Pane.ID)
	if err != nil {
		return false
	}
	// Host.Snapshot can substitute a cached named-session layout; only query this pane's actual server.
	layout, err := layoutOf(ctx, target.Client(), target.SessionName())
	if err != nil || layout == nil {
		return false
	}
	return codexstart.PaneGone(layout.Panes, layout.Agents, start.created.Pane.String())
}
