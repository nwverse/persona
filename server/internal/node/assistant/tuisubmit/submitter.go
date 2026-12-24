package tuisubmit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/nwverse/persona/server/internal/devicewire"
)

// Submitter types the messages the node writes into Claude Code and answers for each: it goes in, its owner is told,
// or it stays accepted for the next process. Journal is nil in a process that could not open the one at Path.
type Submitter struct {
	Journal     *InputJournal
	Path        string
	Pane        InputPane
	Dir         string // private to the bridge, for pictures
	Stderr      io.Writer
	Type        func(context.Context, string) error
	Transcript  func() string
	Outcomes    func([]devicewire.ModelInputReport)
	Undelivered func(err error, count int)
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
	if s.Journal != nil {
		return s.Journal.path
	}
	return s.Path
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
			s.Outcomes([]devicewire.ModelInputReport{tuiPendingInput{ID: in.ID, Status: tuiInputCancelled}.report()})
		}
		s.Undelivered(err, 1)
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
	s.Undelivered(err, len(lines))
	return false
}

// GiveUp settles lines as unconfirmed, so that their replay never follows whatever comes later.
func (s *Submitter) GiveUp(lines [][]byte) {
	if s.Journal == nil {
		for _, line := range lines {
			ReleaseInput(s.Path, line)
		}
		return
	}
	outcomes, err := s.Journal.Settle(lines)
	if err != nil {
		fmt.Fprintln(s.Stderr, "assistant-tui: settle pending messages:", err)
	}
	s.Outcomes(outcomes)
}

// Submit types one line, the index-th of this process. A replay is one an earlier process left.
func (s *Submitter) Submit(ctx context.Context, line []byte, index int, replay bool) error {
	if ctx.Err() != nil { // not typed: it stays accepted
		_ = AcceptInput(s.path(), line)
		return ctx.Err()
	}
	content, ok := userContent(line)
	if !ok {
		fmt.Fprintln(s.Stderr, "assistant-tui: a line that is no user message was not typed")
		return nil
	}
	text, err := MessageText(content, s.Dir, index)
	if err != nil {
		return err
	}
	if s.Journal == nil {
		ReleaseInput(s.Path, line) // nothing tracks it from here
		return s.Type(ctx, text)
	}
	marker, send, err := s.Journal.StageLine(line, s.Transcript(), s.Pane, replay)
	if err != nil || !send {
		return err
	}
	if marker != "" {
		text += "\n\n" + marker
	}
	return s.Type(ctx, text)
}
