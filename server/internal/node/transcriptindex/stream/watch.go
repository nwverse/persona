package stream

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/transcript"
)

// watch streams new transcript items of a session to the hub, and a working Claude's status line (claudestatus.go).
// The shared pump (watchPump) reads it; a watch still waiting for its transcript has only cancel.
type Watch[C any] struct {
	local  C
	cancel context.CancelFunc

	ctx context.Context // ends with session.unwatch or the hub connection (watchFor)
	// parent is the hub connection's context the watch was made under (watchFor's): a runtime that takes the session
	// over is asked to watch it for as long as that connection lasts (watchTakenOver).
	parent context.Context
	id     string
	f      *transcript.File
	// armed: the watch's first read and catch-up are done, so the pump may read it (the first read of a file is the
	// subscriber's backlog, not news to push).
	armed atomic.Bool
	ticks int // the pump's ticks since the watch was armed; only the pump touches it
	// reading: new lines are being read and pushed in a goroutine of their own; the pump skips the watch meanwhile.
	reading atomic.Bool

	// A TRAE or Codex transcript that may need a fresh database projection on a follow tick.
	dbHistory bool

	// poll reads a source that has no transcript file to follow, bound when the watch began; nil follows f.
	poll func()
}

func NewWatch[C any](parent, ctx context.Context, cancel context.CancelFunc, id string) *Watch[C] {
	return &Watch[C]{parent: parent, ctx: ctx, cancel: cancel, id: id}
}
func (w *Watch[C]) Local() *C                { return &w.local }
func (w *Watch[C]) ID() string               { return w.id }
func (w *Watch[C]) Context() context.Context { return w.ctx }
func (w *Watch[C]) Parent() context.Context  { return w.parent }
func (w *Watch[C]) File() *transcript.File   { return w.f }
func (w *Watch[C]) Database() bool           { return w.dbHistory }
func (w *Watch[C]) Arm()                     { w.armed.Store(true) }
func (w *Watch[C]) Follow(tick func())       { w.poll = tick }
func (w *Watch[C]) Cancel()                  { w.cancel() }

type Connection[C any] interface {
	KnownSession(string) bool
	WatchFor(context.Context, string, int) error
	PumpTools(*Watch[C])
	PollCodexHistoryReply(*Watch[C], bool)
	EndLive(*Watch[C])
}

type LiveSource[C any] interface {
	PumpTools(*Watch[C])
	PumpLive(*Watch[C])
	RefreshWatchedBotmux(*Watch[C])
	RefreshCodexAppHistoryCtx(context.Context, string) error
	PollCodexHistoryReply(*Watch[C], bool)
}

const followEvery = 4

// MaxSubagentWatches bounds the subagent transcripts followed at once (a page open on one follows it, a stat on every
// tick of the watch pump and a read when it grew): sessions are few, but every subagent a person opens would be one
// more file to follow for as long as its page stays.
const MaxSubagentWatches = 16

// subagentWatches counts the followed subagent transcripts. Callers hold n.files.mu.
func subagentWatches[C any](n Output[*Watch[C]]) int {
	count := 0
	for id := range n.files.watchBook.ActiveSnapshot() {
		if _, _, sub := subagentlife.SplitID(id); sub {
			count++
		}
	}
	return count
}

// Subscribe catches up under the generation lock before arming the shared pump.
func Subscribe[C any](n Output[*Watch[C]], parent context.Context, id string, since int, dbHistory bool, source Connection[C], startPump func()) error {
	f, err := n.files.Open(id)
	if err != nil {
		if !source.KnownSession(id) {
			return err
		}
		// A session that just started has no transcript until claude writes its first line: watch once it exists,
		// sending everything written before the watch began (the phone's backlog was empty). The wait is kept in the
		// pending-watch book, so an unwatch meanwhile ends it and another watch does not start a second one (#5389).
		n.files.mu.Lock()
		if n.files.watchBook.HasActiveOrWaiting(id) {
			n.files.mu.Unlock()
			return nil
		}
		wctx, cancel := context.WithCancel(parent)
		pw := &Watch[C]{cancel: cancel, ctx: wctx, id: id, dbHistory: dbHistory}
		n.files.watchBook.SetWaiting(id, pw)
		n.files.mu.Unlock()
		go func() {
			defer func() {
				n.files.mu.Lock()
				n.files.watchBook.DeleteWaitingIf(id, pw)
				n.files.mu.Unlock()
			}()
			for i := 0; i < 120 || pw.dbHistory; i++ {
				delay := nodekit.PendingWatchDelay(i)
				select {
				case <-wctx.Done(): // unwatched, or the connection ended, before the transcript appeared
					return
				case <-time.After(delay):
				}
				if i%2 == 0 || delay >= 2*time.Second {
					source.PumpTools(pw)
				}
				f, err := n.files.Open(id)
				if err != nil {
					if pw.dbHistory && (i%2 == 0 || delay >= 2*time.Second) {
						source.PollCodexHistoryReply(pw, true)
					}
					continue
				}
				mu := n.Lock(id)
				mu.Lock()
				var catchErr error
				if _, err := f.Refresh(); err == nil {
					since, catchErr = n.CatchUp(id, f, since)
				}
				mu.Unlock()
				if catchErr != nil {
					return // replaced generation fenced it; the cleanup defer runs
				}
				// Under wctx: an unwatch that comes before this goroutine is done still cancels the watch it installs.
				_ = source.WatchFor(wctx, id, since)
				return
			}
			cancel()
		}()
		return nil
	}
	n.files.mu.Lock()
	if _, ok := n.files.watchBook.Active(id); ok {
		n.files.mu.Unlock()
		return nil
	}
	if _, _, sub := subagentlife.SplitID(id); sub && subagentWatches(n) >= MaxSubagentWatches {
		n.files.mu.Unlock()
		return fmt.Errorf("too many subagent conversations followed (%d): close one first", MaxSubagentWatches)
	}
	ctx, cancel := context.WithCancel(parent)
	w := &Watch[C]{cancel: cancel, ctx: ctx, parent: parent, id: id, f: f, dbHistory: dbHistory}
	n.files.watchBook.SetActive(id, w)
	if n.files.watchBook.StartPump() {
		go startPump()
	}
	n.files.mu.Unlock()
	context.AfterFunc(ctx, func() { Ended(n, w, source) })

	// Catch up on lines appended after the hub's last seen seq, then stream. Without a seq (the hub has not seen this
	// session since it started) the lines this Refresh appends still go out — the watch pump only pushes what
	// later Refreshes find — unless it is the first read of the file: that is the whole history, the subscriber's backlog.
	// The file is read before the answer (a local read), so what is appended after it is news for the pump, not
	// backlog; the pushes go out after the answer, under the push lock taken here. On a slow link a catch-up of
	// thousands of items is many seconds of bytes, and the hub gave up on a watch that answered only after them
	// (#13677). Pushes from a refresh wait for the catch-up behind that lock; a read of a page does not
	// (refreshForPage).
	mu := n.Lock(id)
	mu.Lock()
	readBefore := f.LastSeq() > 0
	fresh, span, refreshErr := f.RefreshSpan()
	catchUp := func() {
		defer w.armed.Store(true)
		defer mu.Unlock()
		if refreshErr == nil && ctx.Err() == nil {
			if since > 0 {
				_, _ = n.CatchUp(id, f, since)
			} else if readBefore && span.To > span.From {
				n.Push(id, fresh, span)
			}
		}
		n.live.LiveRecheck(id) // a reply Claude is showing now, after what the transcript has (livereply.go)
	}
	if n.peer == nil || parent == context.Background() {
		catchUp() // driven directly (tests, a runtime's own watch): done when it returns
		return nil
	}
	go catchUp()
	return nil
}

// pumpWatch is one tick of a watch: new transcript lines four times a second. (The watch used to read the pane's
// screen every 400 ms too, a herdr call per watched session, for a live preview no view showed; the terminal pane reads
// the screen itself.) About once a second it follows the copy the session list reads (followCopy): a stream that only
// refreshed the file it opened kept pushing an old copy while the list's rev went on with the new one (#1423).
func Tick[C any](n Output[*Watch[C]], w *Watch[C], live int, source LiveSource[C]) {
	if !w.armed.Load() || w.ctx.Err() != nil { // not caught up yet, or ended (watchEnded drops it)
		return
	}
	if w.poll != nil {
		if w.reading.CompareAndSwap(false, true) {
			go func() {
				defer w.reading.Store(false)
				w.poll()
			}()
		}
		return
	}
	w.ticks++
	if w.ticks == 1 || w.ticks%followEvery == 0 {
		source.PumpTools(w)
	}
	if w.ticks%live == 0 {
		source.PumpLive(w) // claudestatus.go
	}
	if w.reading.Load() { // still reading: this tick is skipped, as a busy ticker's was
		return
	}
	// The path is cached: a lookup and a stat, a search at most every 30 s. A file being read (Changed says true without
	// waiting for it) is followed in the goroutine that reads it, so the pump never waits for another's parse.
	follow := w.ticks%followEvery == 0
	if follow {
		source.RefreshWatchedBotmux(w)
	}
	// TRAE database changes and a Codex rollout disappearing can both require a new projection.
	refreshHistory := follow && w.dbHistory
	if !w.f.Changed() && !refreshHistory {
		if !follow || !n.files.FollowCopy(w.id, w.f) {
			return // at rest
		}
		follow = false // moved: what the new path has is read below
	}
	w.reading.Store(true)
	go func() {
		defer w.reading.Store(false)
		var historyErr error
		if refreshHistory {
			historyErr = source.RefreshCodexAppHistoryCtx(w.ctx, w.id)
		}
		if follow {
			n.files.FollowCopy(w.id, w.f)
		}
		// Publish the final transcript before the live history preview is cleared.
		if err := n.Refresh(w.id, w.f); refreshHistory {
			source.PollCodexHistoryReply(w, err == nil && historyErr == nil)
		}
	}()
}

// watchEnded: the watch's context ended (session.unwatch, or its hub connection closed). Drop the entry so the session
// is not left looking watched: a watch that ended with its connection has nobody to send to, and an unwatch for it
// never comes. Only drop our own: after an unwatch, a new watch may already hold the id, and deleting it would silently
// stop that stream. A status line that was out ends with null (claudestatus.go).
func Ended[C any](n Output[*Watch[C]], w *Watch[C], source Connection[C]) {
	n.files.mu.Lock()
	n.files.watchBook.DeleteActiveIf(w.id, w)
	n.files.mu.Unlock()
	source.EndLive(w)
}
