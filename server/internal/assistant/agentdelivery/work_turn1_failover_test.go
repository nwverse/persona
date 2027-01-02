package agentdelivery

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestWorkTurn1AgentStartPromptReadonly(t *testing.T) {
	reader := assistantwire.ResolvedLaunchWire{Runtime: "claude", Capability: "readonly", ReadonlyMode: "prompt", LegacyMode: proto.ModeBypass}
	writer := assistantwire.ResolvedLaunchWire{Runtime: "claude", Capability: "full"}
	pi := assistantwire.ResolvedLaunchWire{Runtime: "pi", Capability: "full"}
	for _, tc := range []struct {
		name         string
		prev, backup assistantwire.ResolvedLaunchWire
		wantMode     string
	}{
		{"previous", reader, writer, proto.ModeBypass},
		{"backup", writer, reader, proto.ModeBypass},
		{"switch to pi", reader, pi, proto.ModeDefault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fit := models.StartAgent{Agent: tc.backup.Runtime, PermissionModes: proto.PermissionModeSetOf(proto.ModeBypass)}
			for _, mode := range []string{"", proto.ModeBypass} {
				prev := tc.prev
				prev.LegacyMode = mode
				sess := proto.Session{PermissionMode: proto.ModeBypass}
				params := BuildWorkTurn1AgentStartParams("todo", "title", "/work", "prompt", false, prev, sess, tc.backup, fit)
				if params["permission_mode"] != tc.wantMode || params["enforce_readonly"] != nil {
					t.Errorf("previous mode %q: want permission_mode=%q without enforce_readonly, got %v", mode, tc.wantMode, params)
				}
			}
		})
	}
}

func TestWorkTurn1AgentStartBackupModes(t *testing.T) {
	listed := proto.PermissionModeSetOf(proto.ModeDefault, proto.ModePlan, proto.ModeBypass)
	for _, tc := range []struct {
		agent    string
		modes    proto.PermissionModeSet
		readonly bool
		want     any
	}{
		{"pi", listed, false, proto.ModeBypass},
		{"pi", 0, false, nil},
		{"pi", proto.PermissionModeSetOf(proto.ModeDefault), false, nil},
		{"pi", listed, true, proto.ModeDefault},
		{"omp", listed, false, nil},
		{"traex", listed, false, nil},
	} {
		fit := models.StartAgent{Agent: tc.agent, PermissionModes: tc.modes}
		backup := assistantwire.ResolvedLaunchWire{Runtime: tc.agent, Capability: "full"}
		for _, mode := range []string{"", proto.ModeBypass} {
			prev := assistantwire.ResolvedLaunchWire{LegacyMode: mode}
			sess := proto.Session{PermissionMode: proto.ModeBypass}
			params := BuildWorkTurn1AgentStartParams("todo", "title", "/work", "prompt", tc.readonly, prev, sess, backup, fit)
			if params["permission_mode"] != tc.want || params["enforce_readonly"] != nil {
				t.Errorf("%+v, previous %q: %v", tc, mode, params)
			}
			narrow := backup
			narrow.Capability = "workspace"
			if p := BuildWorkTurn1AgentStartParams("todo", "title", "/work", "prompt", false, prev, sess, narrow, fit); p["permission_mode"] == proto.ModeBypass {
				t.Errorf("workspace backup inherited full access: %v", p)
			}
		}
	}
}

func TestWorkTurn1AgentStartTitlePlaceholder(t *testing.T) {
	fit := models.StartAgent{Agent: "claude"}
	prev := assistantwire.ResolvedLaunchWire{Runtime: "claude", Capability: "full"}
	backup := assistantwire.ResolvedLaunchWire{Runtime: "claude", Capability: "full"}
	sess := proto.Session{}

	explicit := BuildWorkTurn1AgentStartParams("todo", "fix-login", "/work", "prompt", false, prev, sess, backup, fit)
	if explicit["title"] != "fix-login" || explicit["title_placeholder"] != false {
		t.Fatalf("explicit slug title = %v, want title=fix-login title_placeholder=false", explicit)
	}
	blank := BuildWorkTurn1AgentStartParams("todo", "   ", "/work", "prompt", false, prev, sess, backup, fit)
	if blank["title_placeholder"] != true {
		t.Fatalf("blank title = %v, want title_placeholder=true", blank)
	}
}
