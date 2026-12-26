package platform

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Questions are what the checks of one Start card ask the user's computers about where a task will run and with what.
// Such a question goes on when the waiting ends. The answer to one about how a computer is set up (shared) is kept for the
// next check of the card, and everyone who needs it waits for the same one, so a slow computer is not asked it again.
type Questions struct {
	mu    sync.Mutex
	sent  map[string]*question
	count int
}

const (
	// answerKept is how long an answer serves the card's next check.
	answerKept = time.Minute
	// lastMoment is what a question still gets when the check's time is over: enough for an answer that is kept or for a
	// computer that is well, so that one computer's silence does not make the others look silent too.
	lastMoment = 250 * time.Millisecond
	// questionLimit ends a question that nobody waits for any more: the longest that one of a card's questions had.
	questionLimit = 15 * time.Second
)

// timed: a check waits for the answer no longer than its time. Any other question, such as one to the hub or a real
// request to a model, keeps its own limit and is not kept.
func timed(method string) bool {
	return shared(method) || method == assistantwire.DeviceClaudeSettings || method == "fs.stat" ||
		strings.HasPrefix(method, "worktree.") || strings.HasPrefix(method, "workspace.")
}

// shared: the answer says how a computer is set up. Claude Code's settings are left out: the assistant does not hear when
// they change. The scratch folder is the task's own.
func shared(method string) bool {
	switch method {
	case assistantwire.DeviceLaunchersList, assistantwire.DeviceLaunchersModels, "worktree.status", "workspace.resolve", nodeproto.MethodWorkspaceScratchPrepare:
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
	owed     bool     // an extra answer was not waited for to its end
	silent   []string // computers that did not answer something else in time (Silent)
}

type (
	questionsKey struct{}
	clockKey     struct{}
	extraKey     struct{}
	revisionKey  struct{}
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

// InTime is ctx for waiting for machine: in a check it ends when the check may wait no longer, after the last moment
// that every question gets. A computer that was silent before gets only that moment.
func InTime(ctx context.Context, machine string) (context.Context, context.CancelFunc) {
	c := clockOf(ctx)
	if c == nil {
		return ctx, func() {}
	}
	left := time.Until(c.end)
	c.mu.Lock()
	if slices.Contains(c.silent, machine) {
		left = 0
	}
	c.mu.Unlock()
	return context.WithTimeout(ctx, max(left, lastMoment))
}

// Silent says that the check no longer waits for machine, which did not answer in time.
func Silent(ctx context.Context, machine string) {
	if c := clockOf(ctx); c != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		if !slices.Contains(c.silent, machine) {
			c.silent = append(c.silent, machine)
		}
	}
}

// Unhurried is ctx without a check's clock: for a read that others may join, who have not that little time.
func Unhurried(ctx context.Context) context.Context {
	if !InCheck(ctx) {
		return ctx
	}
	return context.WithValue(context.WithValue(ctx, clockKey{}, (*checkClock)(nil)), extraKey{}, false)
}

// AsOf is ctx for a question whose answer holds only for revision, so that one asked before a change does not answer for
// the time after it.
func AsOf(ctx context.Context, revision string) context.Context {
	return context.WithValue(ctx, revisionKey{}, revision)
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

// Ask puts a question to machine through the check that ctx belongs to; ask sends it. false: ctx belongs to no check, or
// the question is not one that a check bounds (timed), and nothing was asked.
func Ask(ctx context.Context, machine, method string, params, out any, ask func(ctx context.Context, machine, method string, params, out any) error) (bool, error) {
	q, _ := ctx.Value(questionsKey{}).(*Questions)
	if q == nil || !timed(method) {
		return false, nil
	}
	body, err := json.Marshal(params)
	if err != nil {
		return true, err
	}
	ctx, cancel := InTime(ctx, machine)
	defer cancel()
	revision, _ := ctx.Value(revisionKey{}).(string)
	key := machine + "\x00" + method + "\x00" + string(body) + "\x00" + revision
	extra, _ := ctx.Value(extraKey{}).(bool)
	over := false // the check's time
	if c := clockOf(ctx); c != nil {
		over = !time.Now().Before(c.end)
	}
	late := func() (bool, error) {
		if extra {
			Owe(ctx)
		}
		return true, cmp.Or(ctx.Err(), context.DeadlineExceeded)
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
		if ctx.Err() != nil || over && q.waitsFor(machine) { // too late to ask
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
	if over && it.needed && !it.over() { // waited for already
		q.mu.Unlock()
		return late()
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
	defer rpc.CatchHandlerPanic(method, &err)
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

// waitsFor: machine has not answered yet something that a check needs. The caller holds mu.
func (q *Questions) waitsFor(machine string) bool {
	for _, it := range q.sent {
		if it.machine == machine && it.needed && !it.over() {
			return true
		}
	}
	return false
}

// WaitsFor: machine has not answered yet something that the check that ctx belongs to needs.
func WaitsFor(ctx context.Context, machine string) bool {
	q, _ := ctx.Value(questionsKey{}).(*Questions)
	if q == nil {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.waitsFor(machine)
}

// Unanswered are the computers that the check that ctx belongs to waited for with something it needs, and in vain, sorted.
func (q *Questions) Unanswered(ctx context.Context) []string {
	var out []string
	if c := clockOf(ctx); c != nil {
		c.mu.Lock()
		out = slices.Clone(c.silent)
		c.mu.Unlock()
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, it := range q.sent {
		if it.needed && !it.over() {
			out = append(out, it.machine)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
