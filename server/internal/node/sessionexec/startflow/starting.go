package startflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sort"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/keyqueue"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Starting a session in the background (docs/protocol/protocol.md "New session"). Opening a herdr tab and waiting for claude's
// input box takes seconds (minutes behind a slow ~/.zshrc on a busy machine, or a trust dialog), so `session.start` with async
// answers right away with the session as it will be (id, directory, launcher) and starts it after. Until then the
// session is listed as idle with `starting` (not a turn: nothing is timed or pushed), its chat is empty instead of an error, and messages sent to it wait
// for claude to be ready and then go in, in order. A start that fails stays listed for a while with its error, and
// the messages waiting on it get that error.

const startFailedFor = 10 * time.Minute

type startRec struct {
	done    chan struct{}
	cancel  context.CancelFunc // nil for a record without an async worker
	session proto.Session      // what is listed while it starts
	view    LaunchView
	spec    Job // what it was asked to start (startAsyncIn), for start.continue to start again
	err     error
	ended   time.Time
	tabID   string // the herdr tab, once made
	tabName string // a name that came before the tab
}

// State belongs to one connection. Operation ids and workspaces have their
// own queues. Never hold the asynchronous log mutex while waiting on either.
type State struct {
	ops        sessionexec.StartOps
	workspaces keyqueue.Queue
	recent     sessionexec.RecentStarts
	uncertain  sessionexec.RecentStarts
	freshForks map[string]bool
	kept       map[string]keptStart
	mu         sync.Mutex
	m          map[string]*startRec
	stopped    bool
	running    sync.WaitGroup // the start workers and their initial session-list notifications
}

// get returns the live start or recent failure, removing a failure once its display window has elapsed.
func (l *State) get(id string) *startRec {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lookup(id)
}

func (l *State) lookup(id string) *startRec {
	r := l.m[id]
	if r != nil && !r.ended.IsZero() && time.Since(r.ended) > startFailedFor {
		delete(l.m, id)
		return nil
	}
	return r
}

// recovered forgets a failed start after an explicit resume has found or started the agent.
// Pending starts keep their channel: messages must still wait for them to finish.
func (l *State) Recovered(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if r := l.m[id]; r != nil && !r.ended.IsZero() && r.err != nil {
		delete(l.m, id)
	}
}

func (l *State) add(id string, r *startRec) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped {
		return errors.New("node is shutting down")
	}
	if l.lookup(id) != nil {
		return fmt.Errorf("session %s is already starting", id)
	}
	if l.m == nil {
		l.m = map[string]*startRec{}
	}
	for k, old := range l.m { // failed ones are shown for a while
		if !old.ended.IsZero() && time.Since(old.ended) > startFailedFor {
			delete(l.m, k)
		}
	}
	l.m[id] = r
	if r.cancel != nil {
		l.running.Add(2)
	}
	return nil
}

// restart swaps the failed start of id, failed, for r, a start of it again under the same id, in one step: the session
// is listed as starting again and the messages sent to it from now on wait for r, not failed's error. Refused when
// the record of id is no longer failed (another restart took it, it expired) or the node is shutting down.
func (l *State) restart(id string, failed, r *startRec) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped {
		return errors.New("node is shutting down")
	}
	if cur := l.m[id]; cur == nil || cur != failed || cur.ended.IsZero() || cur.err == nil || time.Since(cur.ended) > startFailedFor {
		return ErrStartNotWaiting
	}
	l.m[id] = r
	if r.cancel != nil {
		l.running.Add(2)
	}
	return nil
}

// failed is id's failed start with what it listed (its session as it stands, copied under the lock) while it is
// shown; nil when id has no start or one that has not failed.
func (l *State) Failed(id string) (*startRec, proto.Session) {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.m[id]
	if r == nil || r.ended.IsZero() || r.err == nil || time.Since(r.ended) > startFailedFor {
		return nil, proto.Session{}
	}
	s := r.session
	s.StartErrorArgs = maps.Clone(s.StartErrorArgs)
	return r, s
}

// close cancels unfinished starts and joins all their work before the node's hosts and state are torn down.
// Admission and WaitGroup.Add share the lock, so a request still returning as the connection closes cannot add
// work after the wait starts. Calling close again is safe.
func (l *State) Close() {
	l.mu.Lock()
	l.stopped = true
	var cancel []context.CancelFunc
	for _, r := range l.m {
		if r.cancel != nil {
			cancel = append(cancel, r.cancel)
		}
	}
	l.mu.Unlock()
	for _, stop := range cancel {
		stop()
	}
	l.running.Wait()
}

// finish records how the start went: a started session is listed by herdr from now on, a failed one keeps its entry.
func (l *State) finish(id string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.m[id]
	if r == nil {
		return
	}
	r.err, r.ended = err, time.Now()
	if err == nil {
		delete(l.m, id)
	} else {
		r.session.Starting = false
		r.session.Status = proto.StatusOffline
		r.session.StartError = err.Error()
		r.session.UpdatedAt = r.ended.UTC() // when it failed
		// A coded refusal keeps its code and details, which the hub words in the user's language and the apps offer
		// the remedy of (#1642); the rest is text.
		var re *rpc.Error
		if errors.As(err, &re) && re.Code != "" {
			r.session.StartErrorCode = re.Code
			r.session.StartErrorArgs = refusalArgs(re.Data)
		}
	}
	close(r.done)
}

// refusalArgs are a refusal's details that are text, but whether it was delivered (a start delivers nothing).
func refusalArgs(data json.RawMessage) map[string]string {
	var m map[string]json.RawMessage
	if len(data) == 0 || json.Unmarshal(data, &m) != nil {
		return nil
	}
	out := map[string]string{}
	for k, v := range m {
		var s string
		if len(v) > 0 && v[0] == '"' && json.Unmarshal(v, &s) == nil && k != "delivered" {
			out[k] = s
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// wait blocks while the session is starting and returns the start's error, if it failed.
func (l *State) Wait(ctx context.Context, id string) error {
	r := l.get(id)
	if r == nil {
		return nil
	}
	select {
	case <-r.done:
	case <-ctx.Done():
		return fmt.Errorf("这个 Agent 还在启动，没等到它准备好: %w", ctx.Err())
	}
	if r.err != nil {
		err := fmt.Errorf("这个 Agent 没有启动起来：%v", r.err)
		var re *rpc.Error
		if errors.As(r.err, &re) && re.Code != "" { // the start's refusal, still coded for the hub to word
			return &rpc.Error{Code: re.Code, Message: err.Error(), Data: re.Data}
		}
		return err
	}
	return nil
}

// tabCreated notes the new tab and returns a name given for it while it was being made.
func (l *State) TabCreated(id, tabID string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.m[id]
	if r == nil {
		return ""
	}
	r.tabID = tabID
	return r.tabName
}

// nameTab takes a tab name for a session that is starting: kept for the tab (true) while there is none yet, else
// the tab to rename. Neither: the session is not starting.
func (l *State) NameTab(id, name string) (kept bool, tabID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.m[id]
	if r == nil || !r.ended.IsZero() {
		return false, ""
	}
	if r.tabID == "" {
		r.tabName = name
		return true, ""
	}
	return false, r.tabID
}

// listed are the sessions starting (or failed to) that herdr does not show yet.
func (l *State) Listed(seen map[string]bool) []proto.Session {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []proto.Session
	for id, r := range l.m {
		if seen[id] || (!r.ended.IsZero() && time.Since(r.ended) > startFailedFor) {
			continue
		}
		out = append(out, r.session)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SessionID < out[j].SessionID })
	return out
}

// An observer only reads mutable fields while holding the log lock.
func (l *State) Session(id string) (proto.Session, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if r := l.lookup(id); r != nil {
		return r.session, true
	}
	return proto.Session{}, false
}

func (l *State) Ended(id string) (time.Time, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if r := l.lookup(id); r != nil {
		return r.ended, true
	}
	return time.Time{}, false
}

func (l *State) Starting(id string) bool {
	end, ok := l.Ended(id)
	return ok && end.IsZero()
}

func (l *State) Known(id string) bool { return l.get(id) != nil }

func (l *State) Busy() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.m {
		if r.ended.IsZero() {
			return true
		}
	}
	return false
}

func (l *State) Recent() *sessionexec.RecentStarts  { return &l.recent }
func (l *State) Resumes() *sessionexec.RecentStarts { return &l.uncertain }

// The refusals of start.continue; each typed nothing.
var (
	// ErrStartNotWaiting: the session has no failed start waiting on a startup question (it started, expired, or
	// another answer already started it again).
	ErrStartNotWaiting = sessionexec.Refusal("start_not_waiting", "this session's start is not waiting on a question any more", nil)
	// ErrChoiceNotOffered: the answer is not one the question was offered (questionChoices).
	ErrChoiceNotOffered = sessionexec.Refusal("choice_not_offered", "that answer is not offered for this question", nil)
)

// Track registers a start without a background worker. The caller ends its
// own attempt and queued messages observe that same result.
func (l *State) Track(s proto.Session) (func(error), error) {
	r := &startRec{done: make(chan struct{}), session: s}
	if err := l.add(s.SessionID, r); err != nil {
		return nil, err
	}
	return func(err error) { l.finish(s.SessionID, err) }, nil
}

type Attempt struct{ r *startRec }

func (l *State) Attempt(id string) *Attempt {
	r := l.get(id)
	if r == nil {
		return nil
	}
	return &Attempt{r}
}
func (a *Attempt) Done() <-chan struct{} { return a.r.done }
func (a *Attempt) Result() error         { <-a.r.done; return a.r.err }

// Job is the prepared operation behind a starting row. Only the state machine
// may publish it, admit a retry or settle its waiters.
type Job interface {
	Context() (context.Context, context.CancelFunc)
	Reserve(time.Time)
	Row(time.Time) proto.Session
	Run(context.Context, string) error
	Secret() bool
}

// LaunchView publishes list changes and projects the immediate response.
type LaunchView interface {
	NotifySessions()
	Project(*proto.Session)
}

func (l *State) Start(id string, job Job, view LaunchView, now time.Time) (*proto.Session, error) {
	ctx, cancel := job.Context()
	r := &startRec{done: make(chan struct{}), cancel: cancel, spec: job, view: view, session: job.Row(now)}
	if err := l.add(id, r); err != nil {
		cancel()
		return nil, err
	}
	job.Reserve(now)
	return l.run(ctx, id, "", r), nil
}

func (r *startRec) CanRetry() bool    { return r != nil && r.spec != nil }
func (r *startRec) UsedSecrets() bool { return r.spec.Secret() }

func (l *State) Restart(id, pane string, failed *startRec, typed bool) (*proto.Session, error) {
	job := failed.spec
	ctx, cancel := job.Context()
	r := &startRec{done: make(chan struct{}), cancel: cancel, spec: job, view: failed.view, session: job.Row(time.Now().UTC())}
	if err := l.restart(id, failed, r); err != nil {
		cancel()
		return nil, err
	}
	if typed {
		ctx = context.WithValue(ctx, answeredKey{}, true)
	}
	return l.run(ctx, id, pane, r), nil
}

func (l *State) run(ctx context.Context, id, pane string, r *startRec) *proto.Session {
	// Copy the reply before the worker can publish a fast failure.
	s := r.session
	go func() {
		defer l.running.Done()
		defer r.cancel()
		err := r.spec.Run(ctx, pane)
		l.finish(id, err)
		r.view.NotifySessions()
	}()
	r.view.Project(&s)
	go func() { defer l.running.Done(); r.view.NotifySessions() }()
	return &s
}

type answeredKey struct{}

// answeredOf: ctx is the start startContinue runs right after answering its tab's question. Its question stays the
// last line written until the shell prints something more (oh-my-zsh only moves the cursor down after the key), however
// long the rest of the startup files take, so it is waited out as in a new tab, not refused at once (keptQuestionWait).
// A kept tab startAnswer answered, or start.keys typed into, is the same for the start that claims it next
// (keptStart.typed).
func Answered(ctx context.Context) bool {
	answered, _ := ctx.Value(answeredKey{}).(bool)
	return answered
}
