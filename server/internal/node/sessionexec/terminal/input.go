package terminal

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/switchflow"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/telemetry"
)

// View exposes the current host route and the session's projected status.
type View interface {
	Agent(string) (host.Agent, bool)
	PaneHost(string) (host.Host, host.PaneRef, error)
	ReadPane(context.Context, string, string, int) (string, error)
	Logf(string, ...any)
}

// Dialogs owns the live question and the decorated pane screen.
type Dialogs interface {
	PaneCaller(string) string
	DialogHeadline(context.Context, string) string
	WaitsForInput(string) bool
	WaitsOnNotice(string, string) bool
	ForgetDialog(string)
	ReadPaneANSI(context.Context, string, string, int) (string, error)
	RefreshPaneAfterExit(string, bool)
}

type Readiness interface {
	PaneReady(context.Context, string, inputwire.SendOptions) error
	SteerGate(string) bool
	SteerBeforeEscape(context.Context, string, string, inputwire.SendOptions) error
}

type PaneIO struct {
	hosts *host.Registry
	view  View
}

func NewPaneIO(hosts *host.Registry, view View) PaneIO { return PaneIO{hosts, view} }

type Input struct {
	pane      PaneIO
	dialogs   Dialogs
	directory *sessionexec.Directory
	switches  switchflow.Flow
	lost      *LostPrompts
	botmux    Botmux
	settle    time.Duration
}

func NewInput(pane PaneIO, dialogs Dialogs, directory *sessionexec.Directory, switches switchflow.Flow, lost *LostPrompts, botmux Botmux, settle time.Duration) Input {
	return Input{pane, dialogs, directory, switches, lost, botmux, settle}
}

func (n PaneIO) SendKeys(ctx context.Context, pane string, keys ...string) error {
	h, ref, err := n.view.PaneHost(pane)
	if err != nil {
		return err
	}
	return h.SendKeys(ctx, ref, keys...)
}

func (n PaneIO) SendText(ctx context.Context, pane, text string) error {
	h, ref, err := n.view.PaneHost(pane)
	if err != nil {
		return err
	}
	return h.SendText(ctx, ref, text)
}

func (n PaneIO) HostPrompt(ctx context.Context, pane, text string) error {
	h, ref, err := n.view.PaneHost(pane)
	if err != nil {
		return err
	}
	return h.Prompt(ctx, ref, sessionexec.InertControls(text, host.InertEscape))
}

func (n PaneIO) PaneAgent(ctx context.Context, pane string) (*host.Agent, error) {
	h, ref, err := n.view.PaneHost(pane)
	if err != nil {
		return nil, err
	}
	return h.Agent(ctx, ref)
}

func CheckCompact(ctx context.Context, o inputwire.SendOptions) error {
	if o.CompactIfFull && o.RequireIdleCompact {
		return sessionexec.Refusal(proto.CodeCompactFailed, i18n.T(i18n.From(ctx), "assistant-start.compact_if_full_failed", i18n.Args{"detail": "terminal sessions cannot compact before input"}), nil)
	}
	return nil
}

// Botmux resolves the optional host's typed errors only when classifying a rejection.
type Botmux func(error) (app, why, reason string, down bool)

// DrivesScreen: the host reads its panes' screens and presses keys in them (host.ScreenDriver).
func DrivesScreen(h host.Host) bool {
	d, ok := h.(host.ScreenDriver)
	return !ok || d.CanDriveScreen()
}

// TypesInto: a message to pane is typed on its screen, where a dialog would take it. botmux queues it as a turn of its own.
func (n PaneIO) TypesInto(pane string) bool {
	h, _ := n.hosts.Pane(pane)
	return h == nil || DrivesScreen(h)
}

// CanTypeText: the pane's host can type text without submitting it (host.TextTyper).
func (n PaneIO) CanTypeText(pane string) bool {
	h, _ := n.hosts.Pane(pane)
	t, ok := h.(host.TextTyper)
	return !ok || t.CanTypeText()
}

// Check runs one CLI owner's readiness check and reconciles a terminal that ended.
func (n Input) Check(ctx context.Context, pane string, owner Readiness, opts inputwire.SendOptions) error {
	err := owner.PaneReady(ctx, pane, opts)
	if !errors.Is(err, host.ErrTerminalFinished) {
		return err
	}
	n.dialogs.RefreshPaneAfterExit(pane, true)
	if opts.ReadBox {
		return n.UnreadScreen(pane, err)
	}
	return n.botmux.Refusal(host.Mark(err, host.ErrNotDelivered))
}

// NoticeTries is how many notices in a row a send closes at most (one may follow another).
const NoticeTries = 3

// a session whose hook still waits on a dialog the node knows refuses, nothing pressed.
func (n Input) PreTypeDialogWait(ctx context.Context, pane string, opts inputwire.SendOptions) error {
	id := cmp.Or(opts.LockedSession, n.dialogs.PaneCaller(pane))
	if !n.pane.TypesInto(pane) || !n.dialogs.WaitsForInput(id) {
		return nil
	}
	text, err := n.pane.view.ReadPane(ctx, pane, "visible", 60)
	if errors.Is(err, host.ErrTerminalFinished) {
		return err
	}
	if !opts.DismissNotice || err != nil || !n.dialogs.WaitsOnNotice(id, text) {
		return DialogRefusalOf(text, false)
	}
	return nil
}

// GenericReady checks the numbered approvals and pickers of CLIs with no box
// of their own, and closes a notice the send asked it to.
func (n Input) GenericReady(ctx context.Context, pane string, opts inputwire.SendOptions) error {
	text, err := n.pane.view.ReadPane(ctx, pane, "visible", 60)
	if errors.Is(err, host.ErrTerminalFinished) {
		return err
	}
	if err != nil && opts.ReadBox {
		return n.UnreadScreen(pane, err)
	}
	if err == nil && opts.DismissNotice {
		if text, err = n.CloseNotices(ctx, pane, text, false); err != nil {
			return err
		}
	}
	if err == nil && screen.Choosing(text) {
		return DialogRefusal(text)
	}
	return nil
}

// Refusals of a host that takes input on its own terms (herdr-core): it refused the text with nothing typed, or it
// cannot type text without submitting it.
const (
	NotDelivered      = "not_delivered"
	botmuxDownMessage = "这个会话在 botmux 里的机器人（%s）这次没有应答（%s），这条消息没有发出去：稍后再发。"
	CannotType        = "cannot_type"
	CannotTypeMessage = "电脑上的这个终端只能整条发送（粘贴后回车），不能只输入文字，这次什么都没按：在电脑上回答，或者直接发消息。"
)

// UnreadBoxRefusal refuses a send whose screen could not be read, so a command typed a moment ago may still be in the
// box: nothing typed. The hub words it by its reason (apierr's notDeliveredKeys, #17057).
func UnreadBoxRefusal() error {
	return sessionexec.Refusal(NotDelivered, i18n.T(i18n.Default, "rpc-errors.not_delivered_screen_unreadable"), map[string]string{"reason": "screen_unreadable"})
}

// unreadScreen is UnreadBoxRefusal for a read of pane that failed with err: the error to the node's log with the pane
// and its host, its class (never its words, which may carry paths) to the refusal's read_error (#36072).
func (n Input) UnreadScreen(pane string, err error) error {
	class := sessionexec.ReadErrorClass(err, herdr.ErrTruncated, host.ErrTerminalFinished)
	n.pane.view.Logf("send to %s refused: screen unreadable (%s host, %s): %v", pane, host.ParsePane(pane).Kind, class, err)
	return sessionexec.Refusal(NotDelivered, i18n.T(i18n.Default, "rpc-errors.not_delivered_screen_unreadable"), map[string]string{"reason": "screen_unreadable", "read_error": class})
}

// ShellOnlyRefusal refuses a send into a pane whose agent exited, its terminal back at the shell: nothing typed. The
// hub words it by its reason (apierr's reasonKeys, #17057).
func ShellOnlyRefusal() error {
	return sessionexec.Refusal(NotRunning, i18n.T(i18n.Default, "rpc-errors.not_running_agent_exited"), map[string]string{"reason": NotRunningAgentExited})
}

// The reasons of a not_delivered refusal for botmux's 403 on a send as the owner (botmuxOwnerRefusedError), each worded
// by rpc-errors.not_delivered_<reason>.
const (
	BotmuxOwnerUnresolvedReason = "botmux_owner_unresolved"
	BotmuxOwnerMismatchReason   = "botmux_owner_mismatch"
	BotmuxOwnerRefusedReason    = "botmux_owner_refused"
)

// Refusal is the refusal for a host's error that typed nothing (host.ErrNotDelivered, host.ErrAgentBlocked),
// nil for any other.
func (b Botmux) Refusal(err error) error {
	if errors.Is(err, host.ErrAgentBlocked) {
		return sessionexec.Refusal(screen.DialogOpen, DialogMessage, nil)
	}
	if !errors.Is(err, host.ErrNotDelivered) {
		return nil
	}
	if errors.Is(err, host.ErrDialogOpen) {
		return sessionexec.Refusal(screen.DialogOpen, DialogMessage, nil)
	}
	if errors.Is(err, ErrShellOnly) {
		return ShellOnlyRefusal()
	}
	if errors.Is(err, host.ErrTerminalFinished) {
		return sessionexec.Refusal(NotDelivered, i18n.T(i18n.Default, "rpc-errors.not_delivered_finished"), map[string]string{"reason": "terminal_finished"})
	}

	if app, why, reason, down := b(err); reason != "" {
		return sessionexec.Refusal(NotDelivered, i18n.T(i18n.Default, "rpc-errors.not_delivered_"+reason), map[string]string{"reason": reason})
	} else if down {
		return sessionexec.Refusal(NotDelivered, fmt.Sprintf(botmuxDownMessage, app, why), nil)
	}
	return sessionexec.Refusal(NotDelivered, i18n.T(i18n.Default, "rpc-errors.not_delivered"), map[string]string{"reason": "terminal_refused"})
}

// typingRefusal refuses, before anything is pressed, keys that type text into a host that cannot type without
// submitting (host.TextTyper) — unless it is only text and enter, which goes as a prompt. Dialog answers with keys to
// press first (a free-text option) are refused here, not after the field was opened. Only a session the node already
// knows is checked: herdr's path makes no extra call.
func (n Input) TypingRefusal(id, text string, keys, pre []string) error {
	if text == "" {
		return nil
	}
	a, ok := n.pane.view.Agent(id)
	if !ok || n.pane.CanTypeText(a.PaneID) {
		return nil
	}
	if len(pre) == 0 && len(keys) == 1 && keys[0] == "enter" {
		return nil
	}
	return sessionexec.Refusal(CannotType, CannotTypeMessage, nil)
}

const DialogMessage = "电脑上的终端正开着一个对话框（确认、选择列表等），这条消息没有发出去：先回答或关掉它再发。"

// DialogRefusal refuses a send into a pane whose screen (plain) shows a dialog, saying which: its first line, and
// notice when Enter only closes it (a send with dismiss_notice would close it and go through).
func DialogRefusal(plain string) error { return DialogRefusalOf(plain, true) }

// DialogRefusalOf is DialogRefusal for a screen read whole or only its bottom rows (bottomRead): those never make a
// notice, since the dialog's head and other options may be above them.
func DialogRefusalOf(plain string, whole bool) error {
	head, notice := screen.DialogHead(plain), whole && screen.NoticeOnly(plain)
	picker := whole && !notice && screen.EffortPickerShown(plain) // Esc closes it, nothing changed: dismiss_notice may (claude_modes.go)
	msg := DialogMessage
	if head != "" {
		msg = "电脑上的终端正开着一个对话框（「" + ClipDialog(head, 120) + "」），这条消息没有发出去："
		switch {
		case notice:
			msg += "它只是一条通知，按回车就关掉，可以让发送先关掉它再发。"
		case picker:
			msg += effortPickerNotice
		default:
			msg += "先回答或关掉它再发。"
		}
	}
	data := struct {
		Notice bool   `json:"notice"`
		Picker string `json:"picker,omitempty"`
		Dialog string `json:"dialog,omitempty"`
	}{Notice: notice || picker, Dialog: head}
	if picker {
		data.Picker = "effort"
	}
	return sessionexec.Refusal(screen.DialogOpen, msg, data)
}

func ClipDialog(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// closeNotices presses Enter on the notice shown at the bottom of pane (shown: its screen, with colors when ansi),
// and again on another notice that takes its place, up to NoticeTries; it returns the screen after. Enter goes in
// only on a notice, and once per notice: after each press the screen is read until the notice is gone or another
// one shows (noticeSettle), never again on the same one — a second Enter on Claude's input box would send its
// suggestion. A notice still there then refuses the send. A failed key press refuses it too: nothing was typed.
func (n Input) CloseNotices(ctx context.Context, pane, shown string, ansi bool) (string, error) {
	read := func() (string, error) {
		if ansi {
			if s, err := n.dialogs.ReadPaneANSI(ctx, pane, "visible", 60); err == nil {
				return s, nil
			}
		}
		return n.pane.view.ReadPane(ctx, pane, "visible", 60)
	}
	for try := 0; try < NoticeTries; try++ {
		plain := screen.Plain(shown)
		if !screen.NoticeOnly(plain) {
			return shown, nil
		}
		head := screen.DialogHead(plain)
		n.pane.view.Logf("closing a notice in %s before sending (dismiss_notice): %s", pane, head)
		if err := n.pane.SendKeys(ctx, pane, "enter"); err != nil {
			return "", DialogRefusal(plain)
		}
		n.dialogs.ForgetDialog(pane)
		gone := false
		for end := time.Now().Add(n.settle); ; {
			time.Sleep(n.settle / 10)
			s, err := read()
			if err != nil {
				return "", err
			}
			shown = s
			p := screen.Plain(s)
			if !screen.NoticeOnly(p) || screen.DialogHead(p) != head {
				gone = true
				break
			}
			if time.Now().After(end) {
				break
			}
		}
		if !gone {
			return "", DialogRefusal(screen.Plain(shown)) // Enter did not close it: not pressed again
		}
	}
	return shown, nil
}

func DraftMessage(draft string) string {
	if r := []rune(draft); len(r) > 200 {
		draft = string(r[:200]) + "…"
	}
	if draft == "" {
		return "电脑上的输入框里有没发出去的内容，这条消息没有发出去，免得拼在一起。"
	}
	return "电脑上的输入框里有没发出去的内容：「" + draft + "」。这条消息没有发出去，免得拼在一起。"
}

const (
	NotRunning = "not_running"
	NotInFront = "agent_not_in_front"
)

// Why a session is not running, beside proto.NotRunningEngine (not_running's data reason, apierr's reasonKeys, #17057):
// its folder is gone, its resume in a new tab never came up, its agent exited back to the shell.
const (
	NotRunningDirectoryGone = "directory_gone"
	NotRunningResumeTimeout = "resume_timeout"
	NotRunningAgentExited   = "agent_exited"
)

func NotRunningOn(ctx context.Context, engine string) error {
	return sessionexec.Refusal(NotRunning, i18n.T(i18n.From(ctx), "rpc-errors.not_running_engine", i18n.Args{"engine": engine}),
		map[string]string{"reason": proto.NotRunningEngine, "engine": engine})
}

const effortPickerNotice = "它是 Claude Code 的思考强度选择框，按 Esc 关掉不会改动任何设置，可以让发送先关掉它再发。"

// promptFailed is what a prompt to pane that failed with err answers, nil when it did not fail: the refusal when the host
// typed nothing, else that the message may have arrived. A pane found without its agent is reconciled first.
func (n Input) PromptFailed(id, pane string, err error) error {
	n.ReconcilePromptFailure(pane, err)
	if r := n.botmux.Refusal(err); r != nil {
		log.Printf("send %s: the host refused it, nothing typed: %v", id, err) // which check refused, in its words
		return r
	}
	return sessionexec.Uncertain(err)
}

// promptTyped registers text as the message now in pane. followed: the send runs on to look for it (#36087).
func (n Input) PromptTyped(ctx context.Context, id, pane, text string, followed bool) {
	n.directory.Input().Typed(pane, text)
	telemetry.NodeSendOf(ctx).Wrote(followed)
	n.lost.Clear(id) // the message the start could not deliver went in now, or another one
}

func (n Input) ReconcilePromptFailure(pane string, err error) {
	if errors.Is(err, ErrShellOnly) {
		n.dialogs.RefreshPaneAfterExit(pane, false)
	} else if errors.Is(err, host.ErrTerminalFinished) {
		n.dialogs.RefreshPaneAfterExit(pane, true)
	}
}

// prompt submits text to the agent in a pane. A host only prompts agents it detects (herdr); for the others (a compatible CLI)
// the text is pasted into the pane and enter pressed, only while a program other than a shell runs in front of it
// (typeable).
func (n Input) Prompt(ctx context.Context, pane, text string) error {
	err := n.pane.HostPrompt(ctx, pane, text)
	if err == nil || !errors.Is(err, host.ErrNoAgent) {
		return err
	}
	if err := n.Typeable(ctx, pane); err != nil {
		return err
	}
	paste := "\x1b[200~" + sessionexec.InertControls(text, host.InertEscape) + "\x1b[201~"
	if err := n.pane.SendText(ctx, pane, paste); err != nil {
		return err
	}
	time.Sleep(150 * time.Millisecond) // the TUI takes the pasted text before the enter that submits it
	return n.pane.SendKeys(ctx, pane, "enter")
}

// ErrShellOnly: the pane runs nothing but a shell in front (its agent exited), which would run typed text as a
// command; nothing was typed (#1185).
var ErrShellOnly = errors.New("only a shell in the pane")

// typeable: a pane whose agent the host does not know takes typed text only while a program other than a shell runs
// in front of it. The shell itself is in front once the agent exits, so "any process" is not enough, and pasting does
// not help: the enter after it runs the whole paste. A host that cannot say, or a failed check, types nothing.
func (n Input) Typeable(ctx context.Context, pane string) error {
	h, ref, err := n.pane.view.PaneHost(pane)
	if err != nil {
		return err
	}
	f, ok := h.(host.ForegroundNamer)
	if !ok {
		return host.Mark(fmt.Errorf("%s cannot say what runs in %s", h.Kind(), pane), host.ErrNotDelivered)
	}
	names, err := f.PaneForeground(ctx, ref)
	if err != nil {
		return host.Mark(fmt.Errorf("cannot check what runs in %s: %w", pane, err), host.ErrNotDelivered)
	}
	for _, name := range names {
		if !host.ShellProgram(name) {
			return nil
		}
	}
	return host.Mark(host.Mark(fmt.Errorf("no agent runs in %s, only %q", pane, names), host.ErrNotDelivered), ErrShellOnly)
}

// stoppedRefusal refuses a send to session id's stopped agent: nothing was typed.
func StoppedRefusal(id string) error {
	log.Printf("send %s: the agent has stopped: refused, nothing typed", id)
	return sessionexec.Refusal(proto.CodeAgentStopped, "这个 Agent 已经停了：对话和终端还在，它不再收消息，这次没有发送。要它接着做，在它的终端页点「恢复」。",
		nil)
}
