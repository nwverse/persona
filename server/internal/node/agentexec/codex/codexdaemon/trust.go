package codexdaemon

import (
	"context"
	"errors"
	"fmt"

	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhooks"
)

// The hooks/list wire entry shape and trust/doctor issue analysis live in
// agentexec/codex/codexhooks. The Codex remote RPC stays here (#33387, Wave 4).
func (c *Remote) CodexHooksTrust(ctx context.Context, timeout time.Duration) ([]codexhooks.HooksListEntry, error) {
	c.mu.Lock()
	wire, ready, userAgent, platformOs := c.wire, c.ready, c.userAgent, c.platformOs
	c.mu.Unlock()
	// claude-codex adapts Claude Code onto the Codex app-server protocol: its
	// hooks/list reads Claude's settings.json and it never loads CODEX_HOME/hooks.json
	// (Persona's Claude hooks are verified separately by the Claude doctor checks).
	if !ready || wire == nil || c.pool != nil && codexhooks.IsClaudeCodexInit(userAgent, platformOs, "persona", c.pool.version) {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var reply struct {
		Data *[]codexhooks.HooksListEntry `json:"data"`
	}
	err := wire.Call(ctx, "hooks/list", map[string][]string{"cwds": []string{}}, &reply)
	var rpcErr refusedError
	if errors.As(err, &rpcErr) && rpcErr.RPCCode() == -32601 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if reply.Data == nil {
		return nil, fmt.Errorf("hooks/list: missing data")
	}
	return *reply.Data, nil
}
