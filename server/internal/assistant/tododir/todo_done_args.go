package tododir

import (
	"encoding/json"
	"fmt"
	"strings"
)

// CompleteReason reads the optional evidence reason of todo_complete/task_complete.
func CompleteReason(raw json.RawMessage) (string, error) {
	var a struct {
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", fmt.Errorf("arguments: %w", err)
	}
	return strings.TrimSpace(a.Reason), nil
}
