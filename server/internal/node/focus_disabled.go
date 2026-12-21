//go:build !windows || !focuslab

package node

import "os"

func (*Node) focusHold(string, string, string, sendOpts, bool, []byte) (any, bool, error) {
	if os.Getenv("PERSONA_FOCUS_LAB_DIR") != "" {
		return nil, true, refusal("codex_read_only", "This build does not support the private outbox.", nil)
	}
	return nil, false, nil
}

func (*Node) focusControl(string, []byte) (any, error) {
	return nil, refusal("codex_read_only", "Private outbox unavailable.", nil)
}
