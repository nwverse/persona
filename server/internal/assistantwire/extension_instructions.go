package assistantwire

// WorkspacePlugins is the plugins.assistant response. It keeps legacy inline instructions separate from opt-in skill excerpts.
type WorkspacePlugins struct {
	Instructions      string                      `json:"instructions"`
	InstructionBlocks []ExtensionInstructionBlock `json:"instruction_blocks"`
	// Skills is forwarded intact to the node, including fields unknown to this assistant.
	Skills RawPayload `json:"skills"`
}

// ExtensionInstructionBlock is one enabled extension's aggregated assistant instruction block.
// Concatenating every block's Content reproduces the exact inline instructions string.
type ExtensionInstructionBlock struct {
	Extension   string `json:"extension"`
	DisplayName string `json:"display_name,omitempty"`
	Summary     string `json:"summary,omitempty"`
	Content     string `json:"content"`
	Body        string `json:"body,omitempty"`
}

// SkillRule describes the single shared excerpt of a packaged SKILL.md.
// Only the extension manager supplies this metadata. A node also needs the
// assistant's separate per-directory approval of the source hash.
type SkillRule struct {
	GateTool  string `json:"gate_tool,omitempty"`
	Source    string `json:"source"`
	Tool      string `json:"tool,omitempty"`
	Command   string `json:"command,omitempty"`
	Connector string `json:"connector,omitempty"`
}
