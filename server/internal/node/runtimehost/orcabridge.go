package runtimehost

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agentutil"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
	"github.com/nwverse/persona/server/internal/proto"
)

// Orca's structured sessions (docs/integrations/orca.md "Structured sessions"): Orca's own chats around Claude
// Code, Codex and its other providers, with no terminal, so not the Orca host's (orcahost lists terminals). While
// the machine's engine is Orca the node runs a bridge for them in its own process: a runtime (runtimes.go) on one end
// of a pipe into the runtime host, Orca's agentSession.* on the other. The bridge lists every local chat (worktree.ps,
// and the chat tabs for a chat with no turn yet), a Claude chat's content being its Claude transcript here
// (runtimetranscript.go), a Codex chat a Codex thread (runtimecodex.go) and every other chat's content Orca's journal
// (orcahost/bridge_items.go); it sends, interrupts, closes, sets modes, puts Orca's pending approvals and questions on the
// phone as cards, and keeps listing the chats closed in Orca from its book (agentexec/termhost/orca/book.go).

// orcaRuntimeID is the bridge's runtime id: its sessions' space kind, the Orca host's too, so a worktree's chats and
// terminals share one space.
const (
	orcaRuntimeID = proto.EngineOrca
	// orcaBridgeRestart is the wait before the bridge runs again after its connection ended.
	orcaBridgeRestart = 2 * time.Second
	// defaultOrcaTabsPoll is how often the bridge reads the chat tabs, for chats with no turn yet (worktree.ps lists the rest).
	defaultOrcaTabsPoll = 5 * time.Second
)

// orcaBridgeState is the bridge the runtime host runs (setOrcaBridge).
type orcaBridgeState struct {
	tabsPoll time.Duration
	lifecycle
	// instance is the runtime.hello instance of the bridge's current connection ("" between connections): the update
	// inventory tells the built-in bridge from any other runtime by it (OrcaInstance).
	instance string
	// bots answers the agentbot calls, with or without a bridge; it has its own locks.
	bots orcahost.NodeBots
}

// OrcaInstance is the hello instance of the built-in Orca bridge's current connection, "" when none runs.
func (rh *Host) OrcaInstance() string {
	if rh == nil {
		return ""
	}
	state := bridgeState[orcaBridgeState](rh, proto.EngineOrca)
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.instance
}

// setOrcaBridge runs the bridge (on) or stops it (off). Called whenever a hub connection says which engine the
// machine uses.
func (rh *Host) setOrcaBridge(on bool) {
	if !on {
		rh.stopOrcaBridge("the engine is not Orca any more")
		return
	}
	b := bridgeState[orcaBridgeState](rh, proto.EngineOrca)
	b.lifecycleMu.Lock()
	defer b.lifecycleMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cancel != nil {
		return
	}
	ctx, cancel := rh.bridgeContext()
	done := make(chan struct{})
	b.cancel, b.done = cancel, done
	go rh.orcaBridgeLoop(ctx, done)
}

func (rh *Host) stopOrcaBridge(reason string) {
	b := bridgeState[orcaBridgeState](rh, proto.EngineOrca)
	b.stop(rh.logger, "orca", reason)
}

// orcaBridgeLoop runs the bridge until ctx ends, again after its connection ends.
func (rh *Host) orcaBridgeLoop(ctx context.Context, done chan struct{}) {
	defer close(done)
	c, bookPath, poll, bots := rh.programs.Orca()
	tabs := bridgeState[orcaBridgeState](rh, proto.EngineOrca).tabsPoll
	for ctx.Err() == nil {
		err := rh.runOrcaBridge(ctx, c, bookPath, poll, tabs, bots)
		if ctx.Err() != nil {
			return
		}
		rh.logger.Printf("orca bridge: %v (again in %s)", err, orcaBridgeRestart)
		select {
		case <-ctx.Done():
		case <-time.After(orcaBridgeRestart):
		}
	}
}

// runOrcaBridge connects one bridge to the runtime host through a pipe and runs it until either end goes.
func (rh *Host) runOrcaBridge(ctx context.Context, c *orcahost.Runtime, bookPath string, poll, tabs, bots time.Duration) error {
	state := bridgeState[orcaBridgeState](rh, proto.EngineOrca)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	bridgeEnd := rh.bridgePipe(ctx, cancel)
	instance := agentutil.NewUUID()
	book := orca.OpenBook(bookPath)
	deps := orcahost.NewBridgeDeps(orcaChatBook{book}, orcaBridgeLocal{book, rh}, filelocal.PreviewSessionImage)
	defer rh.setOrcaBotHomes(nil) // the bridge's connection ended: nothing folds until it reads the bots again
	defer rh.setOrcaChats(nil)    // and no worker folds under a chat until it lists them again
	state.mu.Lock()
	state.instance = instance
	state.mu.Unlock()
	defer func() {
		state.mu.Lock()
		if state.instance == instance {
			state.instance = ""
		}
		state.mu.Unlock()
	}()
	bridge := orcahost.NewBridge(c, bridgeEnd, deps, rh.logger.Printf)
	defer state.bots.Runs(bridge)()
	return bridge.Run(ctx, rh.version, instance, poll, cmp.Or(tabs, defaultOrcaTabsPoll), bots)
}

type orcaChatBook struct{ *orca.Book }

func (b orcaChatBook) NoteChat(entry orcawire.BookEntry, now time.Time) orcawire.BookEntry {
	return b.Book.Note(entry, now)
}

func (b orcaChatBook) NameChat(orcaID, name string) { b.Book.Name(orcaID, name) }
func (b orcaChatBook) Flush()                       { b.Book.Flush(time.Now(), true) }
func (b orcaChatBook) ForgetChat(orcaID string)     { b.Book.Forget(orcaID) }

type orcaBridgeLocal struct {
	book    *orca.Book
	runtime *Host
}

func (r orcaBridgeLocal) PublishChats(chats map[string]string) { r.runtime.setOrcaChats(chats) }
func (r orcaBridgeLocal) PublishBotHomes(h *orcahost.BotHomes) { r.runtime.setOrcaBotHomes(h) }
func (r orcaBridgeLocal) BotsChanged(c map[string]proto.BotRef) {
	r.book.OfBots(c, r.runtime.tellOrcaBots)
}
func (r orcaBridgeLocal) Watched(id string) bool {
	_, ok := r.runtime.reg.Book().Watched(id)
	return ok
}
func (orcaBridgeLocal) StartID(requested string) string {
	return orca.StartID(requested, func() string { return strings.ReplaceAll(agentutil.NewUUID(), "-", "") })
}

// tellOrcaBots has the manager read this computer's bots again (agentbot.roster): what it answers changed.
func (rh *Host) tellOrcaBots() {
	if n := rh.current(); n != nil && n.peer != nil {
		_ = n.peer.Notify(proto.EventOrcaBotsChanged, map[string]any{})
	}
}

// setOrcaBotHomes keeps what folds under the bots' Home Chats and has the session list pushed again.
func (rh *Host) setOrcaBotHomes(homes *orcahost.BotHomes) {
	if old := rh.orcaBots.Swap(homes); old.Same(homes) {
		return
	}
	if n := rh.current(); n != nil {
		n.lists.NotifySessionsSoon()
	}
}

// orcaBotHomes is what folds under the bots' Home Chats on this computer now; nil without an Orca bridge.
func (rh *Host) OrcaBotHomes() *orcahost.BotHomes {
	if rh == nil {
		return nil
	}
	return rh.orcaBots.Load()
}

// OrcaBotCall handles an agentbot request with the bot session state of the
// current bridge, even if it disconnects during the manager request.
func (rh *Host) OrcaBotCall(ctx context.Context, method string, raw json.RawMessage, client func() *orcahost.Runtime, kept []orcawire.BotQuestion, published func() ([]proto.Session, time.Time), push func() <-chan struct{}, blocked orcahost.BlocksChat) (any, error) {
	bots := new(orcahost.NodeBots)
	if rh != nil {
		bots = &bridgeState[orcaBridgeState](rh, proto.EngineOrca).bots
	}
	return bots.Handle(ctx, method, raw, client, rh.OrcaChatSessions(), kept, published, push, blocked)
}
