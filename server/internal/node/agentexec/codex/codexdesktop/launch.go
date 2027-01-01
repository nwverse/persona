package codexdesktop

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"runtime"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// A new chat in the Codex App, started from the phone (docs/integrations/codex.md "New chats in the Codex App", #5726). The
// App takes no chat with a first message from outside: codex://new only fills its composer, and its codex_app MCP
// channel takes only the App's own processes. It does list any chat its Codex home has from an interactive source
// (vscode among them: what an app-server's threads are), opens one at codex://threads/<id>, and runs a turn in one it
// has loaded when a follower asks (thread-follower-start-turn, codex_desktop.go). So a start with codexdesktop.Launcher:
//
//  1. starts the chat with the App's own codex (its bundled CLI, as `codex app-server` over stdio, client
//     codexdesktop.ClientName): thread/start in the folder, then thread/name/set with the title, which writes the chat (Codex
//     writes one at its first turn otherwise); no model request; the app-server exits;
//  2. sends the first message as to any chat of the App (sendCodexDesktop): the App opens it (in front), and runs the
//     turn. Until then the App does not list it: a chat with no message is not in its sidebar.
//
// The chat is in the App's sidebar in the project its folder is in, or among the chats in no project, and the App runs
// it with its own settings. Persona lists it as one of the App's chats by its originator (codexdesktop.Origin.persona).

// OfferLauncher is list with the Codex App's launcher after it, on a computer whose App runs for this node's
// Codex home and where a Codex CLI to start chats with is found; added reports whether it was.
// A launcher of the login shell's with its name is left as it is: that one runs.
func OfferLauncher(list []proto.Launcher, scoped bool, home string, find func() (string, error)) (out []proto.Launcher, added bool) {
	if scoped || slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == Launcher }) {
		return list, false
	}
	if _, _, err := StartCLI(home, find); err != nil {
		return list, false
	}
	return append(slices.Clone(list), proto.Launcher{Name: Launcher, Source: LauncherSource, Agent: "codex", DisplayName: "Codex App"}), true
}

// Start describes a validated new chat on the App installation that will own it.
type Start struct {
	home, project, cli, prompt, model, effort string
	windowsQueue                              bool
}

func (s Start) Prompt() string { return s.prompt }

func Prepare(ctx context.Context, home, projectID, first, requestedModel, requestedEffort, permission string, find func() (string, error)) (*Start, error) {
	if !CodexDesktopAvailable(home) {
		return nil, CodexDesktopUnavailable(ctx)
	}
	gate := codexstart.NewChatStartGate(first, requestedModel, requestedEffort, permission)
	if gate.PlanMode() {
		// The App runs the chat in its own mode, and a plan waiting for approval there could not be answered here.
		return nil, Refusal("readonly_unsupported", i18n.T(i18n.Default, "rpc-errors.readonly_unsupported"))
	}
	prompt := gate.Prompt()
	if gate.EmptyPrompt() {
		// The App lists a chat once it has a message: one with none would be nowhere to be seen.
		return nil, refusal("codex_needs_prompt", "在 Codex App 里新开对话需要第一条消息，这次没有发送。", nil)
	}
	model, effort := gate.Model(), gate.Effort()
	if gate.HasModelSetting() && runtime.GOOS != "windows" && !CodexDesktopBusAvailable(home) {
		return nil, CodexDesktopUnavailable(ctx)
	}
	if gate.InvalidModel() {
		return nil, fmt.Errorf("invalid model %q", model)
	}
	cli, winQueue, err := StartCLI(home, find)
	if err != nil {
		return nil, fmt.Errorf("没找到 Codex（codex 命令），不能在 Codex App 里新开对话：%v", err)
	}

	return &Start{home, projectID, cli, prompt, model, effort, winQueue}, nil
}

// Create records the native thread before confirming settings and attempting its first message.
func (n *Driver) Create(ctx context.Context, start *Start, dir, title, first string, store *record.Store, media Attachments, publicIDFor func(string, string) string, pathFor func(string, string) string) (*proto.Session, error) {
	home, projectID, cli, model, effort, winQueue := start.home, start.project, start.cli, start.model, start.effort, start.windowsQueue
	backend := localws.LaunchFrom(ctx)
	if backend != nil {
		if err := backend.BeforeDispatch(""); err != nil {
			return nil, err
		}
	}
	var err error
	var thread string
	var seedRetry *bool
	if winQueue && (model != "" || effort != "") {
		thread, err = seedWithSettings(ctx, cli, home, dir, title, projectID, model, effort)
		seedRetry = new(err != nil)
		if err == nil {
			err = n.verifySeed(ctx, home, thread, model, effort)
		}
	} else if projectID == "" {
		thread, err = StartChat(ctx, cli, home, dir, title)
	} else {
		thread, err = startProjectChat(ctx, cli, home, dir, title, projectID)
	}
	if err != nil && !nodeclient.ValidSessionID(thread) {
		if sessionexec.MaybeDelivered(err) {
			return nil, err
		}
		return nil, fmt.Errorf("Codex 没能新开对话：%v", err)
	}
	if !nodeclient.ValidSessionID(thread) {
		return nil, uncertain(errors.New("Codex returned no valid identifier for the new desktop chat"))
	}
	s := &proto.Session{SessionID: publicIDFor(home, thread), Cwd: dir, Title: title, Agent: "codex",
		Launcher: Launcher, Status: proto.StatusIdle, StartedByPersona: true, UpdatedAt: time.Now().UTC()}
	pendingModel, pendingEffort := "", ""
	var seedRetryValue *bool
	if !winQueue || err != nil {
		pendingModel, pendingEffort = model, effort
		seedRetryValue = seedRetry
	}
	store.RecordCodexAppStart(s.SessionID, Launcher, dir, s.UpdatedAt, pendingModel, pendingEffort, seedRetryValue)
	if backend != nil {
		if receiptErr := backend.RecordLaunchSession(s.SessionID); receiptErr != nil {
			return nil, receiptErr
		}
	}
	if err != nil {
		return s, sessionexec.DesktopCreatedError(s, err, false)
	}
	log.Printf("new Codex App chat %s in %s", thread, dir)
	publicID := s.SessionID
	src := NewSource(home, thread, pathFor(home, thread))
	if err := n.FinishSetup(ctx, publicID, src, store); err != nil {
		log.Printf("new Codex App chat %s: initial settings (%q, %q) did not take: %v", thread, model, effort, err)
		return s, sessionexec.DesktopCreatedError(s, err, false)
	}
	pick := n.ledger.Desktop(publicID)
	s.Model, s.Effort = cmp.Or(pick.Model(), model), cmp.Or(pick.Effort(), effort)
	if err := n.Send(ctx, src, first, nil, false, media); err != nil {
		log.Printf("new Codex App chat %s: the first message did not go in: %v", thread, err)
		return s, sessionexec.DesktopCreatedError(s, err, true)
	}
	n.changes.Notify()
	s.Status = proto.StatusWorking
	return s, nil
}
