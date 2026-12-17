package node

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

func TestHookSettingsWindowsNativeArgs(t *testing.T) {
	const bin = `C:\Program Files\café\personad.exe`
	for _, dir := range []string{"", `C:\Users\café user\.persona`} {
		for _, assistant := range []bool{false, true} {
			native := hookSettingsForOS("windows", bin, dir, assistant)
			legacy := hookSettingsForOS("linux", bin, dir, assistant)
			events := native.Hooks
			if len(events) != 11 || events["PreCompact"] == nil || events["SubagentStop"] == nil {
				t.Fatalf("lost hook events: %v", events)
			}
			expectedArgs := []string{"hook"}
			if dir != "" {
				expectedArgs = append(expectedArgs, nodeclient.HomeFlag, dir)
			}
			before, _ := json.Marshal(legacy)
			darwin, _ := json.Marshal(withoutCuaGate(hookSettingsForOS("darwin", bin, dir, assistant)))
			if string(darwin) != string(before) {
				t.Fatal("non-Windows hook generation changed (beyond the Mac's Cua Driver gate)")
			}
			// Only command and args may differ: retain every event, matcher and timeout.
			for event, entries := range legacy.Hooks {
				args := expectedArgs
				if event == "PermissionRequest" {
					args = slices.Concat(expectedArgs, []string{nodeclient.ResultContextFlag})
				}
				for _, entry := range entries {
					for i := range entry.Hooks {
						entry.Hooks[i].Command, entry.Hooks[i].Args = bin, args
					}
				}
			}
			// Windows adds shell preferences; every hook event, matcher and timeout stays unchanged.
			native.Env = nil
			native.DefaultShell = ""
			got, _ := json.Marshal(native)
			want, _ := json.Marshal(legacy)
			if string(got) != string(want) {
				t.Fatalf("changed gate behavior:\n%s\n%s", got, want)
			}
		}
	}
}

// withoutCuaGate is settings without the Mac's Cua Driver gate entries (cua_gate.go): the Cua MCP matcher, and an
// Agent's Bash hook that only takes commands running cua-driver.
func withoutCuaGate(settings hookwire.ClaudeHookSettings) hookwire.ClaudeHookSettings {
	var pre []hookwire.ClaudeHookEntry
	for _, block := range settings.Hooks["PreToolUse"] {
		cmd := block.Hooks[0].Command
		if block.Matcher == cuaMCPMatcher || strings.Contains(cmd, " "+nodeclient.GateWordsFlag+" ") || strings.HasSuffix(cmd, " "+nodeclient.CuaOnlyFlag) {
			continue
		}
		pre = append(pre, block)
	}
	settings.Hooks["PreToolUse"] = pre
	return settings
}
