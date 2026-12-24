package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
)

// run starts the interactive Claude Code and serves the node until stdin ends, the node stops it, or Claude Code
// exits. Messages and control requests that come while it starts wait for it (control requests are answered at once);
// a start that fails hands them to claude -p (fallback).
func (b *tuiBridge) run(ctx context.Context, lines <-chan []byte, stdout io.Writer) int {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	b.tr = tuisubmit.NewTranslator()
	if b.spec.InputJournal != "" {
		journal, replay, outcomes, err := tuisubmit.PrepareInputJournal(ctx, b.spec.InputJournal)
		switch {
		case err == nil:
			defer journal.Close()
			b.inputJournal, b.replayInputs = journal, replay
			b.emitInputOutcomes(outcomes)
			if journal.Quarantined() {
				b.inputRecoveryWarning("preserved a damaged pending input journal")
			}
		case ctx.Err() == nil:
			b.inputRecoveryWarning(err.Error())
		}
	}
	if ctx.Err() != nil {
		return 0
	}
	ready := make(chan error, 1)
	go func() {
		err := b.launch()
		if err == nil {
			err = b.awaitReady(ctx)
		}
		if err == nil {
			err = b.openTranscript()
		}
		if err == nil && b.inputJournal != nil {
			pid, pidErr := b.tmuxRun(ctx, "display-message", "-p", "-t", tuiPane, "#{pane_pid}")
			if pidErr == nil {
				var panePID int
				_, _ = fmt.Sscan(pid, &panePID)
				b.inputPane = tuisubmit.CaptureInputPane(panePID)
			}
		}
		ready <- err
	}()
	var pending [][]byte
	for started := false; !started; {
		select {
		case err := <-ready:
			if err != nil {
				b.shutdown()
				if ctx.Err() != nil {
					return 0
				}
				return b.fallback(ctx, err.Error(), pending, lines, stdout)
			}
			started = true
		case l, ok := <-lines:
			if !ok {
				b.shutdown()
				return 0
			}
			if b.control(ctx, l, false) {
				continue
			}
			pending = append(pending, l)
		case <-ctx.Done():
			<-ready
			b.shutdown()
			return 0
		}
	}
	defer b.shutdown()
	b.out.emit(map[string]any{"type": "system", "subtype": tuiReadySubtype})
	inputs := make(chan []byte, 256)
	submitted := make(chan struct{})
	go func() { defer close(submitted); b.submitLoop(ctx, inputs) }()
	for _, l := range pending {
		inputs <- l
	}
	exited := make(chan int, 1)
	watched := make(chan struct{})
	go func() { defer close(watched); exited <- b.watch(ctx) }()
	defer func() { cancel(); <-submitted; <-watched }()
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				return 0 // the node closed stdin: it lets the process go
			}
			if !b.control(ctx, l, true) {
				inputs <- l
			}
		case status := <-exited:
			return status
		case <-ctx.Done():
			return 0
		}
	}
}

func (b *tuiBridge) inputRecoveryWarning(reason string) {
	fmt.Fprintln(b.stderr, "assistant-tui: pending message recovery unavailable:", reason)
	b.out.emit(map[string]any{"type": "persona_input_recovery_warning"})
}

// control answers a control request line (true), or says the line is a message (false). Before Claude Code is ready
// (started false) nothing can be pressed in it.
func (b *tuiBridge) control(ctx context.Context, l []byte, started bool) bool {
	var c tuiControl
	if json.Unmarshal(l, &c) != nil || c.Type != "control_request" {
		return false
	}
	subtype, _ := c.Request["subtype"].(string)
	var err error
	switch subtype {
	case "initialize":
		if started {
			// The node uses initialize to refresh its inventory even when the screen has not changed.
			b.mu.Lock()
			b.taskInventory.Reset()
			b.mu.Unlock()
		}
	case "interrupt": // the stream-json request; the apps' Stop ends the process, as for claude -p (assistantInterrupt)
		if now, _ := c.Request["send_now"].(bool); now {
			err = errors.New("send now is not available while the assistant runs in interactive Claude Code")
		} else if !started {
			err = errors.New("interactive Claude Code has not started yet")
		} else {
			b.interruptMark.Mark(time.Now()) // bind the next screen settle to this Esc (#33624 R2-Q3)
			err = b.tm.Keys(ctx, tuiPane, "escape")
		}
	case "background_tasks":
		if !started {
			err = errors.New("interactive Claude Code has not started yet")
		} else {
			err = b.tm.Keys(ctx, tuiPane, "ctrl+b") // as in the terminal: what runs in the foreground goes to the background
		}
	case "set_permission_mode", "apply_flag_settings":
		err = errors.New("interactive Claude Code takes this when it starts: the conversation restarts with it")
	default:
		err = fmt.Errorf("%s is not available while the assistant runs in interactive Claude Code", subtype)
	}
	b.out.answer(c.RequestID, err)
	return true
}

// tuiUserLine is a user message the node writes: its content is a list of blocks (assistant.send) or a plain string
// (the /compact of a compaction, assistant_compact.go and assistant_reap.go).
type tuiUserLine struct {
	Type    string `json:"type"`
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

// tuiUserContent reads a line the node writes as a user message's content blocks; false for anything else, which is
// said on stderr rather than dropped without a word.
func tuiUserContent(l []byte) ([]map[string]any, bool) {
	var u tuiUserLine
	if json.Unmarshal(l, &u) != nil || u.Type != "user" {
		return nil, false
	}
	var blocks []map[string]any
	if json.Unmarshal(u.Message.Content, &blocks) == nil {
		return blocks, true
	}
	var s string
	if json.Unmarshal(u.Message.Content, &s) == nil {
		return []map[string]any{{"type": "text", "text": s}}, true
	}
	return nil, false
}

// submitLoop types the messages into Claude Code one at a time, in order. A message it cannot type fails its turn
// (undelivered), and so do the ones already waiting behind it: typed after it, they would be answered as if it had
// been said.
func (b *tuiBridge) submitLoop(ctx context.Context, inputs <-chan []byte) {
	n := 0
	for _, in := range b.replayInputs {
		n++
		if err := b.submitInput(ctx, in, n, true); err != nil {
			if ctx.Err() == nil {
				b.undelivered(err, 1+dropWaiting(inputs))
			}
			break
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case l := <-inputs:
			n++
			err := b.submitInput(ctx, l, n, false)
			if err != nil && ctx.Err() == nil {
				b.undelivered(err, 1+dropWaiting(inputs))
			}
		}
	}
}

func (b *tuiBridge) submitInput(ctx context.Context, line []byte, index int, retry bool) error {
	content, ok := tuiUserContent(line)
	if !ok {
		fmt.Fprintln(b.stderr, "assistant-tui: a line that is no user message was not typed")
		return nil
	}
	text, err := tuisubmit.MessageText(content, b.dir, index)
	if err != nil {
		return err
	}
	if b.inputJournal != nil {
		path := tuisubmit.FindTranscript(b.spec.ConfigDirs, b.spec.Session)
		b.mu.Lock()
		if path == "" {
			path = b.path
		}
		b.mu.Unlock()
		marker, send, err := b.inputJournal.StageLine(line, path, b.inputPane, retry)
		if err != nil || !send {
			return err
		}
		if marker != "" {
			text += "\n\n" + marker
		}
	}
	return b.typeIn(ctx, text)
}

func (b *tuiBridge) emitInputOutcomes(outcomes []devicewire.ModelInputReport) {
	for _, in := range outcomes {
		b.out.emit(map[string]any{"type": "persona_input_delivery", "client_msg_id": in.ClientMsgID, "model_line": in.ModelLine, "state": in.State})
	}
}

// dropWaiting empties inputs of the messages already waiting and counts them.
func dropWaiting(inputs <-chan []byte) int {
	count := 0
	for {
		select {
		case l := <-inputs:
			if _, ok := tuiUserContent(l); ok {
				count++
			}
		default:
			return count
		}
	}
}

// typeIn types a message's text into Claude Code (submit; typeText in tests).
func (b *tuiBridge) typeIn(ctx context.Context, text string) error {
	if b.typeText != nil {
		return b.typeText(ctx, text)
	}
	return b.submit(ctx, text)
}

// undelivered tells the node that count messages never reached Claude Code, and why.
func (b *tuiBridge) undelivered(err error, count int) {
	fmt.Fprintf(b.stderr, "assistant-tui: %d message(s) not submitted: %v\n", count, err)
	note := "Interactive Claude Code did not get your message (" + err.Error() + "). Send it again."
	if count > 1 {
		note = fmt.Sprintf("Interactive Claude Code did not get your last %d messages (%v). Send them again.", count, err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, ev := range b.tr.Undeliverable(note) {
		b.out.emit(ev)
	}
}

// tuiTypeableWait bounds the wait for the input box to take a message (a dialog on screen, a permission question being
// answered on the phone).
var tuiTypeableWait = 10 * time.Minute

// submit pastes once and confirms submission (tuisubmit): dual evidence unless
// the manager explicitly turned the confirmation off (the setting's rollback).
func (b *tuiBridge) submit(ctx context.Context, text string) error {
	strict := b.spec.SubmitConfirm == nil || *b.spec.SubmitConfirm
	return tuisubmit.Submit(ctx, b.tm, tuiPane, text,
		tuisubmit.WithStrict(strict),
		tuisubmit.WithRead(b.screens),
		tuisubmit.WithRefusal(func(ctx context.Context) (string, error) {
			_, ansi, err := b.screens(ctx)
			if err != nil {
				return "", err
			}
			code, _ := screenCheck(ansi)
			return code, nil
		}),
		tuisubmit.WithAnchor(b.transcriptAnchor),
		tuisubmit.WithOwn(func(box string) bool { return pendingPrompt(box, text) }),
		tuisubmit.WithWarn(func(format string, args ...any) { fmt.Fprintf(b.stderr, format+"\n", args...) }),
		tuisubmit.WithTypeableTimeout(tuiTypeableWait),
	)
}

// transcriptAnchor snapshots the transcript path and byte offset to watch from.
func (b *tuiBridge) transcriptAnchor() (string, int64) {
	b.mu.Lock()
	path, off := b.path, b.offset
	b.mu.Unlock()
	if path != "" {
		return path, off
	}
	if p := tuisubmit.FindTranscript(b.spec.ConfigDirs, b.spec.Session); p != "" {
		return p, 0
	}
	return "", 0
}
