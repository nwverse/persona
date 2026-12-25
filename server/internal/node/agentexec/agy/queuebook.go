package agy

import (
	"context"
	"slices"
	"time"
)

// QueueBookDeps supplies the node-local watch factory, pane screen reader and
// session notification the queue state machine needs. The node keeps the
// agyQueues map and its mutex; this package only runs the bookkeeping rules.
type queueBookDeps struct {
	Now        func() time.Time
	PollEvery  func() time.Duration
	CheckWatch func(item QueueBookItem, id, pane string) bool
	NewItem    func(text string, watch any, at time.Time) QueueBookItem
	ReadPane   func(ctx context.Context, pane string) (string, error)
	ParseLines func(screen string) []string
	Notify     func()
}

// QueueBookDeps is the exported alias for the dependency port.
type QueueBookDeps = queueBookDeps

// QueueBookItem is one tracked prompt the bookkeeping can read text from.
type QueueBookItem interface {
	Text() string
}

// QueueBookPane is the pane queue record the state machine mutates. The node
// adapter implements it over its unexported-field agyPaneQueue type.
type QueueBookPane interface {
	MatchesConversation(conversation string) bool
	Session() string
	SetSession(id string)
	Conversation() string
	SetConversation(conversation string)
	Tracked() []QueueBookItem
	SetTracked(items []QueueBookItem)
	ScreenQueued() []string
	SetScreenQueued(lines []string)
	ScreenAt() time.Time
	SetScreenAt(at time.Time)
	ScreenGen() uint64
	SetScreenGen(gen uint64)
	Reading() bool
	SetReading(reading bool)
	Repoll() bool
	SetRepoll(repoll bool)
}

// QueueBook guards the pane map and resolves pane records. The node adapter
// implements it over agyQueues and its mutex.
type QueueBook interface {
	Lock()
	Unlock()
	PaneLocked(pane, id, conversation string) QueueBookPane
	CurrentPane(pane string) QueueBookPane
	EachPane(yield func(pane string, p QueueBookPane))
	DeletePane(pane string)
}

func queueBookCombine(p QueueBookPane) []string {
	return CombineItems(p.Tracked(), p.ScreenQueued(), QueueBookItem.Text)
}

// QueueBookRecord appends a prompt accepted into agy's TUI queue while busy and
// optionally replaces the pane's screen preview snapshot.
func QueueBookRecord(d QueueBookDeps, q QueueBook, pane, id, conversation, text string, watch any, screenLines []string) {
	if pane == "" {
		return
	}
	q.Lock()
	defer q.Unlock()
	p := q.PaneLocked(pane, id, conversation)
	p.SetTracked(append(p.Tracked(), d.NewItem(text, watch, d.Now())))
	if screenLines != nil {
		p.SetScreenQueued(slices.Clone(screenLines))
		p.SetScreenAt(d.Now())
		p.SetScreenGen(p.ScreenGen() + 1)
		p.SetRepoll(false)
	}
}

// QueueBookItemsFor returns the currently queued messages for a busy pane,
// pruning tracked prompts already consumed in transcript.jsonl and scheduling
// a background screen poll without blocking the session list.
func QueueBookItemsFor(d QueueBookDeps, q QueueBook, pane, id, conversation string) []string {
	if pane == "" {
		return nil
	}
	q.Lock()
	p := q.PaneLocked(pane, id, conversation)
	trackedSnap := p.Tracked()
	q.Unlock()

	// Check transcript consumption outside the book lock because watch.took reads the transcript file.
	var consumed []QueueBookItem
	for _, item := range trackedSnap {
		if d.CheckWatch(item, id, pane) {
			consumed = append(consumed, item)
		}
	}

	q.Lock()
	defer q.Unlock()
	cur := q.CurrentPane(pane)
	if cur != p {
		if cur != nil && cur.MatchesConversation(conversation) {
			return queueBookCombine(cur)
		}
		return nil
	}
	needPollNow := false
	if len(consumed) > 0 {
		consumedSet := make(map[QueueBookItem]bool, len(consumed))
		for _, item := range consumed {
			consumedSet[item] = true
		}
		kept := make([]QueueBookItem, 0, len(p.Tracked()))
		var removed []QueueBookItem
		for _, item := range p.Tracked() {
			if consumedSet[item] {
				removed = append(removed, item)
			} else {
				kept = append(kept, item)
			}
		}
		p.SetTracked(kept)
		if len(removed) > 0 {
			// Drop matching stale screen previews immediately so a consumed prompt does not flash back before the next poll.
			if len(p.ScreenQueued()) > 0 {
				screen := p.ScreenQueued()
				for _, item := range removed {
					for i, preview := range screen {
						if PreviewMatchesText(preview, item.Text()) {
							screen = slices.Delete(screen, i, i+1)
							break
						}
					}
				}
				p.SetScreenQueued(screen)
			}
			p.SetScreenGen(p.ScreenGen() + 1)
			needPollNow = true
		}
	}

	if needPollNow && p.Reading() {
		p.SetRepoll(true)
	}
	if !p.Reading() && (needPollNow || p.ScreenAt().IsZero() || d.Now().Sub(p.ScreenAt()) >= d.PollEvery()) {
		p.SetReading(true)
		p.SetRepoll(false)
		p.SetScreenAt(d.Now())
		gen := p.ScreenGen()
		go QueueBookPoll(d, q, pane, p, gen)
	}
	return queueBookCombine(p)
}

// QueueBookPoll reads one busy pane's screen, merges the queued previews, and
// schedules one repoll when the pane requested it while reading.
func QueueBookPoll(d QueueBookDeps, q QueueBook, pane string, p QueueBookPane, gen uint64) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	screen, err := d.ReadPane(ctx, pane)
	cancel()

	var lines []string
	if err == nil {
		lines = d.ParseLines(screen)
	}

	q.Lock()
	var changed, repoll bool
	var nextGen uint64
	if q.CurrentPane(pane) == p {
		if err == nil && p.ScreenGen() == gen {
			before := queueBookCombine(p)
			p.SetScreenQueued(lines)
			after := queueBookCombine(p)
			changed = !slices.Equal(before, after)
		}
		if p.Repoll() {
			p.SetRepoll(false)
			p.SetScreenAt(d.Now())
			nextGen = p.ScreenGen()
			repoll = true
		} else {
			p.SetReading(false)
		}
	}
	q.Unlock()

	if repoll {
		go QueueBookPoll(d, q, pane, p, nextGen)
	}
	if changed {
		d.Notify()
	}
}

// QueueBookHas reports whether the pane (or any pane for id) currently tracks
// queued messages.
func QueueBookHas(q QueueBook, id, pane, conversation string) bool {
	q.Lock()
	defer q.Unlock()
	if pane != "" {
		if p := q.CurrentPane(pane); p != nil && (id == "" || p.Session() == "" || p.Session() == id) && p.MatchesConversation(conversation) && (len(p.Tracked()) > 0 || len(p.ScreenQueued()) > 0) {
			return true
		}
	}
	if id != "" {
		found := false
		q.EachPane(func(_ string, p QueueBookPane) {
			if !found && p.Session() == id && p.MatchesConversation(conversation) && (len(p.Tracked()) > 0 || len(p.ScreenQueued()) > 0) {
				found = true
			}
		})
		return found
	}
	return false
}

// QueueBookClear drops the pane entry and every entry whose session is id.
func QueueBookClear(q QueueBook, id, pane string) {
	q.Lock()
	defer q.Unlock()
	if pane != "" {
		q.DeletePane(pane)
	}
	if id != "" {
		q.EachPane(func(key string, p QueueBookPane) {
			if p.Session() == id {
				q.DeletePane(key)
			}
		})
	}
}

// QueueBookForget removes panes that are not live and are not currently being
// read by a background poll.
func QueueBookForget(q QueueBook, live map[string]bool) {
	q.Lock()
	defer q.Unlock()
	q.EachPane(func(pane string, p QueueBookPane) {
		if !live[pane] && !p.Reading() {
			q.DeletePane(pane)
		}
	})
}
