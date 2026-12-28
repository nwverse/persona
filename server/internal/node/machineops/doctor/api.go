package doctor

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// DoctorDialTimeout bounds every local socket probe the doctor makes.
const DoctorDialTimeout = 3 * time.Second

// Exported thin entry points for the node-root wiring and its retained tests.
// They are the same pure rules Run uses; the root injects its machine ports for
// the checks that need the node kernel.

// Shorten cuts s to at most n runes, with … when it cut.
func Shorten(s string, n int) string { return shorten(s, n) }

// ShellFirstWord is the first program word of a shell command line.
func ShellFirstWord(cmd string) string { return shellFirstWord(cmd) }

// ConfigCommands returns the programs a settings/hooks JSON config runs.
func ConfigCommands(b []byte) []string { return configCommands(b) }

// CheckNodeSocketIn renders the node.sock check in lang.
func CheckNodeSocketIn(ctx context.Context, path string, lang i18n.Lang) Check {
	return checkNodeSocketIn(ctx, path, lang)
}

// CheckRuntimeSocketIn renders the runtime.sock check in lang.
func CheckRuntimeSocketIn(ctx context.Context, path string, lang i18n.Lang) Check {
	return checkRuntimeSocketIn(ctx, path, lang)
}

// CheckOrcaIn renders the orca check; ok is false when this machine has no Orca.
func CheckOrcaIn(ctx context.Context, orca func(context.Context) proto.Engine, lang i18n.Lang) (Check, bool) {
	return checkOrcaIn(ctx, orca, lang)
}

// CheckCommandPathsIn renders the command-paths check.
func CheckCommandPathsIn(dir string, lang i18n.Lang) Check {
	return checkCommandPathsIn(dir, lang)
}

// CheckGenerated renders the generated-file group checks.
func CheckGenerated(opts Options) []Check { return checkGenerated(opts) }

// CheckGlobalPermissionHooksIn renders the global permission-hooks check.
func CheckGlobalPermissionHooksIn(configDir, dataDir string, lang i18n.Lang, owner func(string, string) string) Check {
	return checkGlobalPermissionHooksIn(configDir, dataDir, lang, owner)
}

// CheckAgentSandbox renders the agent-sandbox check with explicit machine ports.
func CheckAgentSandbox(dir string, lang i18n.Lang, onOf func(string) (bool, string), probe func() sandbox.Support, readStatus func(string) map[string]SandboxStatus) Check {
	return checkAgentSandbox(dir, lang, onOf, probe, readStatus)
}

// CodexHooksFileIssues validates one Codex home's hooks.json.
func CodexHooksFileIssues(home string, lang i18n.Lang, installed *bool) []string {
	return codexHooksFileIssues(home, lang, installed)
}
