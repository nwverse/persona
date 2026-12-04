package node

import "github.com/nwverse/persona/server/internal/proto"

// codexCapability is the closed capability level set mapped to Codex sandbox
// and approval settings, aligned with the unified capability table:
//   - readonly:  readOnly + networkAccess: true + approval never
//   - workspace: workspaceWrite + approval on-request
//   - full:      danger-full-access + approval never
//
// Keeping this table self-contained in one place avoids scattered mode branches
// and provides a clean boundary for the full runtime capability_map.
type codexCapability string

const (
	codexCapReadOnly  codexCapability = "readonly"
	codexCapWorkspace codexCapability = "workspace"
	codexCapFull      codexCapability = "full"
)

type codexCapabilitySpec struct {
	approval      string
	threadSandbox string
	turnType      string
	networkAccess bool
	writableRoots bool
}

var codexCapabilityTable = map[codexCapability]codexCapabilitySpec{
	codexCapReadOnly: {
		approval:      "never",
		threadSandbox: "read-only",
		turnType:      "readOnly",
		networkAccess: true,
	},
	codexCapWorkspace: {
		approval:      "on-request",
		threadSandbox: "workspace-write",
		turnType:      "workspaceWrite",
		networkAccess: false,
		writableRoots: true,
	},
	codexCapFull: {
		approval:      "never",
		threadSandbox: "danger-full-access",
		turnType:      "dangerFullAccess",
	},
}

// codexLegacyWorkspaceSpec preserves the existing untrusted/network-open
// workspace-write semantics for legacy "default" and "acceptEdits" modes while
// unified capability levels route through codexCapabilityTable.
var codexLegacyWorkspaceSpec = codexCapabilitySpec{
	approval:      "untrusted",
	threadSandbox: "workspace-write",
	turnType:      "workspaceWrite",
	networkAccess: true,
	writableRoots: true,
}

func codexCapabilitySpecFor(level codexCapability) codexCapabilitySpec {
	if spec, ok := codexCapabilityTable[level]; ok {
		return spec
	}
	return codexCapabilityTable[codexCapReadOnly]
}

// codexCapabilityOfMode classifies a unified capability level or legacy
// permission_mode string into its Codex capability level.
func codexCapabilityOfMode(mode string) (codexCapability, bool) {
	switch mode {
	case string(codexCapReadOnly), "read-only", proto.ModePlan:
		return codexCapReadOnly, true
	case string(codexCapWorkspace), "auto", proto.ModeDefault, "acceptEdits":
		return codexCapWorkspace, true
	case string(codexCapFull), proto.ModeBypass:
		return codexCapFull, true
	default:
		return "", false
	}
}

// codexModeIsReadOnly reports whether mode maps to the Codex readonly capability.
func codexModeIsReadOnly(mode string) bool {
	level, ok := codexCapabilityOfMode(mode)
	return ok && level == codexCapReadOnly
}

// codexPolicySpec resolves a unified capability level or legacy permission mode
// to its Codex thread/turn sandbox and approval specification.
func codexPolicySpec(mode string) codexCapabilitySpec {
	switch mode {
	case string(codexCapReadOnly), "read-only", proto.ModePlan:
		return codexCapabilitySpecFor(codexCapReadOnly)
	case string(codexCapWorkspace), "auto":
		return codexCapabilitySpecFor(codexCapWorkspace)
	case string(codexCapFull), proto.ModeBypass:
		return codexCapabilitySpecFor(codexCapFull)
	default:
		return codexLegacyWorkspaceSpec
	}
}

// sandboxPolicy builds the Codex app-server turn/start sandboxPolicy payload.
// Read-only turns never carry writableRoots, even if memDir is provided.
func (s codexCapabilitySpec) sandboxPolicy(memDir string) map[string]any {
	switch s.turnType {
	case "readOnly":
		return map[string]any{"type": "readOnly", "networkAccess": s.networkAccess}
	case "dangerFullAccess":
		return map[string]any{"type": "dangerFullAccess"}
	default:
		roots := []string{}
		if s.writableRoots && memDir != "" {
			roots = append(roots, memDir)
		}
		return map[string]any{
			"type":                "workspaceWrite",
			"writableRoots":       roots,
			"networkAccess":       s.networkAccess,
			"excludeTmpdirEnvVar": false,
			"excludeSlashTmp":     false,
		}
	}
}

// cliReadOnlyArgs returns the Codex CLI flags enforcing the mapped sandbox and
// approval policy on terminal launches.
func (s codexCapabilitySpec) cliReadOnlyArgs() []string {
	return []string{"--sandbox", s.threadSandbox, "--ask-for-approval", s.approval}
}
