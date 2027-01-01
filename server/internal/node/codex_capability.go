package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
)

var codexCapReadOnly = codex.CapabilityReadOnly

// Terminal launchers share the same native policy table as app-server turns.
type codexCapabilitySpec codex.PolicySpec

func codexCapabilitySpecFor(level codex.Capability) codexCapabilitySpec {
	return codexCapabilitySpec(codex.SpecFor(level))
}

func (s codexCapabilitySpec) cliReadOnlyArgs() []string {
	return codex.PolicySpec(s).CLIReadOnlyArgs()
}

// codexModeIsReadOnly reports whether mode maps to the Codex readonly capability.
func codexModeIsReadOnly(mode string) bool {
	return codex.ModeIsReadOnly(mode)
}
