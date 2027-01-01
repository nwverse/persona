package modelswitch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
)

// ModelCommandTiming configures how RunModelCommand waits between screen polls.
// A nil wait function falls back to sleeping for pollInterval (or immediately returning
// ctx.Err() == nil when pollInterval <= 0).
type ModelCommandTiming struct {
	pollInterval time.Duration
	wait         func(context.Context) bool
}

// NewModelCommandTiming creates a poll-interval ModelCommandTiming backed by a context-aware timer.
func NewModelCommandTiming(pollInterval time.Duration) ModelCommandTiming {
	return ModelCommandTiming{pollInterval: pollInterval}
}

func (t ModelCommandTiming) step(ctx context.Context) bool {
	if t.wait != nil {
		return t.wait(ctx)
	}
	if t.pollInterval <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(t.pollInterval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// ModelCommandPane binds terminal pane readiness, typing, reading, and cancel/refusal
// checks for RunModelCommand.
type ModelCommandPane interface {
	InputReady(context.Context, string, string, *recordwire.QueuedModel) (string, error)
	Prompt(context.Context, string, string) error
	DeliveryRefusal(error) error
	Typed(pane, cmd string)
	ReadPane(context.Context, string) (string, error)
	InputHeld(id, text string) bool
	Escape(context.Context, string) error
}

// ModelCommandState records model switch state transitions and publishes session updates.
type ModelCommandState interface {
	NoteModel(id, model, from string)
	AwaitModel(string, AwaitedModel)
	NotifySessions()
}

// RunModelCommand never replays an already typed command while its own
// confirmation is outstanding. Only this command's fresh evidence counts.
func RunModelCommand(ctx context.Context, panePort ModelCommandPane, state ModelCommandState, timing ModelCommandTiming, id, pane, model, cmd, record, from string, recordFrom int64, queued *recordwire.QueuedModel) error {
	var err error
	var before string
	if queued != nil {
		if before, err = panePort.InputReady(ctx, id, pane, queued); err != nil {
			return err
		}
	}
	if queued != nil && queued.ConfirmationOffset != nil {
		// The CLI asked the user about invalidating the prompt cache. Only
		// fresh evidence from this command can advance the merged effort.
		offset := *queued.ConfirmationOffset
		recorded := false
		if offset >= 0 {
			recorded, _ = ModelRecorded(record, offset, model)
		}
		if !recorded && classifyModelScreen(before, model, cmd, "", true, false) != pollConfirmed {
			return ModelOutcome("", model)
		}
		state.NoteModel(id, model, from)
		return nil
	}
	if err := panePort.Prompt(ctx, pane, cmd); err != nil {
		if r := panePort.DeliveryRefusal(err); r != nil {
			return r
		}
		return sessionexec.Uncertain(err)
	}
	panePort.Typed(pane, cmd)
	var last string
	recorded, confirmed := false, false
	for range 15 {
		if ctx.Err() != nil {
			break
		}
		if !timing.step(ctx) {
			break
		}
		if recorded, _ = ModelRecorded(record, recordFrom, model); recorded {
			break // Claude Code's own word, whatever the screen shows by now
		}
		s, err := panePort.ReadPane(ctx, pane)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			continue
		}
		if queued != nil && strings.Contains(s, "Switch model?") && strings.Contains(s, "Yes, switch to") && strings.Contains(s, "No, go back") {
			if record == "" {
				recordFrom = -1
			}
			queued.ConfirmationOffset = &recordFrom
			return termflow.DialogRefusal(s)
		}
		switch classifyModelScreen(s, model, cmd, before, queued != nil, false) {
		case pollPicker:
			if panePort.InputHeld(id, s) {
				return termflow.DialogRefusal(s)
			}
			_ = panePort.Escape(ctx, pane)
			return fmt.Errorf("Claude Code 打开了模型选择器而没有直接切换，已取消")
		case pollConfirmed:
			last, confirmed = s, true
		case pollContinue:
			last = s
			if queued != nil {
				continue
			}
		}
		if confirmed {
			break
		}
	}
	if !recorded && !confirmed && ctx.Err() != nil {
		if recorded, _ = ModelRecorded(record, recordFrom, model); !recorded {
			if record != "" {
				// Typed, and Claude Code may yet run it: its record, when it comes, is taken up (takeAwaitedModel).
				state.AwaitModel(id, AwaitedModel{Model: model, From: from, Path: record, Offset: recordFrom, Checked: recordFrom, At: time.Now()})
			}
			return ctx.Err()
		}
	}
	if !recorded && !confirmed {
		// A previous /model acknowledgement in scrollback is not evidence
		// for a queued command that never appeared on the screen.
		if queued != nil && (last == before || lastModelCommandIndex(strings.Join(strings.Fields(last), " "), cmd) < 0) {
			last = ""
		}
		if err := ModelOutcome(last, model); err != nil {
			if errors.As(err, &ModelUnconfirmed{}) && record != "" {
				// Typed, and Claude Code may yet run it: its record, when it comes, is taken up (takeAwaitedModel).
				state.AwaitModel(id, AwaitedModel{Model: model, From: from, Path: record, Offset: recordFrom, Checked: recordFrom, At: time.Now()})
			}
			return err
		}
	}
	state.NoteModel(id, model, from)
	if queued == nil {
		state.NotifySessions()
	}
	return nil
}
