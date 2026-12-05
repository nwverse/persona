package models

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// Hub classifySwitch must agree with the node's private-profile boundary for Claude Code: managed API-key channels
// resume across channels, while leaving a managed private profile for native/shell or touching an OAuth-only managed
// profile hands off cleanly instead of saving a pick that later fails with HTTP 409 on send.
func TestClassifySwitchClaudeManagedProfileIsolation(t *testing.T) {
	d := switchDecl()
	native := proto.NativeChannel("claude")
	shell := proto.ShellChannel("myclaude")
	d.Channels[native] = proto.ChannelSupply{Name: native, Kind: proto.ChannelNative, Runtime: "claude"}
	d.Channels[shell] = proto.ChannelSupply{Name: shell, Kind: proto.ChannelExternalShell, Runtime: "claude"}
	d.Channels["gw-oauth"] = proto.ChannelSupply{Name: "gw-oauth", Kind: proto.ChannelManaged,
		Endpoints: []proto.WireProtocol{proto.ProtocolAnthropicMessages}}
	d.Aliases = append(d.Aliases,
		ExecAlias{Name: "claude", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: native}},
		ExecAlias{Name: "myclaude", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: shell}},
		ExecAlias{Name: "gw-oauth", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw-oauth"}},
	)
	d.ClaudeOAuthManaged = map[string]bool{"gw-oauth": true}
	on := func(ch string) ConversationExecution {
		return ConversationExecution{Machine: "m1", Runtime: "claude", Channel: ch, Model: "opus"}
	}
	cases := []struct {
		name     string
		from, to string
		want     proto.SwitchLevel
	}{
		{"managed api-key to managed api-key", "gw", "gw2", SwitchResume},
		{"managed api-key to native claude", "gw", native, SwitchHandoff},
		{"managed api-key to shell launcher", "gw", shell, SwitchHandoff},
		{"native claude to managed api-key", native, "gw", SwitchResume},
		{"managed api-key to managed oauth", "gw", "gw-oauth", SwitchHandoff},
		{"managed oauth to managed api-key", "gw-oauth", "gw", SwitchHandoff},
	}
	for _, tc := range cases {
		if got := d.ClassifySwitch(on(tc.from), on(tc.to)); got != tc.want {
			t.Errorf("%s: classifySwitch = %q, want %q", tc.name, got, tc.want)
		}
	}
}
