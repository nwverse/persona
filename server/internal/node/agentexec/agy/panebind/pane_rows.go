package panebind

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
)

const (
	agentName   = "agy"
	herdrSource = "herdr:antigravity_cli"
)

// ReportedConversation is the conversation the host names for an Antigravity row, "" for none.
func ReportedConversation(a host.Agent) string {
	s := a.AgentSession
	if a.Agent == agentName && s != nil && (s.Source == herdrSource || s.Source == PresenceSource) &&
		s.Agent == agentName && s.Kind == "id" && presenceUUIDRe.MatchString(s.Value) {
		return s.Value
	}
	return ""
}

// PaneRow is the row a as the pane book takes it.
func PaneRow(a host.Agent) panes.AgyRow { return panes.NewAgyRow(a.PaneID, ReportedConversation(a)) }

// PaneRows are those of agents that are Antigravity's.
func PaneRows(agents []host.Agent) []panes.AgyRow {
	var rows []panes.AgyRow
	for _, a := range agents {
		if a.Agent == agentName {
			rows = append(rows, PaneRow(a))
		}
	}
	return rows
}

func panePresenceReported(v panes.View, pane string) (string, bool) {
	if v == (panes.View{}) {
		return "", false
	}
	for _, a := range v.Agents() {
		if a.PaneID == pane && a.Agent == agentName && a.AgentSession != nil &&
			a.AgentSession.Source == PresenceSource && a.AgentSession.Value != "" {
			return a.AgentSession.Value, true
		}
	}
	for a := range v.HostAgents() {
		if a.PaneID == pane && a.Agent == agentName && a.AgentSession != nil &&
			a.AgentSession.Source == PresenceSource && a.AgentSession.Value != "" {
			return a.AgentSession.Value, true
		}
	}
	return "", false
}

// DirectForeground reports whether conversation is directly open as the foreground TUI session of pane
// (e.g. via `agy --conversation <subagent-id>` or a terminal host resuming a subagent ID) rather than
// running as a background built-in subagent inside its parent's agy process.
// lockState must inspect the kernel presence flock directly (PresenceLockState), not open brain
// directories, because a parent agy process may open a running subagent's brain directory.
func DirectForeground(
	pane, dir, conversation string,
	v panes.View,
	lockState func(string) LockState,
	scanSupported bool,
	paneHost func(pane string) (host.Host, host.PaneRef, error),
	presenceOf func(context.Context, int) string,
) bool {
	if dir == "" || conversation == "" || lockState == nil {
		return false
	}
	lockPath := filepath.Join(dir, "presence", strings.ToLower(conversation)+".lock")
	if lockState(lockPath) != LockHeld {
		return false
	}
	if pane == "" {
		return true
	}
	if presence, ok := panePresenceReported(v, pane); ok {
		return strings.EqualFold(presence, conversation)
	}
	if paneHost == nil || !scanSupported {
		return true
	}
	h, ref, err := paneHost(pane)
	if err != nil || h == nil {
		return true
	}
	if h.Kind() == host.Tmux || h.Kind() == host.Botmux {
		return true
	}
	pctx, cancel := context.WithTimeout(context.Background(), ProbeTimeout)
	defer cancel()
	pids, err := h.PaneProcesses(pctx, ref)
	if err != nil || len(pids) == 0 {
		return false
	}
	found := PresenceForPane(pctx, func(context.Context) ([]int, error) { return pids, nil }, presenceOf)
	return found != "" && strings.EqualFold(found, conversation)
}
