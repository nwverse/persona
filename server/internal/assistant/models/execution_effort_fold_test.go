package models

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A gateway that serves a model only as its effort-suffixed ids ("m-low", "m-high", no "m") declares one model with
// those efforts, sent as the suffix: the picker shows it once, and its effort is not lost.
func TestChannelModelsFoldVariantsWithoutTheirBase(t *testing.T) {
	modelList := ChannelModels([]proto.ProviderModel{{ID: "g-low", Name: "G (low)", ContextWindow: 1 << 20}, {ID: "g-high"},
		{ID: "g-xhigh"}, {ID: "solo-high"}}, "")
	if len(modelList) != 2 {
		t.Fatalf("models = %+v", modelList)
	}
	g := modelList[0]
	if g.Canonical != "g" || g.Name != "G" || g.ContextWindow != 1<<20 || !slices.Equal(g.Efforts, []string{"low", "high", "xhigh"}) ||
		g.DefaultEffort != "high" || g.EffortWire == nil || g.EffortWire.Via != proto.EffortModelSuffix {
		t.Fatalf("folded = %+v", g)
	}
	if modelList[1].Canonical != "solo-high" {
		t.Fatalf("one level-like id alone is a model of its own: %+v", modelList[1])
	}
	d := ExecDecl{Runtimes: MergeRuntimeCaps(BuiltinRuntimeCaps(), nil), Channels: map[string]proto.ChannelSupply{},
		Machines: map[string]proto.MachineReadiness{}}
	d.Channels["gw"] = proto.ChannelSupply{Name: "gw", Kind: proto.ChannelManaged, Runtime: "claude",
		Endpoints: []proto.WireProtocol{proto.ProtocolAnthropicMessages}, Models: modelList}
	d.Aliases = []ExecAlias{{Name: "gw", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw"}}}
	v := d.Judge(proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "g", Effort: "xhigh"}, "")
	if v.Blocked() || v.WireModel != "g-xhigh" || v.WireEffort != "" || !v.Folded {
		t.Fatalf("judge = %+v", v)
	}
	// a session that ran the suffixed id reads back as the model at that effort
	if got := d.Judge(proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "g-high"}, "").Spec; got.Model != "g" || got.Effort != "high" {
		t.Fatalf("canonical = %+v", got)
	}
}

// channelModels must classify synthesized edges for suffixed models by model family vs protocol: cross-family models
// (e.g. Gemini served over Anthropic Messages for Claude Code) are bridged_experimental, while same-family models stay
// native; neither is blocked from running.
func TestChannelModelsCrossFamilyFoldedEdgeTier(t *testing.T) {
	modelList := ChannelModels([]proto.ProviderModel{
		{ID: "gemini-4-neon-high", ContextWindow: 1 << 20},
		{ID: "gemini-4-neon-xhigh", ContextWindow: 1 << 20},
		{ID: "claude-sonnet-5-5-low"},
		{ID: "claude-sonnet-5-5-high"},
	}, proto.ProtocolAnthropicMessages)
	if len(modelList) != 2 {
		t.Fatalf("models = %+v", modelList)
	}
	if modelList[0].Canonical != "gemini-4-neon" || len(modelList[0].Edges) != 1 || modelList[0].Edges[0].Tier != proto.EdgeBridgedExperimental {
		t.Fatalf("cross-family folded model = %+v, want bridged_experimental edge", modelList[0])
	}
	if modelList[1].Canonical != "claude-sonnet-5-5" || len(modelList[1].Edges) != 1 || modelList[1].Edges[0].Tier != proto.EdgeNative {
		t.Fatalf("same-family folded model = %+v, want native edge", modelList[1])
	}
	d := ExecDecl{Runtimes: MergeRuntimeCaps(BuiltinRuntimeCaps(), nil), Channels: map[string]proto.ChannelSupply{},
		Machines: map[string]proto.MachineReadiness{}}
	d.Channels["gw"] = proto.ChannelSupply{Name: "gw", Kind: proto.ChannelManaged, Runtime: "claude",
		Endpoints: []proto.WireProtocol{proto.ProtocolAnthropicMessages}, Models: modelList}
	d.Aliases = []ExecAlias{{Name: "gw", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw"}}}

	vGem := d.Judge(proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "gemini-4-neon", Effort: "high"}, "")
	if vGem.Blocked() || vGem.Level() != proto.CombinationNotice || vGem.Tier != proto.EdgeBridgedExperimental ||
		vGem.Recommended() || vGem.WireModel != "gemini-4-neon-high" || vGem.WireEffort != "" ||
		!slices.Contains(reasonCodes(vGem), proto.ReasonBridgedExperimental) {
		t.Fatalf("claude + gemini verdict = %+v", vGem)
	}
	vClaude := d.Judge(proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "claude-sonnet-5-5", Effort: "high"}, "")
	if vClaude.Blocked() || vClaude.Level() != proto.CombinationAllowed || vClaude.Tier != proto.EdgeNative || !vClaude.Recommended() {
		t.Fatalf("claude + claude verdict = %+v", vClaude)
	}
	// Same family on Gemini native stays native; cross-family Claude on OpenAI Responses is bridged_experimental.
	gemNative := ChannelModels([]proto.ProviderModel{{ID: "gemini-4-neon-high"}, {ID: "gemini-4-neon-xhigh"}}, proto.ProtocolGeminiNative)
	if gemNative[0].Edges[0].Tier != proto.EdgeNative {
		t.Fatalf("gemini on gemini_native = %+v", gemNative[0].Edges)
	}
	claudeOnResp := ChannelModels([]proto.ProviderModel{{ID: "claude-sonnet-5-5-low"}, {ID: "claude-sonnet-5-5-high"}}, proto.ProtocolOpenAIResponses)
	if claudeOnResp[0].Edges[0].Tier != proto.EdgeBridgedExperimental {
		t.Fatalf("claude on openai_responses = %+v", claudeOnResp[0].Edges)
	}
}
