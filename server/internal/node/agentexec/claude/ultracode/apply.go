package ultracode

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// hostRefusal: the pane's host cannot read its screen back or type the command (botmux).
func (s Switches) hostRefusal(pane string) error {
	if !s.terminal.DrivesScreen(pane) {
		return unsupported(screenlessNote)
	}
	return nil
}

// retry is the list's try of a queued switch (Row, which marked it applying). It takes its turn at the input as a
// message does (InputTurn), and decides again once it has it: a message that went first may have typed the switch
// already, or put the next try off (backoff), which the list's look from before does not know.
func (s Switches) retry(id, pane string) {
	// Pushed only when the list changed: a switch still waiting (backoff) is not news every few seconds.
	defer s.node.Notify(false)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	settled := func() {
		s.book.mu.Lock()
		s.locked(id).applying = false
		s.book.mu.Unlock()
	}
	unlock, err := s.node.InputTurn(ctx, id)
	if err != nil {
		settled()
		return
	}
	defer unlock()
	s.book.mu.Lock()
	u := s.locked(id)
	due := u.pending != nil && !time.Now().Before(u.retryAt)
	s.book.mu.Unlock()
	if !due {
		settled()
		return
	}
	_, _ = s.Apply(ctx, id, pane)
}

// Set queues a busy agent's request; a resting agent takes it now. A request that has to wait (a turn at work, a draft
// or a dialog in the way) is accepted and shows as ultracode_pending, with the reason in its note.
// partial: the dismissal took effect though the switch asked for with it ended in err.
func (s Switches) Set(ctx context.Context, id string, on *bool, dismiss bool) (partial bool, err error) {
	if s.node.IsAssistant(id) {
		return false, unsupported("主对话不支持 ultracode，请在 Agent 会话中使用")
	}
	if on == nil && !dismiss {
		return false, fmt.Errorf("ultracode or dismiss_lost is required")
	}
	// After a node restart, not before the stored observation is read in: one taken before would give way to it
	// (locked), and a dismissal or a verdict answered as done would be undone by the record it was meant to change.
	// Not in line for the input yet, so the messages behind do not wait for the load.
	guest, err := s.node.IsGuest(ctx, id)
	if err != nil {
		return false, fmt.Errorf("这台电脑上的 Persona 刚启动，会话状态还没载入，稍后再试: %w", err)
	}
	if guest {
		return false, unsupported("guest conversations do not support ultracode")
	}
	if on == nil {
		s.book.mu.Lock()
		u := s.locked(id)
		u.LostAt = nil
		u.LostDismissed = true
		s.book.mu.Unlock()
		s.persist(id)
		s.node.Notify(true)
		return false, nil
	}
	// In line with the messages: one sent before the switch goes in before it.
	unlock, err := s.node.InputTurn(ctx, id)
	if err != nil {
		return false, err
	}
	defer unlock()
	pane, err := s.node.Pane(ctx, id)
	if err != nil {
		return false, err
	}
	if a, ok := s.node.Agent(id); !ok || a.Agent != "claude" {
		return false, OtherAgent()
	}
	if r := s.hostRefusal(pane); r != nil {
		return false, r
	}
	seen := s.node.Evidence(id)
	s.book.mu.Lock()
	u := s.locked(id)
	u.observe(seen)
	if note := u.versionNote(seen); note != "" {
		s.book.mu.Unlock()
		return false, unsupported(note)
	}
	if u.rejectedModel != "" && *on {
		note := u.note
		s.book.mu.Unlock()
		return false, fmt.Errorf("%s", note)
	}
	if u.pending != nil && *u.pending != *on && u.Value != nil && bool(*u.Value) == *on && !u.At.Before(u.Since) {
		// Asked back to what this process already has while the other value still waits: the queued switch is
		// taken back, nothing is typed.
		u.pending, u.note = nil, ""
		u.failures, u.retryAt = 0, time.Time{}
		s.book.mu.Unlock()
		s.node.Notify(true)
		return false, nil
	}
	prevSince := u.Since
	prevPending, prevNote := u.pending, u.note
	prevFailures, prevRetryAt := u.failures, u.retryAt
	u.pending, u.note = new(*on), ""
	u.failures, u.retryAt = 0, time.Time{}
	dismissed := false
	if dismiss {
		dismissed = !u.LostDismissed || u.LostAt != nil
		u.LostDismissed = true
		u.LostAt = nil
	}
	s.book.mu.Unlock()
	if dismiss {
		s.persist(id)
	}
	_, err = s.Apply(ctx, id, pane)
	if err != nil && !dismissed && prevPending != nil {
		var re *rpc.Error
		if errors.As(err, &re) && sessionexec.DeliveredOf(re) == sessionexec.DeliveredNone {
			// Nothing was typed and no dismissal committed: restore the prior queued toggle only if the same Claude
			// process generation is still running (never carry a queued toggle onto a newly resumed process).
			s.book.mu.Lock()
			u := s.locked(id)
			if u.Since.Equal(prevSince) && u.pending == nil {
				u.pending, u.note = prevPending, prevNote
				u.failures, u.retryAt = prevFailures, prevRetryAt
			}
			s.book.mu.Unlock()
		}
	}
	s.node.Notify(true)
	return err != nil && dismissed, err
}

// busy: the agent is at work on a turn of its own, or waits on the user. Only the foreground turn counts (the list's
// status, which the node corrects): a dynamic workflow that runs on after the turn stopped leaves the input box to the
// user, so the switch goes in then too, and a message is never held back for it.
func (s Switches) busy(id string) bool {
	a, ok := s.node.Agent(id)
	return ok && (a.AgentStatus == proto.StatusWorking || a.AgentStatus == proto.StatusBlocked)
}

// Apply types the queued switch while the agent rests and reads its verdict back. It needs the input lock, or a start
// that has yet to let sends in. A switch that has to wait (the agent at work, a draft or a dialog in the box, a screen
// that cannot be read now) stays queued and is tried again later, each time later (backoff): no error. An error ends
// the request (pending cleared, the note says why). typed: a command went to the terminal, and may still sit in its
// input box when the error says it is not known to have gone in.
func (s Switches) Apply(ctx context.Context, id, pane string) (typed bool, err error) {
	s.book.mu.Lock()
	u := s.locked(id)
	wanted := u.pending
	generation := u.Since
	u.applying = wanted != nil
	s.book.mu.Unlock()
	defer func() {
		s.book.mu.Lock()
		if u.Since.Equal(generation) {
			u.applying = false
		}
		s.book.mu.Unlock()
	}()
	if wanted == nil {
		return false, nil
	}
	// wait keeps the request for a later try; end drops it with why.
	wait := func(note string) {
		s.book.mu.Lock()
		if u.Since.Equal(generation) {
			u.note = note
			u.backoff(time.Now())
		}
		s.book.mu.Unlock()
	}
	end := func(note string) {
		s.book.mu.Lock()
		if u.Since.Equal(generation) {
			u.pending, u.note = nil, note
			u.backoff(time.Now())
		}
		s.book.mu.Unlock()
	}
	if r := s.hostRefusal(pane); r != nil {
		end(screenlessNote)
		return false, r
	}
	if s.busy(id) {
		s.book.mu.Lock()
		if u.Since.Equal(generation) {
			u.retryAt = time.Now().Add(retryAfter) // waiting for a turn is no failure: no backoff
		}
		s.book.mu.Unlock()
		return false, nil
	}
	if err := s.terminal.CheckBox(ctx, pane); err != nil {
		wait(waitNote(err))
		return false, nil
	}
	seen := s.node.Evidence(id)
	s.book.mu.Lock()
	note := u.versionNote(seen)
	s.book.mu.Unlock()
	if note != "" {
		end(note)
		return false, fmt.Errorf("%s", note)
	}
	before, err := s.terminal.ReadPane(ctx, pane)
	if err != nil {
		if errors.Is(err, host.ErrUnsupported) {
			end(screenlessNote)
			return false, unsupported(screenlessNote)
		}
		wait(screenWaitNote)
		return false, nil
	}
	s.book.mu.Lock()
	sameProcess := u.Since.Equal(generation)
	s.book.mu.Unlock()
	if !sameProcess {
		return false, fmt.Errorf("Claude Code 已恢复，请重新设置 ultracode")
	}
	started := time.Now().UTC()
	if refused, err := s.terminal.Type(ctx, pane, command(*wanted)); err != nil {
		end(err.Error())
		if refused != nil {
			return false, refused
		}
		return true, sessionexec.Uncertain(err)
	}
	var value *bool
	var rejected bool
	for range 15 {
		select {
		case <-ctx.Done():
			note = "未能确认 ultracode 状态，请在终端里确认"
		case <-time.After(200 * time.Millisecond):
		}
		if ctx.Err() != nil {
			break
		}
		shown, err := s.terminal.ReadPane(ctx, pane)
		if err != nil || shown == before {
			continue
		}
		value, note, rejected = outcome(shown, *wanted)
		if value != nil || note != "" {
			break
		}
	}
	if value == nil && note == "" {
		note = "未能确认 ultracode 状态，请在终端里确认"
	}
	if value != nil && *value != *wanted {
		note = "ultracode 的实际状态与请求不一致，请在终端里确认"
	}
	s.book.mu.Lock()
	if !u.Since.Equal(generation) {
		s.book.mu.Unlock()
		return true, fmt.Errorf("Claude Code 已恢复，未采用旧进程的 ultracode 结果")
	}
	u.pending, u.note = nil, note
	u.failures, u.retryAt = 0, time.Time{}
	if value != nil {
		u.Value, u.At = (*recordwire.UltracodeSwitch)(value), started
		if *value {
			u.LostDismissed = true
			u.LostAt = nil
		}
	}
	if rejected {
		u.rejectedModel = seen.model
		if u.rejectedModel == "" {
			u.rejectedModel = "unknown"
		}
	}
	s.book.mu.Unlock()
	s.persist(id)
	if note != "" {
		return true, fmt.Errorf("%s", note)
	}
	return true, nil
}

// CheckStart refuses to turn ultracode on in a new Claude Code session where it cannot be had, before anything starts.
func (s Switches) CheckStart(ctx context.Context) error {
	version, onScreen := s.computer.StartsIn(ctx)
	if !onScreen {
		return unsupported(screenlessNote)
	}
	if note := versionNote(version); note != "" {
		return unsupported(note)
	}
	return nil
}

// Start turns ultracode on in a session just started, before its first prompt. It is the best it can do and never fails
// the start: Claude is up, and the first prompt goes in either way. A refusal or a verdict not read back is in
// ultracode_note and in err; a switch that has to wait (a dialog the start came up with) stays queued. unsure: the command went to
// the terminal and is not known to have gone in, so it may still sit in the input box.
func (s Switches) Start(ctx context.Context, id, pane string, on *bool) (unsure bool, err error) {
	if !Wanted(on) {
		return false, nil
	}
	s.book.mu.Lock()
	u := s.locked(id)
	u.pending, u.applying = new(true), true
	u.failures, u.retryAt = 0, time.Time{}
	s.book.mu.Unlock()
	typed, err := s.Apply(ctx, id, pane)
	return typed && err != nil, err
}
