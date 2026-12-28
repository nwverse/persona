package runtimeextras

import (
	"io"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/proto"
)

// AgyModelList reads the first row per ID in the Antigravity CLI catalog.
// It groups effort variants and includes context windows only when explicitly reported.
func AgyModelList(r io.Reader) ([]proto.AgentModel, map[string]int, error) {
	return agy.ParseModelListWithWindows(r, transcriptindex.ParseAgyModelWindow)
}
func ShellLauncherConflicts(runtime, shell []proto.Launcher) []proto.Launcher {
	names := make(map[string]int, len(shell))
	for i, launcher := range shell {
		names[launcher.Name] = i
	}
	var conflicts []proto.Launcher
	for _, launcher := range runtime {
		if i, exists := names[launcher.Name]; exists &&
			!shell[i].RuntimeFallback && !runtimereg.PathWrapperOf(shell[i], launcher) {
			conflicts = append(conflicts, launcher)
		}
	}
	return conflicts
}
func ApplyAgyShellAssistantMetadata(launchers []proto.Launcher, agyRuntime *proto.Launcher, isWrapper func(string) bool) {
	if agyRuntime == nil {
		return
	}
	for i := range launchers {
		launcher := &launchers[i]
		if launcher.Agent == agyAgentID && !launcher.RemoteAgent && !launcher.Assistant && isWrapper(launcher.Name) {
			launcher.Assistant = true
			launcher.SupervisionPolicy = agyRuntime.SupervisionPolicy
			if launcher.PermissionModes == 0 && agyRuntime.PermissionModes != 0 {
				launcher.PermissionModes = agyRuntime.PermissionModes
			}
			if launcher.Name == agyAgentID && launcher.Model == "" && agyRuntime.Model != "" {
				launcher.Model = agyRuntime.Model
			}
		}
	}
}
