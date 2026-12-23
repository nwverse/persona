package assistantwire

// CodeModeLevel is the closed wire set for assistant.code_mode_level.
type CodeModeLevel string

const (
	CodeModeLevelOff     CodeModeLevel = "off"
	CodeModeLevelRead    CodeModeLevel = "read"
	CodeModeLevelWrite   CodeModeLevel = "write"
	CodeModeLevelPrimary CodeModeLevel = "primary"
)

func (l CodeModeLevel) Valid() bool {
	switch l {
	case CodeModeLevelOff, CodeModeLevelRead, CodeModeLevelWrite, CodeModeLevelPrimary:
		return true
	default:
		return false
	}
}

func (l CodeModeLevel) AllowsRead() bool { return l.Valid() && l != CodeModeLevelOff }

func (l CodeModeLevel) AllowsWrite() bool {
	return l == CodeModeLevelWrite || l == CodeModeLevelPrimary
}

// ResolveCodeMode keeps profiles and discovery replies from older peers readable.
func ResolveCodeMode(level CodeModeLevel, legacy *bool) CodeModeLevel {
	if level.Valid() {
		return level
	}
	if legacy != nil && *legacy {
		return CodeModeLevelRead
	}
	return CodeModeLevelOff
}
