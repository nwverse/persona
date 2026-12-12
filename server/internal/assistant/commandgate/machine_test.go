package commandgate

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestForOtherMachinePropagatesGateFlagsAndStripsSecrets(t *testing.T) {
	wb := proto.AssistantWriteBoundary{
		Mode:          proto.AssistantWriteEnforce,
		WritableRoots: []string{"/tmp/work"},
		OSSandbox:     true,
	}
	cfg := proto.AssistantLark{
		Rules:                 []proto.LarkRule{{Method: "POST", Path: "/messages", Action: "confirm"}},
		Policy:                proto.CommandGatePolicy{AllowLocalDownloadPaths: true},
		OutboundVoiceGate:     proto.OutboundVoiceGateModeStrict,
		WriteBoundary:         wb,
		LarkSelfDMAutoApprove: true,
		CLI: &proto.LarkCLI{
			Bin:     "/usr/local/bin/lark-cli",
			Profile: "personal",
		},
		Gates: []proto.CommandGate{
			{
				Command:   "relay-gate",
				Relay:     true,
				BaseEnv:   "LARK_BASE",
				SocketEnv: "LARK_SOCK",
				Env:       map[string]string{"SECRET": "value"},
				Auth:      &proto.GateAuth{Header: "Authorization", Value: "Bearer secret"},
			},
			{
				Command:   "direct-gate",
				Relay:     false,
				BaseEnv:   "DIRECT_BASE",
				SocketEnv: "DIRECT_SOCK",
			},
		},
	}

	got := ForOtherMachine(cfg)

	if !got.LarkSelfDMAutoApprove {
		t.Fatal("expected LarkSelfDMAutoApprove to be preserved")
	}
	if !got.WriteBoundary.Equal(wb) {
		t.Fatalf("expected WriteBoundary %+v, got %+v", wb, got.WriteBoundary)
	}
	if got.OutboundVoiceGate != proto.OutboundVoiceGateModeStrict {
		t.Fatalf("expected OutboundVoiceGate %q, got %q", proto.OutboundVoiceGateModeStrict, got.OutboundVoiceGate)
	}
	if !got.Policy.AllowLocalDownloadPaths {
		t.Fatal("expected Policy to be preserved")
	}
	if got.CLI == nil || got.CLI.Bin != "lark-cli" || got.CLI.Profile != "" {
		t.Fatalf("unexpected CLI config: %+v", got.CLI)
	}
	if len(got.Gates) != 1 || got.Gates[0].Command != "relay-gate" || got.Gates[0].Env != nil || got.Gates[0].Auth != nil {
		t.Fatalf("unexpected gates: %+v", got.Gates)
	}
}
