package node

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/host"
)

// A resident terminal server has its own environment. The plain CLI gets the
// companion's validated system default only in a private POSIX start script.
// Never copy node credentials into the pane, persist a proxy in a resume line,
// or replace a managed command, shell function or alias with a direct exec.
func (n *Node) workAgentStartCommand(ctx context.Context, launch host.Launcher, kind, command, cmd string, shells ...string) string {
	plain := n.agentStartCommand(cmd, localShellQuote, shells...)
	if kind != agyAgent || command != agyAgent || !n.typesStartFile(launch, shells...) || !takesAssign(shells...) {
		return plain
	}
	for _, sh := range shells {
		if strings.TrimPrefix(filepath.Base(sh), "-") == "fish" {
			return plain
		}
	}
	env := withSystemProxyEnv(ctx, nil)
	if len(env) == 0 {
		return plain
	}

	// Assign only for the lifetime of this command. Keep the pane's bypass
	// lists alongside system exceptions and the local tool connections.
	var prefix strings.Builder
	for _, kv := range env {
		k, value, _ := strings.Cut(kv, "=")
		prefix.WriteString(k + "=")
		if k == "NO_PROXY" || k == "no_proxy" {
			prefix.WriteString(`"${` + k + `:+$` + k + `,}"`)
		}
		prefix.WriteString(shellQuote(value) + " ")
	}
	// Evaluate in the pane after its startup files. Even one empty proxy
	// assignment opts out of every fallback, including the other case.
	const explicit = `"${HTTP_PROXY+x}${http_proxy+x}${HTTPS_PROXY+x}${https_proxy+x}${ALL_PROXY+x}${all_proxy+x}"`
	withProxy := n.agentStartCommand(prefix.String()+cmd, localShellQuote, shells...)
	return "if [ -z " + explicit + ` ] && [ -x "$(command -v agy)" ]; then ` + withProxy + "; else " + plain + "; fi"
}
