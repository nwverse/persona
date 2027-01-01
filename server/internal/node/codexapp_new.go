package node

import (
	"cmp"
	"context"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	desktopws "github.com/nwverse/persona/server/internal/node/taskworkspace/desktop"
	"github.com/nwverse/persona/server/internal/proto"
)

// codexAppModelLocked says why New Agent's model does not apply to the launcher; codexAppCheckMsg why Settings ›
// Models' Test has nothing to run for it.
const (
	codexAppModelLocked = "Codex App 用它自己选的模型运行这个对话。"
	codexAppCheckMsg    = "这个启动器在 Codex App 里新开对话，用的是 App 自己的设置，没有可以单独测试的命令。"
)

var (

	// codexAppCLI is the Codex CLI the App bundles (the same version as the App's own app-server), else one on PATH or
	// where Codex installs (a variable: tests use their own).
	codexAppCLI = func() (string, error) {
		if p := codexAppCLIOnDisk(); p != "" {
			return p, nil
		}
		return agentPrograms.Lookup("codex", localShell, bundledCodexCLI)
	}

	// bundledCodexCLI is the Codex CLI a desktop app bundles on a Mac, "" when there is none (a variable: tests use
	// their own). Its base name is codex, so herdr, codex-start and codexEffortInherited take it for plain codex.
	bundledCodexCLI = func() string {
		if paths := codexdesktop.BundledCodexCLIs(); len(paths) > 0 {
			return paths[0]
		}
		return ""
	}
)

// Find the chat creation CLI without running shell startup files.
func codexAppCLIOnDisk() string {
	if runtime.GOOS == "windows" {
		if p := codexstart.BundledAppCLI(); p != "" {
			return p
		}
	}
	if p := bundledCodexCLI(); p != "" {
		return p
	}
	return agentPrograms.OnDisk("codex")
}

// isCodexAppLauncher: name is the Codex App's launcher, not a login shell's of that name.
func isCodexAppLauncher(name string) bool {
	return name == codexdesktop.Launcher && !runtimeowner.ShellLauncherNames()[name]
}

// startInCodexApp starts a new chat in the Codex App for a start with its launcher; handled false for any other start
// (and a resume: a chat of the App is continued by a message, codex_desktop.go).
func (n *Node) startInCodexApp(ctx context.Context, p runtimeStartParams, nameHint string) (s *proto.Session, err error, handled bool) {
	if !isCodexAppLauncher(p.Launcher) || p.Resume != "" {
		return nil, nil, false
	}
	s, err = n.newCodexAppChat(ctx, p, nameHint)
	return s, err, true
}

func (n *Node) newCodexAppChat(ctx context.Context, p runtimeStartParams, nameHint string) (*proto.Session, error) {
	if n.sessionScope != nil {
		return nil, sessionexec.Refusal("desktop_scope_unavailable", "Desktop sessions are unavailable in a scoped node.", nil)
	}
	home := n.codexHome()
	projectID, err := codexdesktop.ParseProjectID(home, p.DesktopProjectID,
		func(h string) string { return canonicalCodexHome(h, "") },
		desktopws.ProjectID,
		func(h string) (codexdesktop.ProjectSnapshot, error) {
			return codexDesktopProjectSnapshot(h)
		})
	if err != nil {
		return nil, err
	}
	start, err := codexdesktop.Prepare(ctx, home, projectID, p.Prompt, p.Model, p.Effort, p.PermissionMode, codexAppCLI)
	if err != nil {
		return nil, err
	}
	prompt := start.Prompt()
	title := desktop.PromptTitle(cmp.Or(prompt, nameHint), "")
	dir, err := n.codexAppStartDir(p.Cwd, cmp.Or(prompt, nameHint))
	if err != nil {
		return nil, err
	}
	return n.codexApp.Create(ctx, start, dir, title, p.Prompt, n.state, n, n.codexPool.PublicID, codexhistory.RolloutPath)
}

// codexAppStartDir is where a new chat of the App runs: dir as for the desktop app's (desktopStartDir: there, or a new
// folder in one that is); with none, a folder of its own where the App keeps a chat in no project,
// ~/Documents/Codex/<date>/<slug of its first message's first line>, made now.
func (n *Node) codexAppStartDir(dir, first string) (string, error) {
	if strings.TrimSpace(dir) != "" {
		return n.desktopStartDir(dir)
	}
	return codexstart.NewChatHomeDir(n.home, first)
}
