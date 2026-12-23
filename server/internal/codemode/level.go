package codemode

import "github.com/nwverse/persona/server/internal/assistantwire"

// Level is the session capability shared with tool discovery and settings.
type Level = assistantwire.CodeModeLevel

const (
	LevelOff     = assistantwire.CodeModeOff
	LevelRead    = assistantwire.CodeModeRead
	LevelWrite   = assistantwire.CodeModeWrite
	LevelPrimary = assistantwire.CodeModePrimary
)

func Resolve(level string, legacy *bool) Level {
	return assistantwire.ResolveCodeModeLevel(level, legacy)
}

func Parse(raw string) Level { return assistantwire.ParseCodeModeLevel(raw) }
