package platform

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

// Questions are what the checks of one Start card ask the user's computers. A question about how a computer is set up
// (shared) is sent once and everyone who needs it waits for that answer, each as long as they would have. It goes on when
// the waiting ends, and its answer is kept for the next check of the card, so a slow computer is not asked everything
// again. Any other question, such as what an agent does now, is asked each time.
type Questions struct {
	mu    sync.Mutex
	sent  map[string]*question
	count int
}

const (
	// answerKept is how long an answer serves the card's next check.
	answerKept = time.Minute
	// questionLimit ends a question that nobody waits for any more: the longest that one of a card's questions had.
	questionLimit = 15 * time.Second
)

// shared: the answer says how a computer is set up, and holds for a minute. The scratch folder is the task's own.
func shared(method string) bool {
	switch method {
	case assistantwire.DeviceLaunchersList, assistantwire.DeviceLaunchersModels, assistantwire.DeviceClaudeSettings,
		"worktree.status", "workspace.resolve", nodeproto.MethodWorkspaceScratchPrepare:
		return true
	}
	return false
}

type question struct {
	machine string
	needed  bool          // someone waited who cannot do without it (Extra)
	done    chan struct{} // closed with raw and err set
	raw     json.RawMessage
	err     error
	at      time.Time // when it was answered
}

// checkClock is one check's time: it waits for computers until end, and for answers it can do without for extra in all.
type checkClock struct {
	end   time.Time
	extra time.Duration

	mu       sync.Mutex
	extraEnd time.Time
	owed     bool // an extra answer was not waited for to its end
}

type (
	questionsKey struct{}
	clockKey     struct{}
	extraKey     struct{}
)

// WithQuestions is ctx for a check that asks through q and waits for computers until limit is over, and for answers it
// can do without (Extra) no longer than extra in all. The context itself goes on: only the waiting ends (InTime).
func WithQuestions(ctx context.Context, q *Questions, limit, extra time.Duration) context.Context {
	return context.WithValue(context.WithValue(ctx, questionsKey{}, q), clockKey{}, &checkClock{end: time.Now().Add(limit), extra: extra})
}

func clockOf(ctx context.Context) *checkClock {
	c, _ := ctx.Value(clockKey{}).(*checkClock)
	return c
}

// InCheck: ctx belongs to a check whose time is running.
func InCheck(ctx context.Context) bool { return clockOf(ctx) != nil }

// InTime is ctx for waiting for a computer: in a check it ends when the check may wait no longer.
func InTime(ctx context.Context) (context.Context, context.CancelFunc) {
	if c := clockOf(ctx); c != nil {
		return context.WithDeadline(ctx, c.end)
	}
	return ctx, func() {}
}

// Unhurried is ctx without a check's clock: for a read that others may join, who have not that little time.
func Unhurried(ctx context.Context) context.Context {
	if !InCheck(ctx) {
		return ctx
	}
	return context.WithValue(context.WithValue(ctx, clockKey{}, (*checkClock)(nil)), extraKey{}, false)
}

// Extra bounds the wait for an answer by limit, as context.WithTimeout. In a check, it is an answer that the check can do
// without: all of them together get the check's extra time, from the first one on.
func Extra(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	if c := clockOf(ctx); c != nil {
		c.mu.Lock()
		if c.extraEnd.IsZero() {
			c.extraEnd = time.Now().Add(c.extra)
		}
		limit = min(limit, time.Until(c.extraEnd))
		c.mu.Unlock()
		ctx = context.WithValue(ctx, extraKey{}, true)
	}
	return context.WithTimeout(ctx, limit)
}

// ExtraLeft is how long a check still waits for extra answers; false outside a check.
func ExtraLeft(ctx context.Context) (time.Duration, bool) {
	c := clockOf(ctx)
	if c == nil {
		return 0, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.extraEnd.IsZero() {
		return min(c.extra, time.Until(c.end)), true
	}
	return min(time.Until(c.extraEnd), time.Until(c.end)), true
}

// Owe says that the check goes on without an extra answer that is still to come.
func Owe(ctx context.Context) {
	if c := clockOf(ctx); c != nil {
		c.mu.Lock()
		c.owed = true
		c.mu.Unlock()
	}
}

// Owed: an extra answer may still come that the check did not wait for.
func Owed(ctx context.Context) bool {
	c := clockOf(ctx)
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.owed
}

// Ask puts a question to machine through the check that ctx belongs to; ask sends it. false: ctx belongs to no check, and
// nothing was asked.
func Ask(ctx context.Context, machine, method string, params, out any, ask func(ctx context.Context, machine, method string, params, out any) error) (bool, error) {
	q, _ := ctx.Value(questionsKey{}).(*Questions)
	if q == nil {
		return false, nil
	}
	ctx, cancel := InTime(ctx)
	defer cancel()
	body, err := json.Marshal(params)
	if err != nil {
		return true, err
	}
	key := machine + "\x00" + method + "\x00" + string(body)
	extra, _ := ctx.Value(extraKey{}).(bool)
	late := func() (bool, error) {
		if extra {
			Owe(ctx)
		}
		return true, ctx.Err()
	}
	q.mu.Lock()
	if q.count++; !shared(method) {
		key += "\x00" + strconv.Itoa(q.count)
	}
	for k, old := range q.sent {
		if old.over() && time.Since(old.at) >= answerKept {
			delete(q.sent, k)
		}
	}
	it := q.sent[key]
	if it == nil {
		if ctx.Err() != nil { // too late to ask
			q.mu.Unlock()
			return late()
		}
		it = &question{machine: machine, done: make(chan struct{})}
		if q.sent == nil {
			q.sent = map[string]*question{}
		}
		q.sent[key] = it
		go q.send(context.WithValue(Unhurried(context.WithoutCancel(ctx)), questionsKey{}, (*Questions)(nil)), key, it, method, params, ask)
	}
	it.needed = it.needed || !extra
	q.mu.Unlock()
	select {
	case <-it.done:
	default:
		select {
		case <-it.done:
		case <-ctx.Done():
			return late()
		}
	}
	if it.err != nil || out == nil || len(it.raw) == 0 {
		return true, it.err
	}
	return true, json.Unmarshal(it.raw, out)
}

func (q *Questions) send(ctx context.Context, key string, it *question, method string, params any, ask func(context.Context, string, string, any, any) error) {
	ctx, cancel := context.WithTimeout(ctx, questionLimit)
	defer cancel()
	raw, err := json.RawMessage(nil), errors.New("the question to the computer did not end")
	defer func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		it.raw, it.err, it.at = raw, err, time.Now()
		if err != nil || !shared(method) {
			delete(q.sent, key) // the next one asks again
		}
		close(it.done)
	}()
	err = ask(ctx, it.machine, method, params, &raw)
}

func (it *question) over() bool {
	select {
	case <-it.done:
		return true
	default:
		return false
	}
}

// Unanswered are the computers that a check still waits for with something it needs, sorted.
func (q *Questions) Unanswered() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	var out []string
	for _, it := range q.sent {
		if it.needed && !it.over() && !slices.Contains(out, it.machine) {
			out = append(out, it.machine)
		}
	}
	slices.Sort(out)
	return out
}
