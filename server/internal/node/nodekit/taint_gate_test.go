package nodekit

import (
	"os/exec"
	"testing"
)

// A child of the shell that keeps the output open does not hide the version the shell printed.
func TestClaudeProbeResultReadsPastAChildHoldingTheOutput(t *testing.T) {
	missing := func([]string, bool) string { t.Error("asked whether claude is missing"); return "" }
	if v, gone := ClaudeProbeResult([]byte("2.1.322 (Claude Code)\n"), exec.ErrWaitDelay, false, missing); v != "2.1.322" || gone {
		t.Errorf("(%q, %v), want 2.1.322 and not missing", v, gone)
	}
}
