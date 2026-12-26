package node

import (
	"context"
	"os"
	"slices"
)

// Restrict the fallback to a live Codex binding, never a cached pane, and
// check again after the herdr RPC in case the pane changed hands.
func (n *Node) harmonyCodexCaller(reqPane, thread, claimed string, verify func(string) bool) string {
	for _, pane := range n.livePanes() {
		if reqPane != "" && pane != reqPane {
			continue
		}
		id := n.sessionOfPane(pane)
		if id == "" || (claimed != "" && claimed != id) || !n.codexSessionMatchesThread(id, thread) || n.isAssistantSession(id) {
			continue
		}
		n.mu.Lock()
		codex := n.agents[id].Agent == "codex"
		n.mu.Unlock()
		if codex && verify(pane) && n.sessionOfPane(pane) == id {
			return id
		}
	}
	return ""
}

// harmonyCodexLineage accepts only a live pane of this herdr server. The
// kernel must place the caller below Codex, the pane shell and the server
// that answered the socket RPC, in that order. Never use the claimed pane
// or thread alone, or substitute a shell for contrary foreground evidence.
func (n *Node) harmonyCodexLineage(ctx context.Context, pane string, line []int) bool {
	h, ref, err := n.paneHost(pane)
	if err != nil {
		return false
	}
	classic, ok := h.(*herdrHost)
	if !ok {
		return false
	}
	route, err := classic.Target(ctx, ref.ID)
	if err != nil {
		return false
	}
	c := route.Client()
	shell, fg, err := c.PaneShellProcesses(ctx, route.PaneID())
	if err != nil || len(fg) != 0 {
		return false
	}
	shell, ok = translateHerdrPIDChecked(c, shell)
	if !ok {
		return false
	}
	// Compare against the node's installation, never a basename or the
	// calling shell's PATH. Follow symlinks used by package managers.
	installed, err := os.Stat(agentExecutableOnDisk("codex"))
	if err != nil {
		return false
	}
	return codexUnderShell(line, shell, c.PeerPID(), nodeLineage(), func(pid int) bool {
		path, err := processExecPath(pid)
		if err != nil {
			return false
		}
		return sameCodexFile(installed, path)
	})
}

func sameCodexFile(installed os.FileInfo, path string) bool {
	exe, err := os.Stat(path)
	return err == nil && os.SameFile(installed, exe)
}

func codexUnderShell(line []int, shell, server int, node []int, isCodex func(int) bool) bool {
	i := slices.Index(line, shell)
	if shell <= 1 || server <= 1 || i < 1 || i+1 >= len(line) || line[i+1] != server || slices.Contains(node, shell) {
		return false
	}
	return slices.ContainsFunc(line[1:i+1], isCodex)
}
