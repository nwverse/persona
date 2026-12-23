package codemode

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Level is the closed set of code execution capabilities exposed by the
// assistant.code_mode setting. An empty value is treated as the upstream
// default, off, when read from older profiles.
type Level = assistantwire.CodeModeLevel

const (
	LevelOff     = assistantwire.CodeModeLevelOff
	LevelRead    = assistantwire.CodeModeLevelRead
	LevelWrite   = assistantwire.CodeModeLevelWrite
	LevelPrimary = assistantwire.CodeModeLevelPrimary
)

func Valid(l Level) bool       { return l.Valid() }
func AllowsRead(l Level) bool  { return l.AllowsRead() }
func AllowsWrite(l Level) bool { return l.AllowsWrite() }

// Resolve combines the additive level field with the legacy bool field. New
// profiles use level, while old true/false and an absent value remain readable.
func Resolve(level string, legacy *bool) Level {
	return assistantwire.ResolveCodeMode(Level(level), legacy)
}

func Parse(raw string) Level {
	l := Level(raw)
	if !l.Valid() {
		return LevelOff
	}
	return l
}

// ParseJSON accepts the V2 string and legacy bool/null setting values.
func ParseJSON(raw []byte) (Level, error) {
	trimmed := bytes.TrimSpace(raw)
	if bytes.Equal(trimmed, []byte("null")) || len(trimmed) == 0 {
		return LevelOff, nil
	}
	var text string
	if json.Unmarshal(trimmed, &text) == nil {
		level := Level(text)
		if level.Valid() {
			return level, nil
		}
		return LevelOff, fmt.Errorf("code mode level must be off, read, write or primary")
	}
	var legacy bool
	if json.Unmarshal(trimmed, &legacy) == nil {
		if legacy {
			return LevelRead, nil
		}
		return LevelOff, nil
	}
	return LevelOff, fmt.Errorf("code mode level must be off, read, write or primary")
}
