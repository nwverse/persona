package codemode

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// Level is the closed set of code execution capabilities exposed by the
// assistant.code_mode setting. An empty value is treated as the upstream
// default, off, when read from older profiles.
type Level string

const (
	LevelOff     Level = "off"
	LevelRead    Level = "read"
	LevelWrite   Level = "write"
	LevelPrimary Level = "primary"
)

func (l Level) Valid() bool {
	switch l {
	case LevelOff, LevelRead, LevelWrite, LevelPrimary:
		return true
	default:
		return false
	}
}

func (l Level) AllowsRead() bool { return l == LevelRead || l == LevelWrite || l == LevelPrimary }

func (l Level) AllowsWrite() bool { return l == LevelWrite || l == LevelPrimary }

// Resolve combines the additive level field with the legacy bool field. New
// profiles use level, while old true/false and an absent value remain readable.
func Resolve(level string, legacy *bool) Level {
	if level != "" {
		return Parse(level)
	}
	if legacy != nil && *legacy {
		return LevelRead
	}
	return LevelOff
}

func Parse(raw string) Level {
	l := Level(raw)
	if !l.Valid() {
		return LevelOff
	}
	return l
}

// UnmarshalJSON accepts the V2 string and the V1 bool representation. Null or
// an unknown string fails closed to off so a newer peer never grants a real
// capability by accident.
func (l *Level) UnmarshalJSON(raw []byte) error {
	trimmed := bytes.TrimSpace(raw)
	if bytes.Equal(trimmed, []byte("null")) || len(trimmed) == 0 {
		*l = LevelOff
		return nil
	}
	var text string
	if json.Unmarshal(trimmed, &text) == nil {
		*l = Parse(text)
		return nil
	}
	var legacy bool
	if json.Unmarshal(trimmed, &legacy) == nil {
		if legacy {
			*l = LevelRead
		} else {
			*l = LevelOff
		}
		return nil
	}
	return fmt.Errorf("code mode level must be off, read, write or primary")
}

func (l Level) MarshalJSON() ([]byte, error) {
	if l != "" && !l.Valid() {
		l = LevelOff
	}
	return json.Marshal(string(l))
}
