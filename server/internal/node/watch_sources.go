package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/stream"
)

// watchCLI holds only the private status, tools and history of the watched CLI.
type watchCLI struct {
	live         claude.LiveTracker
	tools        toolWatch
	historyReply codexdesktop.HistoryReply
	agy          *agyWatch
}

// watchEvery is how often the pump reads the watched transcripts; every followEvery ticks it also follows the copy
// the session list reads (followCopy), and every liveTicks it checks the status line.
const watchEvery = 250 * time.Millisecond

// watchFor is watch for the hub connection that owns parent: the transcript loop ends with that connection, so a
// resident node that opens a new Node per reconnect is not left with a reader per watch from the one before.
func (n *Node) WatchFor(parent context.Context, id string, since int) (err error) {
	defer func() {
		n.deltaOrder.Lock()
		defer n.deltaOrder.Unlock()
		if text, itemID := n.execution().Output().DeltaWithItem(id); err == nil && text != "" {
			n.sendDeltaItem(id, text, itemID)
		}
	}()
	_, dbHistory := n.codexPool.Source(id)
	if !dbHistory {
		_, dbHistory = n.traexThread(id)
	}
	return stream.Subscribe(n.output(), parent, id, since, dbHistory, n, n.watchPump)
}

// agyPaneWatched reports whether id has an active Antigravity watch.
func (n *Node) agyPaneWatched(id string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	w := n.watchBook.ActiveValue(id)
	return w != nil && w.Local().agy != nil
}

// watchAgy registers one Antigravity watch unless the session is already watched. The record goes in under the node
// lock; its first poll runs outside.
func (n *Node) watchAgy(parent context.Context, id, pane, fixedConv string, since int, clientHistory string) {
	n.mu.Lock()
	if cur := n.watchBook.ActiveValue(id); cur != nil {
		n.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	w := stream.NewWatch[watchCLI](parent, ctx, cancel, id)
	w.Local().agy = &agyWatch{pane: pane, fixedConv: fixedConv, sent: agy.PaneWatchState{ClientHistory: clientHistory, Since: since}}
	w.Follow(func() { n.pollAgyPane(w) })
	n.watchBook.SetActive(id, w)
	if n.watchBook.StartPump() {
		go n.watchPump()
	}
	n.mu.Unlock()
	context.AfterFunc(ctx, func() { stream.Ended(n.output(), w, n) })
	n.pollAgyPane(w)
	w.Arm()
}

func (n *Node) unwatch(id string) {
	n.mu.Lock()
	w, pw := n.watchBook.Remove(id)
	n.mu.Unlock()
	if w != nil {
		w.Cancel()
	}
	if pw != nil {
		pw.Cancel()
	}
	n.listPolicy.Suggestions().DropNative(id)
	n.liveUnwatched(id)
}

// watchPump reads every watched session on one ticker while any is watched, and ends when none is left. It used to be
// two tickers per watch, each in a goroutine of its own (250 ms for the transcript, 1 s for the status line): four
// watched sessions at rest woke the node twenty times a second, about 65 ms of CPU a minute each. A tick only stats
// each transcript (transcript.File.Changed); reading new lines and reading a screen run in goroutines of their own,
// one at a time per session, so a slow parse or a slow herdr never holds up another session.
func (n *Node) watchPump() {
	t := time.NewTicker(watchEvery)
	defer t.Stop()
	live := liveTicks()
	var ws []*stream.Watch[watchCLI]
	for range t.C {
		n.mu.Lock()
		watches, running := n.watchBook.PumpSnapshot()
		if !running {
			n.mu.Unlock()
			return
		}
		ws = watches
		n.mu.Unlock()
		for _, w := range ws {
			stream.Tick(n.output(), w, live, n)
		}
		clear(ws)
		ws = ws[:0]
	}
}
