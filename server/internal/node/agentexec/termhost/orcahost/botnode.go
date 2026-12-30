package orcahost

import (
	"context"
	"encoding/json"
	"slices"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/proto"
)

// NodeBots answers a node's agentbot calls and remembers between them what BotRoster and BotChats do, over whichever
// bridge runs: a start asked for again after the bridge ended and another began is still found. The zero value is ready.
type NodeBots struct {
	roster BotRoster
	chats  BotChats
	bridge atomic.Pointer[runningBridge]
}

// runningBridge is the bridge that runs now, and the instance it said hello as.
type runningBridge struct {
	*Bridge
	instance string
}

// Runs notes that b runs, as instance; the function answered ends that.
func (n *NodeBots) Runs(b *Bridge, instance string) (ended func()) {
	now := &runningBridge{b, instance}
	n.bridge.Store(now)
	return func() { n.bridge.CompareAndSwap(now, nil) }
}

// CardBot is the bot that a card of the runtime instance says it is from: only the bridge is believed, as any other
// runtime could pass for a bot in the Inbox.
func (n *NodeBots) CardBot(instance string, said *proto.BotRef) *proto.BotRef {
	if now := n.bridge.Load(); now == nil || instance == "" || instance != now.instance {
		return nil
	}
	return said.Sanitized()
}

// Handle answers a call. chats are the Orca chats the node lists (Orca session → Persona session) and kept what is kept of
// the bots' questions, for the roster. published are the sessions the hub last got from the node, and push has it sent
// them anew and is done when they were.
func (n *NodeBots) Handle(ctx context.Context, method string, raw json.RawMessage, client func() *Runtime, chats map[string]string,
	kept []orcawire.BotQuestion, published func() ([]proto.Session, time.Time), push func() <-chan struct{}) (any, error) {
	now := n.bridge.Load()
	switch method {
	case "agentbot.roster":
		roster, err := n.roster.Read(ctx, client(), chats, kept)
		if err != nil {
			return nil, err
		}
		roster.Chats = roster.Running && now != nil
		return roster, nil
	case "agentbot.chats", "agentbot.chat.open", "agentbot.chat.start":
		var b *Bridge
		if now != nil {
			b = now.Bridge
		}
		rows, _ := published()
		got, err := n.chats.Handle(ctx, method, raw, client(), b, slices.Values(rows))
		if err != nil {
			return nil, err
		}
		if opened, ok := got.(*proto.OrcaBotChatOpened); ok {
			awaitOwnRow(ctx, opened.SessionID.String(), published, push)
		}
		return got, nil
	}
	return HandleAgentBot(ctx, method, raw, client)
}

const (
	botRowShown = 3 * time.Second // how long awaitOwnRow waits
	botRowPause = 50 * time.Millisecond
)

// awaitOwnRow waits until the hub got a list with session as a row of its own. The answer goes out after that, so an app
// that opens the session finds it, neither unknown nor folded under the bot's Home Chat as a run.
func awaitOwnRow(ctx context.Context, session string, published func() ([]proto.Session, time.Time), push func() <-chan struct{}) {
	ctx, cancel := context.WithTimeout(ctx, botRowShown)
	defer cancel()
	for {
		select {
		case <-push():
		case <-ctx.Done():
			return
		}
		rows, _ := published()
		if slices.ContainsFunc(rows, func(s proto.Session) bool { return s.SessionID == session && s.ParentAgentID() == "" }) {
			return
		}
		select {
		case <-time.After(botRowPause):
		case <-ctx.Done():
			return
		}
	}
}
