package node

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
)

const (
	tmuxPaneEnv           = "TMUX_PANE"
	orcaTerminalHandleEnv = "ORCA_TERMINAL_HANDLE"
)

// WithCodexScanForTest controls completeness of an empty process table on one test node.
func WithCodexScanForTest(complete func() bool) NodeOption {
	return func(n *Node) {
		if testing.Testing() {
			n.codexTable = processCompleteness(complete)
		}
	}
}

type processCompleteness func() bool

func (f processCompleteness) Processes() ([]codexdiscovery.Process, bool) { return nil, f() }
