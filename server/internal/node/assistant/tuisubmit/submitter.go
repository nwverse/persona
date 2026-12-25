package tuisubmit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
)

// Submitter types the messages the node writes into Claude Code and answers for each: it goes in, its owner is told,
// or it stays accepted for the next process.
type Submitter struct {
	tr          *Translator
	deadline    time.Time
	journal     *InputJournal
	file        string
	pane        InputPane
	dir         string
	stderr      io.Writer
	typeText    func(context.Context, string) error
	transcript  func() string
	outcomes    func([]devicewire.ModelInputReport)
	undelivered func(err error, count int)
}

// NewSubmitter tracks messages in journal, for the process in pane. journal is nil in a process that could not open
// the one at file.
func NewSubmitter(journal *InputJournal, file string, pane InputPane) *Submitter {
	return &Submitter{journal: journal, file: file, pane: pane}
}

// Typing sets how a message goes in, and where: typeText submits it, transcript finds the file it will show in, and
// dir, private to the bridge, takes its pictures.
func (s *Submitter) Typing(dir string, typeText func(context.Context, string) error, transcript func() string) *Submitter {
	s.dir, s.typeText, s.transcript = dir, typeText, transcript
	return s
}

// Following connects the serial paste loop to the transcript reader.
func (s *Submitter) Following(tr *Translator) *Submitter {
	s.tr = tr
	return s
}

// Telling sets who hears what became of messages.
func (s *Submitter) Telling(stderr io.Writer, outcomes func([]devicewire.ModelInputReport), undelivered func(err error, count int)) *Submitter {
	s.stderr, s.outcomes, s.undelivered = stderr, outcomes, undelivered
	return s
}

// userContent reads a line the node writes as a user message's content blocks: a list (assistant.send) or a plain
// string (the /compact of a compaction). False for anything else.
func userContent(l []byte) ([]map[string]any, bool) {
	var u struct {
		Type    string
		Message struct{ Content json.RawMessage }
	}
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

func (s *Submitter) path() string {
	if s.journal != nil {
		return s.journal.path
	}
	return s.file
}

// Loop types the messages one at a time, in order, the replays first. A message it cannot type fails its turn, and so
// do the ones already waiting behind it: typed after it, they would be answered as if it had been said. One from before
// a Stop fails alone. What waits when Claude Code ends stays accepted for the next process.
func (s *Submitter) Loop(ctx context.Context, replay [][]byte, inputs <-chan []byte) {
	n := 0
	for i, line := range replay {
		n++
		if !s.answer(ctx, s.Submit(ctx, line, n, true), replay[i:], inputs) {
			break
		}
	}
	defer func() {
		for len(inputs) > 0 {
			_ = AcceptInput(s.path(), <-inputs)
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case line := <-inputs:
			n++
			s.answer(ctx, s.Submit(ctx, line, n, false), [][]byte{line}, inputs)
		}
	}
}

// answer tells the owner about a message that did not go in, lines[0], and settles it with what waited behind it: the
// rest of lines and inputs. False when the rest of lines must not follow.
func (s *Submitter) answer(ctx context.Context, err error, lines [][]byte, inputs <-chan []byte) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, ErrInputStopped):
		if in, ok := ownedInput(lines[0]); ok {
			s.outcomes([]devicewire.ModelInputReport{tuiPendingInput{ID: in.ID, Status: tuiInputCancelled}.report()})
		}
		s.undelivered(err, 1)
		return true
	case ctx.Err() != nil:
		return false
	}
	lines = slices.Clone(lines)
	for len(inputs) > 0 {
		line := <-inputs
		if _, ok := userContent(line); ok {
			lines = append(lines, line)
		}
	}
	s.GiveUp(lines)
	s.undelivered(err, len(lines))
	return false
}

// GiveUp settles lines as unconfirmed, so that their replay never follows whatever comes later.
func (s *Submitter) GiveUp(lines [][]byte) {
	if s.journal == nil {
		for _, line := range lines {
			ReleaseInput(s.file, line)
		}
		return
	}
	outcomes, err := s.journal.Settle(lines)
	if err != nil {
		fmt.Fprintln(s.stderr, "assistant-tui: settle pending messages:", err)
	}
	s.outcomes(outcomes)
}

// Submit types one line, the index-th of this process. A replay is one an earlier process left.
func (s *Submitter) Submit(ctx context.Context, line []byte, index int, replay bool) error {
	// Wait before StageLine spends a replay or moves an accepted input.
	if s.tr != nil {
		s.tr.waitForOutput(ctx, s.deadline)
	}
	if ctx.Err() != nil { // not typed: it stays accepted
		if !replay {
			_ = AcceptInput(s.path(), line)
		}
		return ctx.Err()
	}
	content, ok := userContent(line)
	if !ok {
		fmt.Fprintln(s.stderr, "assistant-tui: a line that is no user message was not typed")
		return nil
	}
	text, err := MessageText(content, s.dir, index)
	if err != nil {
		return err
	}
	if s.journal == nil {
		ReleaseInput(s.file, line) // nothing tracks it from here
		return s.typePrompt(ctx, text, "")
	}
	marker, send, err := s.journal.StageLine(line, s.transcript(), s.pane, replay)
	if err != nil || !send {
		return err
	}
	if marker != "" {
		text += "\n\n" + marker
	}
	return s.typePrompt(ctx, text, marker)
}

func (s *Submitter) typePrompt(ctx context.Context, text, marker string) error {
	if s.tr == nil || isCompactCommandText(text) {
		return s.typeText(ctx, text)
	}
	// The watcher may see both the prompt and its answer during confirmation.
	pending := &firstOutput{ready: make(chan struct{}), marker: marker}
	s.tr.pending.Store(pending)
	err := s.typeText(ctx, text)
	// Bound silence (including a missing transcript) from confirmation,
	// so an input arriving later does not start a fresh grace period.
	// Thinking can outlast submit confirmation without producing a reply.
	// Allow a longer first step but never wait for a whole silent turn.
	s.deadline = time.Now().Add(30 * time.Second)
	if err != nil {
		s.tr.pending.CompareAndSwap(pending, nil)
	}
	return err
}
