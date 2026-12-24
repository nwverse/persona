package node

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/nodekit"
)

// Antigravity CLI (agy) buffers follow-up prompts typed while busy in TUI memory and draws them above the prompt as
// `<preview>... (alt+m to send immediately)` without writing USER_INPUT to transcript.jsonl until consumed (#14871).
// agyQueues tracks both full prompts sent through Persona while busy (until consumed in transcript.jsonl or idle) and
// previews read off busy agy panes so Session.Queued stays populated and deduplicated.
//
// The queue map and its mutex stay on the node (white-box tests construct and inspect the records directly); the
// bookkeeping state machine lives in agentexec/agy/queuebook.go behind the QueueBook port.

// agyQueuePollEvery is how often a busy agy pane's screen is read in the background for queued lines. Tests shorten it.
var agyQueuePollEvery = 2 * time.Second

type agyQueuedItem struct {
	mu    sync.Mutex // guards watch (and serializes watch.took() / watch.lost outside agyQueues.mu)
	text  string
	watch *agySendWatch
	at    time.Time
}

// Text implements agy.QueueBookItem.
func (i *agyQueuedItem) Text() string { return i.text }

type agyPaneQueue struct {
	session      string
	conversation string
	tracked      []*agyQueuedItem
	screenQueued []string
	screenAt     time.Time
	screenGen    uint64
	reading      bool
	repoll       bool
}

func (p *agyPaneQueue) matchesConversation(conversation string) bool {
	if p == nil {
		return false
	}
	return conversation == "" || p.conversation == "" || p.conversation == conversation
}

// MatchesConversation implements agy.QueueBookPane.
func (p *agyPaneQueue) MatchesConversation(conversation string) bool {
	return p.matchesConversation(conversation)
}

// agyQueueSession adapts the pane record to agy.QueueBookPane.
func (p *agyPaneQueue) Session() string { return p.session }

// SetSession adapts the pane record to agy.QueueBookPane.
func (p *agyPaneQueue) SetSession(id string) { p.session = id }

// Conversation adapts the pane record to agy.QueueBookPane.
func (p *agyPaneQueue) Conversation() string { return p.conversation }

// SetConversation adapts the pane record to agy.QueueBookPane.
func (p *agyPaneQueue) SetConversation(conversation string) { p.conversation = conversation }

// Tracked adapts the pane record to agy.QueueBookPane.
func (p *agyPaneQueue) Tracked() []agy.QueueBookItem {
	items := make([]agy.QueueBookItem, len(p.tracked))
	for i, item := range p.tracked {
		items[i] = item
	}
	return items
}

// SetTracked adapts the pane record to agy.QueueBookPane.
func (p *agyPaneQueue) SetTracked(items []agy.QueueBookItem) {
	tracked := make([]*agyQueuedItem, len(items))
	for i, item := range items {
		tracked[i] = item.(*agyQueuedItem)
	}
	p.tracked = tracked
}

// ScreenQueued adapts the pane record to agy.QueueBookPane.
func (p *agyPaneQueue) ScreenQueued() []string { return p.screenQueued }

// SetScreenQueued adapts the pane record to agy.QueueBookPane.
func (p *agyPaneQueue) SetScreenQueued(lines []string) { p.screenQueued = lines }

// ScreenAt adapts the pane record to agy.QueueBookPane.
func (p *agyPaneQueue) ScreenAt() time.Time { return p.screenAt }

// SetScreenAt adapts the pane record to agy.QueueBookPane.
func (p *agyPaneQueue) SetScreenAt(at time.Time) { p.screenAt = at }

// ScreenGen adapts the pane record to agy.QueueBookPane.
func (p *agyPaneQueue) ScreenGen() uint64 { return p.screenGen }

// SetScreenGen adapts the pane record to agy.QueueBookPane.
func (p *agyPaneQueue) SetScreenGen(gen uint64) { p.screenGen = gen }

// Reading adapts the pane record to agy.QueueBookPane.
func (p *agyPaneQueue) Reading() bool { return p.reading }

// SetReading adapts the pane record to agy.QueueBookPane.
func (p *agyPaneQueue) SetReading(reading bool) { p.reading = reading }

// Repoll adapts the pane record to agy.QueueBookPane.
func (p *agyPaneQueue) Repoll() bool { return p.repoll }

// SetRepoll adapts the pane record to agy.QueueBookPane.
func (p *agyPaneQueue) SetRepoll(repoll bool) { p.repoll = repoll }

type agyQueues struct {
	mu     sync.Mutex
	byPane map[string]*agyPaneQueue
}

// Lock implements agy.QueueBook.
func (q *agyQueues) Lock() { q.mu.Lock() }

// Unlock implements agy.QueueBook.
func (q *agyQueues) Unlock() { q.mu.Unlock() }

// PaneLocked implements agy.QueueBook.
func (q *agyQueues) PaneLocked(pane, id, conversation string) agy.QueueBookPane {
	return q.paneQueueLocked(pane, id, conversation)
}

// CurrentPane implements agy.QueueBook.
func (q *agyQueues) CurrentPane(pane string) agy.QueueBookPane {
	p := q.byPane[pane]
	if p == nil {
		return nil
	}
	return p
}

// EachPane implements agy.QueueBook. The callback may delete entries (Go allows
// deleting the current map key during a range).
func (q *agyQueues) EachPane(yield func(pane string, p agy.QueueBookPane)) {
	for pane, p := range q.byPane {
		yield(pane, p)
	}
}

// DeletePane implements agy.QueueBook.
func (q *agyQueues) DeletePane(pane string) { delete(q.byPane, pane) }

func (q *agyQueues) paneQueueLocked(pane, id, conversation string) *agyPaneQueue {
	if q.byPane == nil {
		q.byPane = map[string]*agyPaneQueue{}
	}
	p := q.byPane[pane]
	if p == nil || !p.matchesConversation(conversation) {
		p = &agyPaneQueue{session: id, conversation: conversation}
		q.byPane[pane] = p
		return p
	}
	p.session = id
	if conversation != "" {
		p.conversation = conversation
	}
	return p
}

// agyQueueBookDeps binds the node watch factory, screen reader and notify
// helper into the queue bookkeeping engine.
func (n *Node) agyQueueBookDeps() agy.QueueBookDeps {
	return agy.QueueBookDeps{
		Now:        time.Now,
		PollEvery:  func() time.Duration { return agyQueuePollEvery },
		CheckWatch: n.agyQueueCheckWatch,
		NewItem: func(text string, watch any, at time.Time) agy.QueueBookItem {
			return &agyQueuedItem{text: text, watch: watch.(*agySendWatch), at: at}
		},
		ReadPane: func(ctx context.Context, pane string) (string, error) {
			return n.readPane(ctx, pane, "visible", 80)
		},
		ParseLines: nodekit.ParseAgyQueuedLines,
		Notify:     func() { _ = n.notifySessionsSoon() },
	}
}

// agyQueueCheckWatch locks the item's watch and reports whether its prompt was
// consumed in the transcript. The lock and watch mutation stay identical to the
// historical inlined body; white-box tests hold the same item mutex.
func (n *Node) agyQueueCheckWatch(item agy.QueueBookItem, id, pane string) bool {
	it := item.(*agyQueuedItem)
	it.mu.Lock()
	defer it.mu.Unlock()
	if it.watch == nil {
		if w := n.watchAgySend(id, pane, it.text, it.at); w != nil {
			w.off, w.info, w.rest = 0, nil, nil
			w.requireTime = true
			it.watch = w
		}
	}
	done := it.watch != nil && (it.watch.lost || it.watch.took() || it.watch.lost)
	return done
}

// recordAgyQueued records a prompt accepted into agy's TUI queue while busy.
func (n *Node) recordAgyQueued(id, pane, text string, watch *agySendWatch, screenLines []string) {
	if pane == "" {
		return
	}
	agy.QueueBookRecord(n.agyQueueBookDeps(), &n.agyQueues, pane, id, n.agyConversation(id, pane), text, watch, screenLines)
}

// agyQueuedFor returns the currently queued messages for a busy agy pane, pruning any tracked prompts already consumed
// in transcript.jsonl and polling the pane screen in the background without blocking sessionListIn.
func (n *Node) agyQueuedFor(id, pane string) []string {
	if pane == "" {
		return nil
	}
	return agy.QueueBookItemsFor(n.agyQueueBookDeps(), &n.agyQueues, pane, id, n.agyConversation(id, pane))
}

func (n *Node) pollAgyPaneQueue(pane string, p *agyPaneQueue, gen uint64) {
	agy.QueueBookPoll(n.agyQueueBookDeps(), &n.agyQueues, pane, p, gen)
}

func (n *Node) hasAgyQueued(id, pane string) bool {
	conv := ""
	if id != "" && pane != "" {
		conv = n.agyConversation(id, pane)
	}
	return agy.QueueBookHas(&n.agyQueues, id, pane, conv)
}

func (n *Node) clearAgyQueue(id, pane string) {
	agy.QueueBookClear(&n.agyQueues, id, pane)
}

func (n *Node) forgetAgyQueues(live map[string]bool) {
	agy.QueueBookForget(&n.agyQueues, live)
}
