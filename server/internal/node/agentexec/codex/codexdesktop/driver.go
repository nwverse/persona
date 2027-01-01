package codexdesktop

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"

	"github.com/nwverse/persona/server/internal/node/agentexec"
)

// Driver sends messages, answers, stops and settings to the chats of the Codex App on this computer: over the App's bus,
// or through its own queue when the bus is away.
type Driver struct {
	chats   Chats
	changes Changes
	catalog *Catalog
	ledger  modelpool.CodexLedger
	history History
	logf    func(format string, args ...any)
}

// NewDriver is the driver of the chats a node lists.
func NewDriver(chats Chats, changes Changes, logf func(format string, args ...any)) *Driver {
	return &Driver{chats: chats, changes: changes, logf: logf}
}

// Chats is what the driver reads of the node's record of the App's chats, and what it tells the node of its sends.
type Chats interface {
	// TurnState is whether the App runs a turn in src now, and a mark that changes whenever the App writes to its turns.
	TurnState(ctx context.Context, src Source) (working bool, mark string)
	// QueuePaused is whether src's latest turn was interrupted: the App's queue then waits for a turn started there.
	QueuePaused(ctx context.Context, src Source) bool
	// Queued notes that the App's queue has the message clientID of src.
	Queued(src Source, clientID string)
	// Undelivered notes that a message answered as queued did not go in, or may not have (err); answer is what its
	// sender is told.
	Undelivered(src Source, clientID string, err, answer error)
}

// Changes requests a new list of the App's chats.
type Changes interface {
	Notify()
}

// ChatTurn is the interrupter of the chat src. The App answers that it took the request, not that the turn ended.
func (n *Driver) ChatTurn(src Source) agentexec.Interrupter { return chatTurn{n, src} }

// Order is a chat's place in line, held while one answer is sent: no message of the chat starts a turn meanwhile.
type Order struct {
	driver  *Driver
	thread  *Thread
	mark    string
	working bool
}

// InOrder runs submit once no other send to src is under way.
func (n *Driver) InOrder(ctx context.Context, src Source, submit func(Order) error) error {
	t := DesktopQueue.ThreadFor(src)
	leave := t.enter()
	defer leave()
	working, mark := n.chats.TurnState(ctx, src)
	return submit(Order{driver: n, thread: t, mark: mark, working: working})
}

// Waiting is whether messages of the chat wait for its turn to end.
func (o Order) Waiting() bool { return len(o.thread.held) != 0 }

// Working is whether the App runs a turn in the chat.
func (o Order) Working() bool { return o.working }

// JustStarted is whether a turn was started here a moment ago and the App has written nothing of it yet.
func (o Order) JustStarted() bool { return o.thread.recentlyStarted(o.mark) }

// Start runs a turn of text in the chat.
func (o Order) Start(ctx context.Context, text string) error {
	return o.thread.start(ctx, o.driver, []Message{{text: text}}, o.mark)
}
