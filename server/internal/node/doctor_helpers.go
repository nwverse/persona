package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/proto"
)

// The node root keeps the unexported helpers still referenced by baseline-pinned
// or out-of-slice root tests and neighboring wiring. Implementations live in
// machineops/doctor.

func shorten(s string, n int) string { return doctor.Shorten(s, n) }

func shellFirstWord(cmd string) string { return doctor.ShellFirstWord(cmd) }

func checkGenerated(opts DoctorOptions) []DoctorCheck {
	ensureDoctorPorts(&opts)
	return doctor.CheckGenerated(opts)
}

func checkAgentSandbox(dir string) DoctorCheck {
	return doctor.CheckAgentSandbox(dir, i18n.Default, agentSandboxOn, agentSandboxProbe, sandboxStatusPort)
}

func extensionHookOwner(dataDir, program string) string {
	return doctor.ExtensionHookOwner(dataDir, program, func(root, id string) bool {
		return (&pluginHost{dir: root}).owns(id)
	})
}

func checkGlobalPermissionHooksIn(configDir, dataDir string, lang i18n.Lang) DoctorCheck {
	return doctor.CheckGlobalPermissionHooksIn(configDir, dataDir, lang, extensionHookOwner)
}

// sandboxStatusPort adapts the root's richer persisted record to the doctor shape.
func sandboxStatusPort(dir string) map[string]doctor.SandboxStatus {
	root := readAgentSandboxStatus(dir)
	out := make(map[string]doctor.SandboxStatus, len(root))
	for k, v := range root {
		out[k] = doctor.SandboxStatus{At: v.At, AgentStatus: v.AgentStatus}
	}
	return out
}

func checkOrcaIn(ctx context.Context, orca func(context.Context) proto.Engine, lang i18n.Lang) (DoctorCheck, bool) {
	return doctor.CheckOrcaIn(ctx, orca, lang)
}
