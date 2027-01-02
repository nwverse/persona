package terminal

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
)

// Attempt holds the driver's transcript cursor and draft identity for one first message.
type Attempt interface {
	Observe(context.Context, time.Time) (taken, entered bool)
	Usable() bool
	Ready(context.Context) string
	Taken() bool
	Next()
}

// Opening supplies the terminal-specific evidence. First owns all decisions about typing again.
type Opening interface {
	FirstText(string) string
	WatchFirst(pane, id, prompt string, since time.Time) Attempt
	BoxFreeAfterDialog(context.Context, string) (ready, gone bool)
	PromptedSince(string, time.Time) bool
}

type Announcer interface {
	NotifySessions()
	NotifySessionsSoon() <-chan struct{}
}

type First struct {
	goalOutcome                                   func(string, string) (bool, string)
	claude                                        Readiness
	goalWait                                      time.Duration
	input                                         Input
	driver                                        Opening
	state                                         *record.Store
	announce                                      Announcer
	firstWait, dialogWait                         *sync.WaitGroup
	parent                                        context.Context
	wait, recoverWait, dialogWaitTime, dialogPoll time.Duration
}

func NewFirst(input Input, claude Readiness, goalOutcome func(string, string) (bool, string), goalWait time.Duration, driver Opening, state *record.Store, announce Announcer, firstWait, dialogWait *sync.WaitGroup, parent context.Context, wait, recoverWait, dialogWaitTime, dialogPoll time.Duration) First {
	return First{goalOutcome, claude, goalWait, input, driver, state, announce, firstWait, dialogWait, parent, wait, recoverWait, dialogWaitTime, dialogPoll}
}

// FirstPromptTries is how many times the first message is typed at most.
const FirstPromptTries = 3

// Send types the first message into the new Claude in pane (a is how waitReady left it) and, in the
// background, makes sure the session's transcript gets it: the start answers as it did (a sync start's caller has
// a budget of its own), and messages sent to the session meanwhile wait for the check (the typing lock), so a
// message typed again cannot mix with them. goal, when set, is typed as /goal once the transcript has the message,
// still under the lock (startgoal.go). An error: the host refused the first message (nothing went in).
func (n First) Send(ctx context.Context, pane, id, prompt string, a *host.Agent, goal string) error {
	prompt = n.driver.FirstText(prompt) // the same image-path/paste form as other Claude sends
	since := time.Now()
	if a != nil && a.AgentStatus == proto.StatusBlocked {
		// A dialog of Claude's own has the keyboard: the message would answer it. Held until the dialog is answered
		// (from a screen card or at the computer), then typed (firstAfterDialog).
		n.holdFirstForDialog(pane, id, prompt, since, goal)
		return nil
	}
	attempt := n.driver.WatchFirst(pane, id, prompt, since)
	err := n.input.pane.HostPrompt(ctx, pane, prompt)
	if errors.Is(err, host.ErrAgentBlocked) {
		n.holdFirstForDialog(pane, id, prompt, since, goal)
		return nil
	}
	if err != nil {
		return fmt.Errorf("send first message: %w", err)
	}
	n.input.directory.Input().Typed(pane, prompt)
	unlock := n.input.directory.Writes().Take(id)
	parent := n.parent
	if parent == nil {
		parent = context.Background()
	}
	n.firstWait.Add(1)
	go func() {
		defer n.firstWait.Done()
		var once sync.Once
		release := func() { once.Do(unlock) }
		defer release()
		bctx, cancel := context.WithTimeout(parent,
			FirstPromptTries*n.wait+(FirstPromptTries-1)*n.recoverWait+15*time.Second)
		defer cancel()
		if why := n.confirmFirst(bctx, pane, id, prompt, since, attempt); why != "" {
			log.Printf("start %s: %s", id, why)
			n.input.lost.Set(id, why, since)
			n.announce.NotifySessions()
			return // no goal without the task it is about
		}
		n.GoalAfterFirst(parent, id, pane, goal, release) // gives the lock back once /goal is typed
	}()
	return nil
}

// holdFirstForDialog lists the session as needing the user (LostDialogHeld) and, in the background, types its first
// message once the dialog that kept it out is gone (firstAfterDialog).
func (n First) holdFirstForDialog(pane, id, prompt string, since time.Time, goal string) {
	n.input.lost.Set(id, LostDialogHeld, since)
	wait, poll := n.dialogWaitTime, n.dialogPoll // read here: a goroutine still waiting never races a test setting them
	n.dialogWait.Add(1)
	go func() {
		defer n.dialogWait.Done()
		n.firstAfterDialog(pane, id, prompt, since, wait, poll, goal)
	}()
}

// firstAfterDialog waits for the dialog that kept a new session's first message out to be answered, looking every
// poll, then types the message and checks it went in as firstPrompt does. Before, the message was dropped and the user
// had to send the task again. It gives up when anything else reaches the session first (a message from the phone or
// the computer clears or replaces the lost mark: nothing is typed twice), when claude leaves the pane (the dialog's
// "exit"), or after wait, leaving the session listed as needing the user as before.
func (n First) firstAfterDialog(pane, id, prompt string, since time.Time, wait, poll time.Duration, goal string) {
	ours := func() bool {
		p, ok := n.input.lost.Get(id)
		return ok && p.at.Equal(since) && !n.driver.PromptedSince(id, since)
	}
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		time.Sleep(poll)
		if !ours() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		ready, gone := n.driver.BoxFreeAfterDialog(ctx, pane)
		cancel()
		if gone {
			log.Printf("start %s: claude left the pane while its first message waited for a dialog", id)
			return
		}
		if !ready {
			continue
		}
		unlock := n.input.directory.Writes().Take(id) // messages sent meanwhile wait, as for a first message being checked
		if !ours() {
			unlock()
			return
		}
		// Look again under the lock: a send that held it may have left its text in the box (its delivery not
		// confirmed, so ours still holds), and the held message must not be pasted onto that draft and sent with it.
		ctx, cancel = context.WithTimeout(context.Background(), 15*time.Second)
		ready, gone = n.driver.BoxFreeAfterDialog(ctx, pane)
		cancel()
		if gone {
			unlock()
			log.Printf("start %s: claude left the pane while its first message waited for a dialog", id)
			return
		}
		if !ready {
			unlock()
			continue
		}
		why := n.typeFirstAfterDialog(pane, id, prompt)
		if why == "" {
			n.GoalAfterFirst(context.Background(), id, pane, goal, unlock) // gives the lock back once /goal is typed
		} else {
			unlock()
		}
		if why == errDialogBack {
			continue // another dialog came up first: wait for it too
		}
		if why != "" {
			log.Printf("start %s: %s", id, why)
			n.input.lost.Set(id, why, since)
		} else {
			log.Printf("start %s: first message delivered after its dialog was answered", id)
			n.input.lost.Clear(id)
		}
		n.announce.NotifySessions()
		return
	}
	log.Printf("start %s: the dialog holding the first message was not answered within %s", id, wait)
}

// errDialogBack: typeFirstAfterDialog found a dialog on screen again; nothing was typed.
const errDialogBack = "dialog"

// typeFirstAfterDialog types a held first message and waits for the transcript to have it: "" once it does, else why
// not (errDialogBack when a dialog has the keyboard again). The caller holds the session's typing lock.
func (n First) typeFirstAfterDialog(pane, id, prompt string) string {
	ctx, cancel := context.WithTimeout(context.Background(),
		FirstPromptTries*n.wait+(FirstPromptTries-1)*n.recoverWait+15*time.Second)
	defer cancel()
	typedAt := time.Now()
	attempt := n.driver.WatchFirst(pane, id, prompt, typedAt)
	err := n.input.pane.HostPrompt(ctx, pane, prompt)
	if errors.Is(err, host.ErrAgentBlocked) {
		return errDialogBack
	}
	if err != nil {
		return fmt.Sprintf("首条消息没有送进去（%v），Agent 还没开始：在这里把任务重发一遍。", err)
	}
	n.input.directory.Input().Typed(pane, prompt)
	return n.confirmFirst(ctx, pane, id, prompt, typedAt, attempt)
}

// confirmFirst waits for the transcript to get the first message typed at since, typing it again when it was
// dropped. It returns "" once the transcript has it, else why it did not go in, for the user.
func (n First) confirmFirst(ctx context.Context, pane, id, prompt string, since time.Time, attempt Attempt) string {
	typedAt := since
	for try := 1; ; try++ {
		taken, entered := attempt.Observe(ctx, typedAt)
		if taken {
			return ""
		}
		if ctx.Err() != nil || !attempt.Usable() {
			return LostTimeout
		}
		if entered {
			// Enter may have submitted it even if the transcript is late. Never paste it again after that;
			// the owned draft was retried in firstPromptTaken, and an empty box is not proof of a dropped prompt.
			why := attempt.Ready(ctx)
			if attempt.Taken() {
				return ""
			}
			if why != "" {
				return why
			}
			return LostTimeout
		}
		if try == FirstPromptTries {
			return fmt.Sprintf(LostTries, FirstPromptTries)
		}
		log.Printf("start %s: the first message did not reach the transcript (try %d), typing it again", id, try)
		why := attempt.Ready(ctx)
		if attempt.Taken() {
			return "" // delivery can become visible during the readiness wait
		}
		if why != "" {
			return why
		}
		if !attempt.Usable() {
			return LostTimeout
		}
		typedAt = time.Now()
		attempt.Next() // a dropped paste may still have consumed its chip IDs
		err := n.input.pane.HostPrompt(ctx, pane, prompt)
		if errors.Is(err, host.ErrAgentBlocked) {
			return LostDialog
		}
		if err != nil {
			return fmt.Sprintf("首条消息没有送进去（%v），Agent 还没开始：在这里把任务重发一遍。", err)
		}
		n.input.directory.Input().Typed(pane, prompt)
	}
}

// User-facing reasons a first message did not go in.
const (
	LostDialog = "终端上开着一个对话框，首条消息没有送进去，Agent 还没开始：先在终端里处理它，再在这里把任务重发一遍。"
	// LostDialogHeld: a dialog kept the first message out and the node types it once the dialog is answered
	// (firstAfterDialog).
	LostDialogHeld = "终端上开着一个对话框，首条消息还没有送进去，Agent 还没开始：在这里或终端上回答它，回答后首条消息会自动送进去。"

	LostTimeout = "等首条消息送进去超时了，Agent 还没开始：看看电脑上的终端，或者在这里把任务重发一遍。"
	// LostTries: typed FirstPromptTries times (the %d), and it never went in.
	LostTries = "首条消息送了 %d 次都没进去，Agent 还没开始：看看电脑上的终端，或者在这里把任务重发一遍。"
)

// LostPrompts are the sessions whose first message did not go in, with why: listed as needing the user until a
// message reaches the agent (sent from the phone, or typed at the computer). Kept in memory: a restarted node lists
// them as what herdr says (idle).
type LostPrompts struct {
	mu sync.Mutex
	m  map[string]lostPrompt
}

type lostPrompt struct {
	why string
	at  time.Time // when the start typed it
}

func (l *LostPrompts) Set(id, why string, at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m == nil {
		l.m = map[string]lostPrompt{}
	}
	l.m[id] = lostPrompt{why, at}
}

func (l *LostPrompts) Clear(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.m, id)
}

func (l *LostPrompts) Get(id string) (lostPrompt, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	p, ok := l.m[id]
	return p, ok
}

// Reason is why the session waits for the user because its first message did not go in, "" when it does not
// (any more: it works, or its transcript got a message since).
func (n First) Reason(id, status string) string {
	p, ok := n.input.lost.Get(id)
	if !ok {
		return ""
	}
	if status == proto.StatusWorking || n.driver.PromptedSince(id, p.at) {
		n.input.lost.Clear(id)
		n.state.ConsumeHandoff(id, nil) // a switch's handoff waiting for this message (sessionexec/switchflow/move.go) missed it
		return ""
	}
	return p.why
}

func (p lostPrompt) Reason() string { return p.why }

func (p lostPrompt) Since() time.Time { return p.at }
