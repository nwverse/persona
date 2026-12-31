package hostproc

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestCountMatchingArgv(t *testing.T) {
	isClaude := func(argv []string) bool {
		if len(argv) == 0 {
			return false
		}
		base := filepath.Base(argv[0])
		if base == "claude" {
			return true
		}
		if (base == "node" || base == "bun") && len(argv) > 1 {
			script := filepath.ToSlash(argv[1])
			return filepath.Base(script) == "claude" || strings.Contains(script, "/claude/")
		}
		return false
	}
	procs := map[int][]string{
		101: {"claude", "--resume", "abc"},              // native binary
		102: {"node", "/opt/claude/cli.js"},             // node-launched CLI
		103: {"bun", "/home/u/bin/claude"},              // bun-launched CLI
		104: {"node", "/opt/codex/bin/codex.js", "x"},   // not claude
		105: {"/usr/bin/bash"},                          // shell
		106: {"node", "/app/other.js", "claude-helper"}, // path without a claude command component
		107: {},                                         // gone between walk and read
	}
	if got := countMatchingArgv(procs, isClaude); got != 3 {
		t.Fatalf("countMatchingArgv = %d, want 3", got)
	}
	if got := countMatchingArgv(nil, isClaude); got != 0 {
		t.Fatalf("countMatchingArgv(nil) = %d, want 0", got)
	}
	if got := countMatchingArgv(procs, nil); got != 0 {
		t.Fatalf("countMatchingArgv(nil matcher) = %d, want 0", got)
	}
}
