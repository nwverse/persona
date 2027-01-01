package modelswitch

import (
	"github.com/nwverse/persona/server/internal/nodeclient"

	"github.com/nwverse/persona/server/internal/compat"
)

// assistantOnlyEnv is what an Agent never takes over from its pane: what the node gives the assistant's processes alone
// (assistant_start.go, assistant_codex_spawn.go, assistant_mcp.go, assistant_guest.go, larkgate_env.go), and what a
// running Claude Code sets for every program it runs, marking it as that Claude's. The older spelling of each Persona
// variable goes too (assistantOnlyEnvNames). An Agent that wants CLAUDE_CODE_AUTO_COMPACT_WINDOW or ENABLE_TOOL_SEARCH
// gets them from its launcher or Claude Code's settings, not from the pane.
func AssistantEnvNames(trackKindEnv, categoriesEnv string) []string {
	assistantOnlyEnv := []string{
		ModelSourceEnv, ModelSourceBinEnv,
		"PERSONA_ASSISTANT", "PERSONA_ASSISTANT_BIN", "PERSONA_SESSION_ID", "PERSONA_SPACE", trackKindEnv, categoriesEnv, nodeclient.CategoriesFileEnv, "PERSONA_GUEST",
		"PERSONA_MAIN_WRITE_BOUNDARY", "PERSONA_DISPATCH_READONLY", // only the main conversation or a readonly dispatch sets these for its own hooks
		"CLAUDE_CODE_AUTO_COMPACT_WINDOW", "ENABLE_TOOL_SEARCH",
		"CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_EXECPATH", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_CHILD_SESSION",
		"CLAUDE_CODE_SESSION_ATTENDED", "CLAUDE_CODE_MESSAGING_SOCKET", "CLAUDE_CODE_MESSAGING_TOKEN", "CLAUDE_EFFORT",
		"CLAUDE_PID", "CLAUDE_PLUGIN_DATA",
	}
	var out []string
	for _, k := range assistantOnlyEnv {
		current, legacy := compat.EnvNames(k)
		out = append(out, current)
		if legacy != current {
			out = append(out, legacy)
		}
	}
	return out
}
