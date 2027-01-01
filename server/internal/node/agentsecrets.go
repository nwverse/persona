package node

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

func (n *Node) knownAgyDirs() []string {
	return writeboundary.KnownAgyDirs(n.agyDataRoot(), n.home)
}

// knownAgentDirs lists the Claude Code config directories and Codex homes the node knows of now, expanded and
// absolute: the defaults, the session scope's, those seen in running processes and those the hub configured.
func (n *Node) knownAgentDirs() (claude, codex []string) {
	add := func(list []string, p string) []string {
		if p = proto.ExpandHome(strings.TrimSpace(p), n.home); p != "" && filepath.IsAbs(p) {
			p = filepath.Clean(p)
			if !slices.Contains(list, p) {
				list = append(list, p)
			}
		}
		return list
	}
	if n.sessionScope != nil {
		claude = add(claude, n.sessionScope.claude)
		codex = add(codex, n.sessionScope.codex)
	}
	claude = add(claude, os.Getenv("CLAUDE_CONFIG_DIR"))
	codex = add(codex, os.Getenv("CODEX_HOME"))
	if n.home != "" {
		claude = add(claude, nodeclient.ClaudeDir(n.home))
		claude = add(claude, filepath.Join(n.home, ".claude"))
		codex = add(codex, filepath.Join(n.home, ".codex"))
	}
	for _, c := range n.claudeDirsOwner().CredentialDirs() {
		claude = add(claude, c)
	}
	if r := n.codexPool; r != nil {
		cfg := r.Inventory()
		for _, h := range cfg.Homes {
			codex = add(codex, h)
		}
		for _, s := range cfg.Servers {
			codex = add(codex, s.Home)
		}
		if cfg.LegacyHome != "" {
			codex = add(codex, cfg.LegacyHome)
		}
		for _, s := range r.Sources() {
			codex = add(codex, s.Home())
		}
	}
	return claude, codex
}
