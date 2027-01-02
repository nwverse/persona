package runtimehost

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// Bounds on a runtime's launchers. A display name is as long as a provider's may be (the manager's maxDisplayName).
const (
	maxRuntimeLaunchers    = 64
	MaxLauncherModels      = 200
	MaxLauncherText        = 200
	maxLauncherDisplayName = 64
)

// CleanLaunchers keeps unique runtime launchers with shell or runtime-id names, valid agents, clipped text and bounded
// lists. Permission modes are Persona's once read (proto.PermissionModeSet).
func CleanLaunchers(list []runtimewire.Launcher) []runtimewire.Launcher {
	return runtimeextras.FilterLaunchers(list, maxRuntimeLaunchers, shellcmd.NameRe.MatchString, runtimeowner.ValidID, func(l runtimewire.Launcher) (string, string) { return l.Name, l.Agent },
		func(l *runtimewire.Launcher) {
			l.Model = runtimeextras.ClipText(l.Model, MaxLauncherText)
			l.DisplayName = runtimeextras.ClipText(l.DisplayName, maxLauncherDisplayName)
			if !shellcmd.NameRe.MatchString(l.AssistantFor) { // a launcher's name, or none
				l.AssistantFor = ""
			}
			l.Models = runtimeextras.CleanLauncherModels(l.Models, MaxLauncherModels, MaxLauncherText, runtimeextras.ClipText, modelpool.ValidateModeEffort)
		})
}

// Bounds on what a runtime's workspace list may carry.
const (
	maxRuntimeWorkspaces = 2000
	maxWorkspacePath     = 4096
)

// CleanWorkspaces keeps the workspaces a runtime may list: valid ids, once each, absolute folders, a kind the node
// knows (anything else is a folder), text clipped, the list bounded.
func CleanWorkspaces(list []runtimeowner.Workspace) []runtimeowner.Workspace {
	clip := func(s string, max int) string {
		if r := []rune(strings.TrimSpace(s)); len(r) > max {
			return string(r[:max])
		}
		return strings.TrimSpace(s)
	}
	dir := func(p string) string {
		if p = strings.TrimSpace(p); !filepath.IsAbs(p) || len(p) > maxWorkspacePath {
			return ""
		}
		return filepath.Clean(p)
	}
	out := make([]runtimeowner.Workspace, 0, min(len(list), maxRuntimeWorkspaces))
	seen := map[string]bool{}
	for _, w := range list {
		if len(out) == maxRuntimeWorkspaces {
			break
		}
		cwd := dir(w.Cwd())
		if !runtimeowner.ValidID(w.ID()) || seen[w.ID()] || cwd == "" {
			continue
		}
		seen[w.ID()] = true
		pinned := ""
		if at, err := time.Parse(time.RFC3339Nano, w.PinnedAt()); err == nil && !at.IsZero() {
			pinned = at.UTC().Format(time.RFC3339Nano)
		}
		kind := w.Kind()
		switch kind {
		case runtimeowner.WorkspaceCheckout, runtimeowner.WorkspaceWorktree:
		default:
			kind = runtimeowner.WorkspaceFolder
		}
		out = append(out, runtimeowner.NewWorkspace(w.ID(), cwd, kind).
			WithTitle(clip(w.Title(), MaxLauncherText)).
			WithBranch(clip(w.Branch(), localws.MaxBranch)).
			WithSpace(clip(w.SpaceID(), MaxLauncherText), clip(w.SpaceName(), MaxLauncherText)).
			WithRepoRoot(dir(w.RepoRoot())).
			WithOwned(w.Owned()).
			WithPinnedAt(pinned))
	}
	return out
}
