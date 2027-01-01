package codexdialog

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/screen"
)

// codexPasteSubmit pastes text into Codex's box (checked empty by codexReady) and presses Enter once two looks in a
// row show all of it there (codexstart.BoxShows).
func (n Composer) PasteSubmit(ctx context.Context, pane, text string) error {
	return n.PasteSubmitKey(ctx, pane, text, nil)
}

func (n Composer) PasteSubmitKey(ctx context.Context, pane, text string, submitKey func(screen.CodexScreen) string) error {
	showWait := n.Input.ShowWait(text)
	if showWait <= 0 {
		showWait = codexstart.DefaultPasteTiming().ShowWait(text)
	}
	return codexstart.PasteSubmit(ctx, pane, text, codexstart.PasteSubmitPorts{
		SendText:      n.IO.SendText,
		SendKeys:      n.IO.SendKeys,
		Paste:         func(s string) string { return pasteStart + s + pasteEnd },
		InertControls: n.Text.Inert,
		Screen:        n.Screen,
		OnError:       n.ComposerError,
		Uncertain:     sessionexec.Uncertain,
		PasteUnseen: func(ctx context.Context, wait time.Duration) error {
			return errors.New(i18n.T(i18n.From(ctx), "node-terminal-input.codex_paste_unseen",
				i18n.Args{"seconds": max(1, int(wait.Round(time.Second).Seconds()))}))
		},
		Wait:      hooks.SleepContext,
		ShowWait:  showWait,
		Step:      Step,
		SubmitKey: submitKey,
	})
}

func (n Composer) FirstInputPorts(ctx context.Context, confirmTimeout time.Duration) codexstart.FirstInputPorts {
	return codexstart.FirstInputPorts{
		CanTypeText: n.IO.CanTypeText,
		Ready:       func(ctx context.Context, pane string) error { return n.Ready(ctx, pane, true) },
		ReadVisible: func(ctx context.Context, pane string) (string, error) {
			return n.IO.ReadPane(ctx, pane, "visible", screen.DialogLines)
		},
		SkipUpdateKeys: codexask.SkipUpdateKeys,
		SendKeys:       n.IO.SendKeys,
		SendText:       n.IO.SendText,
		Prompt:         n.IO.HostPrompt,
		Paste:          func(prompt string) string { return pasteStart + prompt + pasteEnd },
		InertControls:  n.Text.Inert,
		Screen:         n.Screen,
		OnError:        n.ComposerError,
		Uncertain:      sessionexec.Uncertain,
		NotDelivered:   func(err error) bool { return errors.Is(err, host.ErrNotDelivered) },
		PromptUnconfirmed: func(view string) error {
			return sessionexec.Uncertain(errors.New(i18n.T(i18n.From(ctx), "node-codex-start.paste_unconfirmed", i18n.Args{"view": view})))
		},
		Wait:           hooks.SleepContext,
		ConfirmTimeout: confirmTimeout,
		DialogPause:    DialogPause,
		Step:           Step,
	}
}

// typeCodexFirst handles only startup, including a waiting row's first message.
func (n Composer) FirstInput(ctx context.Context, pane, prompt string) error {
	return codexstart.FirstInput(ctx, pane, prompt, n.FirstInputPorts(ctx, 4*time.Second+DialogPause))
}

type Input struct{ timing codexstart.PasteTiming }

func NewInput(timing codexstart.PasteTiming) Input { return Input{timing: timing} }
func (p Input) Waits() bool                        { return p.timing.Waits }
func (p Input) ShowWait(text string) time.Duration { return p.timing.ShowWait(text) }

type PromptDelivery interface {
	Prompt(context.Context, string, string) error
	PromptFailed(string, string, error) error
}

func (n Composer) Deliver(ctx context.Context, delivery PromptDelivery, id, pane, text string, waits bool) error {
	var err error
	botmux := host.ParsePane(pane).Kind == host.Botmux // it takes the message as a turn of its own: no box to look at
	if waits && !botmux {
		// On Windows the paste reaches Codex as key presses and a timed Enter can land among them: Enter only once the
		// box shows the whole message (#19710).
		err = n.PasteSubmit(ctx, pane, text)
	} else if err = delivery.Prompt(ctx, pane, text); errors.Is(err, host.ErrAgentBlocked) {
		// herdr refuses to prompt a Codex with an async question open; its box (checked above) takes the message.
		err = n.Type(ctx, pane, text, func(draft, pasted string) bool {
			return claude.StillPrompted(draft, pasted) || codexask.Pasted(draft, pasted, codexstart.FirstPromptShown)
		})
	}
	if err := delivery.PromptFailed(id, pane, err); err != nil {
		return err
	}
	if !botmux {
		if err := n.Submitted(ctx, pane); err != nil {
			return err
		}
	}

	return nil
}
