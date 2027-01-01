package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/inputbox"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

// dialogKeys checks that the session's screen still shows the dialog a card was made from (same revision) and
// returns it with the keys for option, worked out from the screen as it is now (an unnumbered list moves from where the
// cursor is): keys nil when no option is named (the caller's keys stand). A changed or gone dialog refuses with
// prompt_changed, nothing pressed.
func (n *Node) dialogKeys(ctx context.Context, id, rev, option string) (d *screen.Dialog, keys, pre []string, err error) {
	pane, err := n.terminalRoutes().PaneFor(ctx, id)
	if err != nil {
		return nil, nil, nil, err
	}
	if d, err = n.dialogIn(ctx, pane); err != nil {
		return nil, nil, nil, err
	}
	if !sameDialog(d, rev) && d != nil && d.CommandCut {
		// A card made from the whole prompt (cardScreen, #23323): its revision covers the command from its first row,
		// which the bottom rows do not show, so it is checked against the whole prompt, read again now. A card made
		// from the bottom rows (an older hub's) matched them above, as before.
		if whole, ok := n.wholePrompt(ctx, pane); ok {
			if w := screen.ParseDialog(whole); sameDialog(w, rev) {
				d = w
			}
		}
	}
	if d, err = n.answerable(id, pane, rev, d); err != nil || option == "" {
		return d, nil, nil, err
	}
	o := d.Option(option)
	if o == nil {
		return nil, nil, nil, fmt.Errorf("the dialog has no option %q", option)
	}
	if o.Kind == screen.KindTypeSomething {
		return d, []string{"enter"}, o.Keys, nil
	}
	return d, o.Keys, nil, nil
}

// dialogIn is the dialog on pane's screen, nil when there is none; one too long to read refuses an answer.
func (n *Node) dialogIn(ctx context.Context, pane string) (*screen.Dialog, error) {
	text, err := n.dialogScreen(ctx, pane)
	if errors.Is(err, errDialogCut) {
		return nil, sessionexec.Refusal(termflow.NotDelivered, dialogCutMessage, nil)
	}
	if err != nil {
		return nil, err
	}
	dialog := screen.ParseDialog(text)
	if dialog != nil && strings.Contains(text, "• Queued follow-up inputs") && screen.ReadCodex(text).View == screen.CodexAsyncPane {
		editor := dialog.Options[len(dialog.Options)-1]
		if editor.Label != "Other" || editor.Detail != "" {
			draft := strings.TrimSpace(editor.Label + "\n" + editor.Detail)
			return nil, sessionexec.Refusal(screen.InputDraft, termflow.DraftMessage(draft), nil)
		}
	}
	return dialog, nil
}

// answerable is d, read from pane, when it is the dialog with revision rev and may be answered; else the refusal. The
// screen can be an old picture (#45688): what the session's hooks wait on goes before it.
func (n *Node) answerable(id, pane, rev string, d *screen.Dialog) (*screen.Dialog, error) {
	if !sameDialog(d, rev) {
		return nil, n.promptChanged(id, pane, rev, d)
	}
	if n.activeAskTable().Replaced(id, d) {
		n.logf("session %s: its hook waits on another question than dialog %s, which its screen shows", id, rev)
		return nil, n.promptChanged(id, pane, rev, nil)
	}
	return d, nil
}

// dialogMulti answers the multi-select question of the dialog a card was made from (same revision), by until
// (claude.AnswerMulti). A changed or gone dialog refuses with prompt_changed before any key.
func (n *Node) dialogMulti(ctx context.Context, id, rev string, want []string, text string, until time.Time) error {
	pane, err := n.terminalRoutes().PaneFor(ctx, id)
	if err != nil {
		return err
	}
	d, err := n.dialogIn(ctx, pane)
	if err != nil {
		return err
	}
	if d == nil || !d.Multi {
		return n.promptChanged(id, pane, rev, d)
	}
	if d, err = n.answerable(id, pane, rev, d); err != nil {
		return err
	}
	text = strings.Join(strings.Fields(text), " ") // one line: a newline would be enter
	if text != "" && !n.paneIO().CanTypeText(pane) {
		return sessionexec.Refusal(termflow.CannotType, termflow.CannotTypeMessage, nil)
	}
	wanted := map[string]bool{}
	for _, k := range want {
		if o := d.Option(k); o == nil || o.Kind != "" {
			return fmt.Errorf("the dialog has no option %q to check", k)
		}
		wanted[k] = true
	}
	pressed, err := claude.AnswerMulti(ctx, pane, d, wanted, text, until, n.dialogPorts(id))
	if pressed {
		return sessionexec.Uncertain(err)
	}
	return err
}

// dialogPorts are the terminal of session id for an answer under way: a dialog another question has replaced is none.
func (n *Node) dialogPorts(id string) claude.DialogPorts {
	return claude.DialogPorts{SendKeys: n.paneIO().SendKeys, SendText: n.paneIO().SendText,
		Read: func(ctx context.Context, pane string) (*screen.Dialog, error) {
			text, err := n.dialogScreen(ctx, pane)
			if err != nil {
				n.logf("session %s: reading pane %s for its dialog: %v", id, pane, err)
				return nil, err
			}
			d := screen.ParseDialog(text)
			if n.activeAskTable().Replaced(id, d) {
				return nil, nil
			}
			return d, nil
		}}
}

// sameDialog: d is the dialog whose revision a card carries. A hub from before #5538 made the card with the old
// formula (screen.Dialog.LegacyRev). The squashed formula that ignored command spaces is deliberately not accepted:
// it collided between commands, so a card carrying it fails closed.
func sameDialog(d *screen.Dialog, rev string) bool {
	return d != nil && rev != "" && (d.Rev == rev || d.LegacyRev == rev)
}

// dialogRev is the revision of the dialog on a session.screen read, for the hub to make its card with: the same read
// dialogKeys checks against (plain, visible, screen.DialogLines rows), parsed by the same code. A hub and a node of
// different builds may parse a screen differently; with the node's own revision on the card they still agree.
// "" for any other read, or no dialog.
func dialogRev(text string, lines int, source, format string) string {
	if lines != screen.DialogLines || (source != "" && source != "visible") || format == "ansi" {
		return ""
	}
	if d := screen.ParseDialog(text); d != nil {
		return d.Rev
	}
	return ""
}

// promptChanged refuses an answer to the dialog with revision rev, d being what pane shows now (nil: none). The
// refusal and the log say both revisions and what the node read, so a mismatch can be seen (#5538). The log also
// names the agent's pane, the one session.screen reads for the card, in case the answer read another.
func (n *Node) promptChanged(id, pane, rev string, d *screen.Dialog) error {
	cardPane := "none"
	if a, ok := n.agent(id); ok {
		cardPane = a.PaneID
	}
	data := map[string]any{"rev": rev}
	if d == nil {
		n.logf("session %s: prompt_changed: the card's dialog %s, none in pane %s (the agent's pane: %s)", id, rev, pane,
			cardPane)
	} else {
		data["seen_rev"], data["seen_question"], data["seen_options"] = d.Rev, d.Question, len(d.Options)
		n.logf("session %s: prompt_changed: the card's dialog %s, %s in pane %s (the agent's pane: %s), %d options, question %q",
			id, rev, d.Rev, pane, cardPane, len(d.Options), d.Question)
	}
	return sessionexec.Refusal(screen.PromptChanged, "终端上的对话框已经变了（可能在电脑上答过了），这次什么都没按：看看新的再答。", data)
}

// resumeLauncher is the launcher an offline session is resumed with to take a message, and the model to run it
// with: the one Persona started it with; else the one whose base URL and model its process showed (a session
// started outside Persona); else the one launcher whose config directory is the profile its transcript lives in
// (profileLauncher); else the hub's pick, with its model; plain claude only when there is none of them, marked as a
// guess (launcherGuessed). The first three keep the model it ran with.
func (n *Node) resumeLauncher(st record.View, id string, opts inputwire.SendOptions) (string, modelExecution) {
	ran := modelExecution{Model: st.Model(), Fingerprint: st.ModelFingerprint()}
	if st.Launcher() != "" {
		return st.Launcher(), ran
	}
	if l := n.inferLauncher(id); l != "" {
		return l, ran
	}
	if l := n.launcherConfig().ProfileLauncher(claude.TranscriptProfile(n.claudeTranscript(id, true)), n.cachedLaunchers); l != "" {
		return l, ran
	}
	if opts.Launcher != "" {
		return opts.Launcher, modelExecution{Model: opts.Model, Effort: opts.Effort, UseEffort: opts.ModelFingerprint != "", Fingerprint: opts.ModelFingerprint}
	}
	ran.launcherGuessed = true
	return "claude", ran
}

// rawMap crosses a typed-port JSON document back to the untyped map the node's
// legacy projection and runtime helpers mutate. The modelpool package carries
// only json.RawMessage payloads; this conversion lives at the adapter.
func rawMap(raw json.RawMessage) map[string]any {
	var data map[string]any
	_ = json.Unmarshal(raw, &data)
	if data == nil {
		return map[string]any{}
	}
	return data
}

// failure is a coded failure of something other than a message (a tab, a pane, a start's new tab): code and data for
// the hub to word in the reader's language (apierr), message the default language's words. Unlike refusal it says
// nothing about delivery.
func failure(code, message string, data map[string]any) error {
	e := &rpc.Error{Code: code, Message: message}
	if len(data) > 0 {
		e.Data, _ = json.Marshal(data)
	}
	return e
}

// hostFailure is the failure code (terminal_open_failed, tab_close_failed…) of something the engine would not do, err
// its words, which the hub's words name (data detail, #17057). It still matches what err matches (errors.Is, As), and
// a coded refusal err already is stays as it is: it says more.
func hostFailure(ctx context.Context, code string, err error) error {
	var re *rpc.Error
	if errors.As(err, &re) && re.Code != "" {
		return err
	}
	return host.Mark(failure(code, i18n.T(i18n.From(ctx), "rpc-errors."+code, i18n.Args{"detail": err.Error()}),
		map[string]any{"detail": err.Error()}), err)
}

// paneReady is the generic CLI readiness check; the CLI types override it.
func (c plainCLI) PaneReady(ctx context.Context, pane string, opts inputwire.SendOptions) error {
	if err := c.n.terminalInput().PreTypeDialogWait(ctx, pane, opts); err != nil {
		return err
	}
	return c.n.terminalInput().GenericReady(ctx, pane, opts)
}

// paneReady for Codex and TRAE CLI: their own screen (codexask.go); the botmux
// route queues the message as a turn of its own.
func codexPaneReady(n *Node, ctx context.Context, pane string) error {
	if host.ParsePane(pane).Kind == host.Botmux {
		return nil
	}
	return n.codexReady(ctx, pane, false)
}

func (c codexCLI) PaneReady(ctx context.Context, pane string, _ inputwire.SendOptions) error {
	return codexPaneReady(c.n, ctx, pane)
}

func (c traexCLI) PaneReady(ctx context.Context, pane string, _ inputwire.SendOptions) error {
	return codexPaneReady(c.n, ctx, pane)
}

func (c claudeCLI) PaneReady(ctx context.Context, pane string, opts inputwire.SendOptions) error {
	n := c.n
	if err := n.terminalInput().PreTypeDialogWait(ctx, pane, opts); err != nil {
		return err
	}
	return claude.CheckPane(ctx, pane, claude.PaneCheckOptions{
		ClearDraft: opts.ClearDraft, ReadBox: opts.ReadBox, DismissNotice: opts.DismissNotice,
		BoxByCaller: opts.BoxByCaller, LockedSession: opts.LockedSession,
	}, n.claudePaneCheckPorts(), n.plainScreen(pane))
}

// claudePaneCheckPorts binds the Claude pane check to the node's terminal,
// draft and dialog effects. Refusal codes and text stay built by the node.
func (n *Node) claudePaneCheckPorts() claude.PaneCheckPorts {
	return claude.PaneCheckPorts{
		ReadANSI:          n.ReadPaneANSI,
		ReadPlain:         n.readPane,
		BottomRead:        n.bottomRead,
		SendKeys:          n.paneIO().SendKeys,
		UnreadScreen:      n.terminalInput().UnreadScreen,
		CloseNotices:      n.terminalInput().CloseNotices,
		CloseEffortPicker: n.closeStrayEffortPicker,
		OurInput:          n.ourInput,
		ClearWithdrawn:    n.clearWithdrawnDraft,
		HoldsSuggestion: func(ctx context.Context, pane, lockedSession string) bool {
			return n.holdsSuggestion(ctx, pane, inputwire.SendOptions{LockedSession: lockedSession})
		},
		Logf:          n.logf,
		ForgetDraft:   func(pane string) { n.boxDrafts.Forget(pane) },
		DialogRefusal: termflow.DialogRefusalOf,
		DraftRefusal: func(code, draft, clearable string) error {
			data := map[string]any{"draft": draft}
			if clearable != "" {
				data["clearable"] = clearable
			}
			return sessionexec.Refusal(code, termflow.DraftMessage(draft), data)
		},
		PlainBoxRefusal:   n.plainBoxRefusal,
		EffortPickerShown: screen.EffortPickerShown,
	}
}

// plainBoxRefusal checks Claude's input box on a plain screen (host.PlainScreen: Orca) before a message or one of
// Persona's commands goes in, shown being the screen as just read (#19340, #17042). An empty box, or the new-session
// tip, takes it. Other text is a draft typed at the computer or Claude's grey suggestion, which look the same without
// colors: the box probe tells them apart (inputbox.Probe). The suggestion takes it (the paste replaces it); a draft
// refuses it with its text (input_draft, as herdr's colored check does; clearable when it fills one row, which
// ctrl+k ctrl+u empty), and is left as it was; a probe that cannot tell refuses it too (input_box_unclear). A send
// whose user chose to clear that exact draft (clear_draft) has it cleared and the box confirmed free first
// (clearClaudeBox). A host that cannot probe keeps the check from before the probe: only dialogs refuse.
func (n *Node) plainBoxRefusal(ctx context.Context, pane, shown, clearDraft string) error {
	text, _ := inputbox.Text(shown)
	if inputbox.Empty(text) {
		return nil
	}
	if h, _, err := n.paneHost(pane); err != nil {
		return nil // as before the probe: the send goes on to the host, which finds the pane or refuses
	} else if _, ok := h.(boxProbeHost); !ok {
		return nil
	}
	// What we typed a moment ago may still show while Claude takes it: wait for the box to empty rather than probe our
	// own message and call it a draft (as herdr's check does).
	for wait := time.Now().Add(2 * time.Second); n.ourInput(pane, text) && time.Now().Before(wait); {
		if !sleepCtx(ctx, 100*time.Millisecond) {
			return n.terminalInput().UnreadScreen(pane, ctx.Err())
		}
		s, err := n.readPane(ctx, pane, "visible", 60)
		if errors.Is(err, host.ErrTerminalFinished) {
			return err
		}
		if err != nil {
			return n.terminalInput().UnreadScreen(pane, err)
		}
		if text, _ = inputbox.Text(s); inputbox.Empty(text) {
			return nil
		}
	}
	var box boxState
	var err error
	if clearDraft != "" && clearDraft == text && inputbox.OneRow(text) {
		box, err = n.clearClaudeBox(ctx, pane, text)
	} else {
		box, err = n.probedBox(ctx, pane, text)
	}
	switch {
	case box.plain || !box.draft:
		return nil
	case err != nil:
		if r := termflow.Botmux(botmuxRejection).Refusal(err); r != nil {
			return r // the terminal could not be pinned for the probe (a permission dialog, no agent in front)
		}
		return modelpool.UnclearBoxRefusal(box.text)
	case box.unclear:
		return modelpool.UnclearBoxRefusal(box.text)
	}
	// Never the draft's text in the log.
	n.logf("send to %s refused: text typed in the box (box probe)", pane)
	data := map[string]any{"draft": box.text}
	if inputbox.OneRow(box.text) {
		data["clearable"] = box.text
	}
	return sessionexec.Refusal(screen.InputDraft, termflow.DraftMessage(box.text), data)
}

func (n *Node) execution() *sessionexec.Directory { return n.assistantExec().Execution() }

func (n *Node) assistantExec() *assistant.Sessions { return n.books().Assistants() }

func (n *Node) ourInput(pane, box string) bool {
	text, ok := n.execution().Input().Recent(pane)
	b := strings.Join(strings.Fields(box), "")
	return ok && b != "" && (strings.HasPrefix(strings.Join(strings.Fields(text), ""), b) || pastePlaceholder.MatchString(box))
}

// steerGate is open for CLIs with no progress gate of their own.
func (plainCLI) SteerGate(string) bool { return true }

// steerBeforeEscape has no extra pre-check for CLIs whose shared pane check
// already ran when the message was admitted.
func (plainCLI) SteerBeforeEscape(context.Context, string, string, inputwire.SendOptions) error {
	return nil
}

// claudeSteerGate waits until Claude has written text or used a tool before Escape may steer its turn.
func (c claudeCLI) SteerGate(id string) bool { return canSteerClaude(c.n, id) }

// agy/cursor work-agent panes run the shared box check again before Escape,
// as their host prompt check would otherwise only run after the interrupt.
func (c agyCLI) SteerBeforeEscape(ctx context.Context, id, pane string, opts inputwire.SendOptions) error {
	return c.n.terminalInput().Check(ctx, pane, c, opts)
}

func (c cursorCLI) SteerBeforeEscape(ctx context.Context, id, pane string, opts inputwire.SendOptions) error {
	return c.n.terminalInput().Check(ctx, pane, c, opts)
}

// DialogHeadline reads a missing headline from the owner that can recover it.
func (n *Node) DialogHeadline(ctx context.Context, id string) string {
	a, ok := n.agent(id)
	if !ok {
		return ""
	}
	if _, ok := n.cli(a.Agent).(codexCLI); !ok {
		return ""
	}
	text, err := n.readPane(ctx, a.PaneID, "recent", 60)
	if err != nil {
		return ""
	}
	return screen.CodexDialogHead(text)
}
