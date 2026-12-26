package platform

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Questions are what the checks of one Start card ask the user's computers about where a task will run and with what.
// Such a question goes on when the waiting ends. The answer to one about how a computer is set up is kept for the next
// check of the card (keptFor), and everyone who needs it waits for the same one, so a slow computer is not asked it again.
type Questions struct {
	mu    sync.Mutex
	sent  map[string]*question
	count int
}

const (
	// answerKept is how long an answer serves the card's next check.
	answerKept = time.Minute
	// lastMoment is what a question still gets when the check's time is over: enough for a computer that is well, so that
	// one computer's silence does not make the others look silent too. All of them together get at most lastMoments.
	lastMoment  = 250 * time.Millisecond
	lastMoments = time.Second
	// questionLimit ends a question that nobody waits for any more: the longest that one of a card's questions had.
	questionLimit = 15 * time.Second
)

// timed: a check waits for the answer no longer than its time. Any other question, such as one to the hub or a real
// request to a model, keeps its own limit and is not kept.
func timed(method string) bool {
	if shared(method) || method == assistantwire.DeviceClaudeSettings || method == "launchers.own_service" {
		return true
	}
	area, _, _ := strings.Cut(strings.TrimPrefix(method, "task."), ".")
	return slices.Contains([]string{"worktree", "workspace", "workspaces", "git", "fs"}, area)
}

// shared: everyone who asks the same in a card's checks gets one answer, for answerKept. It says how a computer is set up.
// Its launchers and their models are asked for again before that when the assistant hears that they changed (AsOf). Where a
// folder is and which repository it is in it does not hear of, so a start asks that once more beside its check (Kept, Forget, Renew). The
// scratch folder is the task's own. All that decides which worktree a task gets or is confirmed for (git.status,
// worktree.prepare, the naming) is asked each time, and so are Claude Code's settings.
func shared(method string) bool {
	switch method {
	case assistantwire.DeviceLaunchersList, assistantwire.DeviceLaunchersModels, "worktree.status", "workspace.resolve", nodeproto.MethodWorkspaceScratchPrepare:
		return true
	}
	return ofOneCheck(method)
}

// ofOneCheck: the answer serves the check that asked for it and what follows in the same request (NextStep), and the next
// check asks again. Which accounts of Antigravity there are decides where a task starts, and what a card is confirmed for is
// what really starts: so whoever looks at a task once more, with no time left to ask, goes by the same accounts.
func ofOneCheck(method string) bool { return method == assistantwire.AgyProfilesListRPC }

type question struct {
	done chan struct{} // closed with raw and err set
	raw  json.RawMessage
	err  error
	at   time.Time // when it was answered
}

// checkClock is one check's time: it waits for computers until end, and for answers it can do without for extra in all.
type checkClock struct {
	check int64 // names the check, also in what follows it (NextStep)
	end   time.Time
	extra time.Duration

	mu       sync.Mutex
	extraEnd time.Time
	owed     bool     // an extra answer was not waited for to its end
	missed   []string // computers that did not say in time something that the check needs
	passed   []string // those among them that get no more time (PassOver)
}

var checks atomic.Int64

type (
	questionsKey struct{}
	clockKey     struct{}
	extraKey     struct{}
	revisionKey  struct{}
	lastKey      struct{} // the wait is a last moment
	ageKey       struct{} // a *time.Duration: Ask writes down how old the answer is
)

// WithQuestions is ctx for a check that asks through q and waits for computers until limit is over, and for answers it
// can do without (Extra) no longer than extra in all. The context itself goes on: only the waiting ends (InTime).
func WithQuestions(ctx context.Context, q *Questions, limit, extra time.Duration) context.Context {
	return context.WithValue(context.WithValue(ctx, questionsKey{}, q), clockKey{}, &checkClock{check: checks.Add(1), end: time.Now().Add(limit), extra: extra})
}

// NextStep is ctx for what follows a check in the same request, with a clock of its own. An extra answer that the check
// went without is not waited for then either.
func NextStep(ctx context.Context, limit, extra time.Duration) context.Context {
	if !InCheck(ctx) {
		return ctx
	}
	if Owed(ctx) {
		extra = 0
	}
	return context.WithValue(ctx, clockKey{}, &checkClock{check: clockOf(ctx).check, end: time.Now().Add(limit), extra: extra})
}

func clockOf(ctx context.Context) *checkClock {
	c, _ := ctx.Value(clockKey{}).(*checkClock)
	return c
}

// InCheck: ctx belongs to a check whose time is running.
func InCheck(ctx context.Context) bool { return clockOf(ctx) != nil }

// InTime is ctx for waiting for machine: in a check it ends when the check may wait no longer. A question that comes at
// the end or later gets a last moment. A computer that was passed over gets no time, only what is kept of its answers.
// Whoever waits says how it ended (Waited).
func InTime(ctx context.Context, machine string) (context.Context, context.CancelFunc) {
	c := clockOf(ctx)
	if c == nil {
		return ctx, func() {}
	}
	c.mu.Lock()
	passed := slices.Contains(c.passed, machine)
	c.mu.Unlock()
	left := time.Until(c.end)
	switch {
	case passed:
		left = 0
	case left < lastMoment:
		left = min(lastMoment, time.Until(c.end.Add(lastMoments)))
		ctx = context.WithValue(ctx, lastKey{}, true)
	}
	return context.WithTimeout(ctx, left)
}

// Waited says how the wait for machine under ctx (InTime) ended. When it was for want of time, the computer did not
// answer: the check names it, and passes it over if it had its last moment. An answer that the check can do without may
// still change it (Owed).
func Waited(ctx context.Context, machine string, err error) {
	c := clockOf(ctx)
	if c == nil || !errors.Is(err, context.DeadlineExceeded) {
		return
	}
	if extra, _ := ctx.Value(extraKey{}).(bool); extra {
		Owe(ctx)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.missed = add(c.missed, machine); ctx.Value(lastKey{}) != nil {
		c.passed = add(c.passed, machine)
	}
}

// Missed: machine did not say in time something that the check needs.
func Missed(ctx context.Context, machine string) bool {
	return slices.Contains(Unanswered(ctx), machine)
}

// PassOver says that the check no longer waits for machine, which did not answer in the time it had.
func PassOver(ctx context.Context, machine string) {
	if c := clockOf(ctx); c != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.missed, c.passed = add(c.missed, machine), add(c.passed, machine)
	}
}

func add(list []string, name string) []string {
	if slices.Contains(list, name) {
		return list
	}
	return append(list, name)
}

// Unanswered are the computers that the check that ctx belongs to waited for in vain, sorted.
func Unanswered(ctx context.Context) []string {
	c := clockOf(ctx)
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Sorted(slices.Values(c.missed))
}

// Unhurried is ctx without a check's clock: for a read that others may join, who have not that little time.
func Unhurried(ctx context.Context) context.Context {
	if !InCheck(ctx) {
		return ctx
	}
	return context.WithValue(context.WithValue(ctx, clockKey{}, (*checkClock)(nil)), extraKey{}, false)
}

// AsOf is ctx for a question whose answer holds only for revision, so that one asked before a change does not answer for
// the time after it. It is ctx itself when the question goes through no check's Questions.
func AsOf(ctx context.Context, revision func() string) context.Context {
	if q, _ := ctx.Value(questionsKey{}).(*Questions); q == nil {
		return ctx
	}
	return context.WithValue(ctx, revisionKey{}, revision())
}

// Extra bounds the wait for an answer by limit, as context.WithTimeout. In a check, it is an answer that the check can do
// without: all of them together get the check's extra time, from the first one on.
func Extra(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	if left, checking := ExtraLeft(ctx); checking {
		limit = min(limit, left)
		ctx = context.WithValue(ctx, extraKey{}, true)
	}
	return context.WithTimeout(ctx, limit)
}

// ExtraLeft is how long a check still waits for extra answers, which starts with the first look; false outside a check.
func ExtraLeft(ctx context.Context) (time.Duration, bool) {
	c := clockOf(ctx)
	if c == nil {
		return 0, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.extraEnd.IsZero() {
		c.extraEnd = time.Now().Add(c.extra)
		if c.end.Before(c.extraEnd) {
			c.extraEnd = c.end
		}
	}
	return time.Until(c.extraEnd), true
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
func Ask(ctx context.Context, machine, method string, params, out any, ask func(ctx context.Context, machine, method string, params, out any) error) (asked bool, err error) {
	q, _ := ctx.Value(questionsKey{}).(*Questions)
	if q == nil || !timed(method) {
		return false, nil
	}
	body, err := json.Marshal(params)
	if err != nil {
		return true, err
	}
	extra, _ := ctx.Value(extraKey{}).(bool)
	late := ctx.Err() != nil && !extra // whoever asks has no time left of their own: that says nothing of the computer
	ctx, cancel := InTime(ctx, machine)
	defer cancel()
	defer func() {
		if !late {
			Waited(ctx, machine, err)
		}
	}()
	key := questionKey(ctx, machine, method, body)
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
			return true, ctx.Err()
		}
		it = &question{done: make(chan struct{})}
		if q.sent == nil {
			q.sent = map[string]*question{}
		}
		q.sent[key] = it
		go q.send(context.WithValue(Unhurried(context.WithoutCancel(ctx)), questionsKey{}, (*Questions)(nil)), key, it, machine, method, params, ask)
	}
	q.mu.Unlock()
	select {
	case <-it.done:
	default:
		select {
		case <-it.done:
		case <-ctx.Done():
			return true, ctx.Err()
		}
	}
	if age, _ := ctx.Value(ageKey{}).(*time.Duration); age != nil && it.err == nil {
		*age = time.Since(it.at)
	}
	if it.err != nil || out == nil || len(it.raw) == 0 {
		return true, it.err
	}
	return true, json.Unmarshal(it.raw, out)
}

func questionKey(ctx context.Context, machine, method string, body []byte) string {
	revision, _ := ctx.Value(revisionKey{}).(string)
	if c := clockOf(ctx); c != nil && ofOneCheck(method) {
		revision += "\x00" + strconv.FormatInt(c.check, 10)
	}
	return machine + "\x00" + method + "\x00" + string(body) + "\x00" + revision
}

// Kept: the check that ctx belongs to has an answer to this question from before, and will not ask it. at is when it came.
func Kept(ctx context.Context, machine, method string, params any) (at time.Time, ok bool) {
	q, _ := ctx.Value(questionsKey{}).(*Questions)
	body, err := json.Marshal(params)
	if q == nil || err != nil {
		return time.Time{}, false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	it := q.sent[questionKey(ctx, machine, method, body)]
	if it == nil || !it.over() || time.Since(it.at) >= answerKept {
		return time.Time{}, false
	}
	return it.at, true
}

// Forget drops the answer that Kept speaks of, or will speak of once it has come.
func Forget(ctx context.Context, machine, method string, params any) {
	q, _ := ctx.Value(questionsKey{}).(*Questions)
	body, err := json.Marshal(params)
	if q == nil || err != nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.sent, questionKey(ctx, machine, method, body))
}

// Renew keeps answer, which has just come, in place of the one that Kept speaks of.
func Renew(ctx context.Context, machine, method string, params, answer any) {
	q, _ := ctx.Value(questionsKey{}).(*Questions)
	body, err := json.Marshal(params)
	raw, bad := json.Marshal(answer)
	if q == nil || err != nil || bad != nil {
		return
	}
	it := &question{done: make(chan struct{}), raw: raw, at: time.Now()}
	close(it.done)
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.sent == nil {
		q.sent = map[string]*question{}
	}
	q.sent[questionKey(ctx, machine, method, body)] = it
}

func (q *Questions) send(ctx context.Context, key string, it *question, machine, method string, params any, ask func(context.Context, string, string, any, any) error) {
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
	err = ask(ctx, machine, method, params, &raw)
}

func (it *question) over() bool {
	select {
	case <-it.done:
		return true
	default:
		return false
	}
}
