package assistantwire

// CapabilityKind identifies the unit counted or configured by the Manager.
type CapabilityKind string

const (
	CapabilityTool      CapabilityKind = "tool"
	CapabilityMCPServer CapabilityKind = "mcp_server"
	CapabilitySkill     CapabilityKind = "skill"
)

// Valid reports whether k is a supported capability kind.
func (k CapabilityKind) Valid() bool {
	switch k {
	case CapabilityTool, CapabilityMCPServer, CapabilitySkill:
		return true
	default:
		return false
	}
}
