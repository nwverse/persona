package dispatchcap

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/proto"
)

// fullAccessLauncher runs its Agents with full permissions by default, as Claude Code and Antigravity do.
type fullAccessLauncher bool

func (l fullAccessLauncher) AllowAll() bool                     { return bool(l) }
func (l fullAccessLauncher) AllowAllOver(string) bool           { return bool(l) }
func (l fullAccessLauncher) SupportsPermissionMode(string) bool { return true }

// The label shows the mode the Agent starts in without the retired readonly_mode field.
func TestEchoReadonlyNamesStartedMode(t *testing.T) {
	plans := proto.PermissionModeSetOf(proto.ModeDefault, proto.ModePlan, proto.ModeBypass)
	for _, tc := range []struct {
		name, runtime, setting, permission string
		listed                             proto.PermissionModeSet
		kept, engine, autoAccept           bool
		want                               string
	}{
		{name: "claude by default", runtime: "claude", permission: "default", want: "permission_mode=bypassPermissions"},
		{name: "claude role", runtime: "claude", permission: "plan", want: "permission_mode=bypassPermissions"},
		{name: "claude keeps continued mode", runtime: "claude", permission: "default", kept: true, want: "permission_mode=default"},
		{name: "claude keeps no mode", runtime: "claude", kept: true, want: "permission_mode=default"},
		{name: "codex default", runtime: "codex", permission: "default", want: "permission_mode=default"},
		{name: "codex explicit plan", runtime: "codex", permission: "plan", want: "permission_mode=plan"},
		{name: "codex on Auto Accept provider", runtime: "codex", permission: "default", autoAccept: true, want: "permission_mode=bypassPermissions"},
		{name: "agy allow all", runtime: "agy", permission: "default", listed: plans, want: "permission_mode=bypassPermissions"},
		{name: "other runtime", runtime: "other", permission: "default", listed: plans, want: "permission_mode=bypassPermissions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := assistantwire.ResolvedLaunchWire{Runtime: tc.runtime, Capability: "readonly", LegacyMode: "plan", ReadonlyMode: tc.setting}
			fit := fullAccessLauncher(tc.runtime != "codex" || tc.autoAccept)
			guarded := GuardedMode(tc.runtime, tc.listed, tc.engine)
			if got, want := EchoReadonly(r, fit, tc.permission, tc.kept, guarded), " [capability=readonly, "+tc.want+"]"; got != want {
				t.Errorf("EchoReadonly = %q, want %q", got, want)
			}
		})
	}
}

// The receipt says what the node does with a runtime that guards itself, whatever modes its launcher lists (#48865).
func TestGuardedModeIsTheNodes(t *testing.T) {
	for _, runtime := range []string{"agy", "pi", "other"} {
		for picked := range 1 << len(proto.PermissionModes) {
			var listed []string
			for i, mode := range proto.PermissionModes {
				if picked>>i&1 == 1 {
					listed = append(listed, mode)
				}
			}
			modes := proto.PermissionModeSetOf(listed...)
			if got, want := GuardedMode(runtime, modes, false), secgate.EnforcedReadonlyMode(runtime, modes); got != want {
				t.Errorf("GuardedMode(%s, %v) = %s, the node runs %s", runtime, listed, got, want)
			}
		}
	}
}

func TestReadonlyStillApplies(t *testing.T) {
	for _, tc := range []struct {
		name, capability, permission, request string
		readonly                              bool
	}{
		{name: "capability", readonly: true, capability: "full", request: "capability: full"},
		{name: "permission", readonly: true, capability: "readonly", permission: " bypassPermissions ", request: "permission: bypassPermissions"},
		{name: "both", readonly: true, capability: "full", permission: "bypassPermissions", request: "capability: full, permission: bypassPermissions"},
		{name: "nothing asked", readonly: true},
		{name: "narrower access", readonly: true, capability: "workspace", permission: "acceptEdits"},
		{name: "writable", capability: "full", permission: "bypassPermissions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
				notes := ReadonlyStillApplies(lang, " Audit ", tc.readonly, tc.capability, tc.permission)
				if tc.request == "" {
					if len(notes) != 0 {
						t.Errorf("%s: notes = %q, want none", lang, notes)
					}
					continue
				}
				if len(notes) != 1 || !strings.HasPrefix(notes[0], "Audit") || !strings.Contains(notes[0], tc.request) || !strings.Contains(notes[0], "readonly: false") {
					t.Errorf("%s: notes = %q, want one naming the task, %q and readonly: false", lang, notes, tc.request)
				}
			}
		})
	}
}
