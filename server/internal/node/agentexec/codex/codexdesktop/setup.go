package codexdesktop

import (
	"context"
	"errors"
	"fmt"
	"runtime"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexrewrite"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
)

// FinishSetup recovers initial setup on the original native thread. Requested values are kept
// separately from confirmed settings, so a failed readback never silently sends its first message on another model.
func (n *Driver) FinishSetup(ctx context.Context, id string, src Source, store *record.Store) error {
	state, _ := store.Get(id)
	model, effort := state.DesktopPendingModel(), state.DesktopPendingEffort()
	if model == "" && effort == "" {
		return nil
	}
	// Keep the original queue-only contract even if the follower appears after restart.
	if state.DesktopSeedRetry() != nil || (runtime.GOOS == "windows" && !CodexDesktopBusAvailable(src.Home())) {
		if err := n.verifySeed(ctx, src.Home(), src.Thread(), model, effort); err != nil {
			if state.DesktopSeedRetry() == nil || !*state.DesktopSeedRetry() || !codexrewrite.IsUUID(src.Thread()) || state.Launcher() != Launcher {
				return err
			}
			cli := CodexDesktopQueueCLI(src.Home())
			if cli == "" {
				return CodexDesktopUnavailable(ctx)
			}
			if err := WithServer(ctx, cli, src.Home(), state.Cwd(), func(call AppCall) error {
				return RecoverSeed(ctx, call, src.Thread(), ClientName, model, effort)
			}); err != nil {
				return err
			}
			// An acknowledged update must never be repeated for a delayed readback.
			store.NoteDesktopSeed(id, model, effort, false)
			if err := n.verifySeed(ctx, src.Home(), src.Thread(), model, effort); err != nil {
				return err
			}
		}
	} else if err := n.applySettings(ctx, id, src, model, effort); err != nil {
		return err
	}
	store.NoteDesktopSeed(id, model, effort, true)
	return nil
}

// StartChat runs `codex app-server` (stdio, JSON lines) in dir for home, starts a thread there and names it
// title, which writes it, then ends the app-server. It never starts a turn.
// The sidebar cache may predate this thread. A queue cannot correct the model
// after delivery, so verify the saved selection before sending the first turn.
func (n *Driver) verifySeed(ctx context.Context, home, thread, model, effort string) error {
	if !codexrewrite.IsUUID(thread) {
		return errors.New("invalid desktop thread ID")
	}
	m, e, ok, err := n.history.Saved(ctx, home, thread)
	if err != nil {
		return fmt.Errorf("read Codex Desktop settings: %w", err)
	}

	return CheckSettings(ok, model, effort, m, e)
}

// Use the same installation to seed and queue a Windows chat. An older CLI
// under LocalAppData may still be present after the packaged app updates.
func StartCLI(home string, find func() (string, error)) (cli string, windowsQueue bool, err error) {
	if runtime.GOOS == "windows" && !CodexDesktopBusAvailable(home) {
		cli = CodexDesktopQueueCLI(home)
		if cli == "" {
			return "", false, errors.New("no Codex Desktop queue for this profile")
		}
		return cli, true, nil
	}
	if runtime.GOOS != "windows" && !CodexDesktopAvailable(home) {
		return "", false, errors.New("Codex Desktop is unavailable")
	}
	cli, err = find()
	return cli, false, err
}

// Launcher is the launcher a computer whose Codex App runs offers (launchers.list), LauncherSource its Source;
// ClientName is the client name the chats are started with, which Codex writes as their originator.
const (
	Launcher       = "codex-app"
	LauncherSource = "codex_app"
)
