package assistantwire

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// CodeModeLevel is the effective capability projected for one session.
type CodeModeLevel string

const (
	CodeModeOff     CodeModeLevel = "off"
	CodeModeRead    CodeModeLevel = "read"
	CodeModeWrite   CodeModeLevel = "write"
	CodeModePrimary CodeModeLevel = "primary"
)

func (l CodeModeLevel) Valid() bool {
	switch l {
	case CodeModeOff, CodeModeRead, CodeModeWrite, CodeModePrimary:
		return true
	default:
		return false
	}
}

func (l CodeModeLevel) AllowsRead() bool {
	return l == CodeModeRead || l == CodeModeWrite || l == CodeModePrimary
}

func (l CodeModeLevel) AllowsWrite() bool { return l == CodeModeWrite || l == CodeModePrimary }

// ResolveCodeModeLevel combines the additive level field with the legacy bool.
func ResolveCodeModeLevel(level string, legacy *bool) CodeModeLevel {
	if level != "" {
		return ParseCodeModeLevel(level)
	}
	if legacy != nil && *legacy {
		return CodeModeRead
	}
	return CodeModeOff
}

func ParseCodeModeLevel(raw string) CodeModeLevel {
	l := CodeModeLevel(raw)
	if !l.Valid() {
		return CodeModeOff
	}
	return l
}

// UnmarshalJSON accepts the V2 string and V1 boolean representations. Null and
// unknown strings fail closed to off.
func (l *CodeModeLevel) UnmarshalJSON(raw []byte) error {
	trimmed := bytes.TrimSpace(raw)
	if bytes.Equal(trimmed, []byte("null")) || len(trimmed) == 0 {
		*l = CodeModeOff
		return nil
	}
	var text string
	if json.Unmarshal(trimmed, &text) == nil {
		*l = ParseCodeModeLevel(text)
		return nil
	}
	var legacy bool
	if json.Unmarshal(trimmed, &legacy) == nil {
		if legacy {
			*l = CodeModeRead
		} else {
			*l = CodeModeOff
		}
		return nil
	}
	return fmt.Errorf("code mode level must be off, read, write or primary")
}

func (l CodeModeLevel) MarshalJSON() ([]byte, error) {
	if l != "" && !l.Valid() {
		l = CodeModeOff
	}
	return json.Marshal(string(l))
}
