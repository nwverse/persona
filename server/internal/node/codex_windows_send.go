package node

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/telemetry"
)

// A message to a Codex in a terminal on Windows (#19710). The terminal there (ConPTY, under Orca and herdr alike)
// hands Codex a paste as key presses, and Codex gathers them into one paste only once they stop coming: an Enter that
// comes among them goes into the paste instead of submitting it. The pure paste/wait/BoxShows state machine lives in
// agentexec/codex/codexstart; this file binds the node's terminal, clock and localization ports.

// codexSend sends to a Codex pane, or to a TRAE CLI's, which shows the same screen.
type codexSend struct {
	paneSend
	waitsForPaste bool // codexstart.PasteTiming.Waits
}

// send puts the message into the running Codex of pane, after the switch it carries out: to its app-server while that
// has the turn, else into its box.
func (c codexSend) Send(ctx context.Context, pane string) error {
	n, id := c.n, c.id
	if _, handled, err := termflow.SwitchFirst(n.switchingFor(c.opts), ctx, id, pane, c.kind, c.msg, c.opts); handled {
		return err
	}
	// On the default terminal route a modern Codex still runs its thread on the shared
	// app-server daemon (codex_daemon.go). While a turn is active, steer there or
	// use thread/queue/add so session.send answers {queued:true} at once and the
	// projected queue renders the row + Send now; typing it into the TUI would block the
	// echo until turn end (#21867 real-UI acceptance). An idle session keeps the terminal
	// path below, and a route whose pane lease is gone stays route_unavailable (#18551).
	useQueue, err := n.codexTerminalQueueDispatch(ctx, id)
	if err != nil {
		return err
	}
	if useQueue {
		return telemetry.NodeSendOf(ctx).Via("codex_app").Handed(n.codexPool.SendInput(ctx, id, c.msg.Text, c.msg.Images, c.opts.Steer))
	}
	if route, ok := sessionexec.RouteFrom(ctx); (!ok || route.Kind != proto.SessionRouteTerminal) && n.codexPool.Joined(id) {
		// On its app-server (codex_daemon.go): a turn or a steer, nothing typed — a draft in its box stays as it is.
		return telemetry.NodeSendOf(ctx).Via("codex_app").Handed(n.codexPool.SendInput(ctx, id, c.msg.Text, c.msg.Images, c.opts.Steer))
	}
	return c.deliver(ctx, pane)
}

// traexSend sends to a TRAE CLI: Codex's terminal, without its app-server and its switch.
type traexSend struct{ codexSend }

func (t traexSend) Send(ctx context.Context, pane string) error { return t.deliver(ctx, pane) }

// deliver types the message into the box and sees it leave.
func (c codexSend) deliver(ctx context.Context, pane string) error {
	n, id := c.n, c.id
	if err := n.terminalInput().Enter(ctx, id, pane, n.cli(c.kind), n, c.opts); err != nil {
		return err
	}
	text, err := termflow.WithSkillsAndImages(n, ctx, id, c.msg.Text, c.msg, c.skills)
	if err != nil {
		return err
	}
	telemetry.NodeSendOf(ctx).Via("terminal").Mark("preflight_done", true)
	botmux := host.ParsePane(pane).Kind == host.Botmux // it takes the message as a turn of its own: no box to look at
	if c.waitsForPaste && !botmux {
		// On Windows the paste reaches Codex as key presses and a timed Enter can land among them: Enter only once the
		// box shows the whole message (#19710).
		err = n.codexPasteSubmit(ctx, pane, text)
	} else if err = n.terminalInput().Prompt(ctx, pane, text); errors.Is(err, host.ErrAgentBlocked) {
		// herdr refuses to prompt a Codex with an async question open; its box (checked above) takes the message.
		err = n.codexType(ctx, pane, text, func(draft, pasted string) bool {
			return claude.StillPrompted(draft, pasted) || codexask.Pasted(draft, pasted, codexstart.FirstPromptShown)
		})
	}
	if err := n.terminalInput().PromptFailed(id, pane, err); err != nil {
		return err
	}
	if !botmux {
		if err := n.codexSubmitted(ctx, pane); err != nil {
			return err
		}
	}
	n.terminalInput().PromptTyped(ctx, id, pane, text, false)
	return nil
}

// codexPasteSubmit pastes text into Codex's box (checked empty by codexReady) and presses Enter once two looks in a
// row show all of it there (codexstart.BoxShows).
func (n *Node) codexPasteSubmit(ctx context.Context, pane, text string) error {
	return n.codexPasteSubmitKey(ctx, pane, text, nil)
}

func (n *Node) codexPasteSubmitKey(ctx context.Context, pane, text string, submitKey func(screen.CodexScreen) string) error {
	showWait := n.codexPaste.ShowWait(text)
	if showWait <= 0 {
		showWait = codexstart.DefaultPasteTiming().ShowWait(text)
	}
	return codexstart.PasteSubmit(ctx, pane, text, codexstart.PasteSubmitPorts{
		SendText:      n.paneIO().SendText,
		SendKeys:      n.paneIO().SendKeys,
		Paste:         func(s string) string { return pasteStart + s + pasteEnd },
		InertControls: inertControls,
		Screen:        n.codexScreen,
		OnError:       n.codexComposerError,
		Uncertain:     sessionexec.Uncertain,
		PasteUnseen: func(ctx context.Context, wait time.Duration) error {
			return errors.New(i18n.T(i18n.From(ctx), "node-terminal-input.codex_paste_unseen",
				i18n.Args{"seconds": max(1, int(wait.Round(time.Second).Seconds()))}))
		},
		Wait:      sleepCtx,
		ShowWait:  showWait,
		Step:      codexStep,
		SubmitKey: submitKey,
	})
}

func (n *Node) codexFirstInputPorts(ctx context.Context, confirmTimeout time.Duration) codexstart.FirstInputPorts {
	return codexstart.FirstInputPorts{
		CanTypeText: n.paneIO().CanTypeText,
		Ready:       func(ctx context.Context, pane string) error { return n.codexReady(ctx, pane, true) },
		ReadVisible: func(ctx context.Context, pane string) (string, error) {
			return n.readPane(ctx, pane, "visible", screen.DialogLines)
		},
		SkipUpdateKeys: codexask.SkipUpdateKeys,
		SendKeys:       n.paneIO().SendKeys,
		SendText:       n.paneIO().SendText,
		Prompt:         n.paneIO().HostPrompt,
		Paste:          func(prompt string) string { return pasteStart + prompt + pasteEnd },
		InertControls:  inertControls,
		Screen:         n.codexScreen,
		OnError:        n.codexComposerError,
		Uncertain:      sessionexec.Uncertain,
		NotDelivered:   func(err error) bool { return errors.Is(err, host.ErrNotDelivered) },
		PromptUnconfirmed: func(view string) error {
			return sessionexec.Uncertain(errors.New(i18n.T(i18n.From(ctx), "node-codex-start.paste_unconfirmed", i18n.Args{"view": view})))
		},
		Wait:           sleepCtx,
		ConfirmTimeout: confirmTimeout,
		DialogPause:    codexDialogPause,
		Step:           codexStep,
	}
}

// typeCodexFirst handles only startup, including a waiting row's first message.
func (n *Node) typeCodexFirst(ctx context.Context, pane, prompt string) error {
	return codexstart.FirstInput(ctx, pane, prompt, n.codexFirstInputPorts(ctx, 4*time.Second+codexDialogPause))
}

// The refusal cadence constant and line renderer live in
// agentexec/codex/codexdaemon (RejectEvery / RejectLine, W10-1a2). This file
// keeps the registry mutex-owned entry points; the transition book is the
// codexdaemon.RejectLog held by the Codex registry.
