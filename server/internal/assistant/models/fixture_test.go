package models

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The root's test helpers the moved tests use (#23574). The root keeps its own copies for its integration tests.

// The trial's accepted dev samples, all on the gateway Claude candidate (the active profile ran every dev task there),
// in acceptance order. Reconstructed from the report's recorded scores: n = 1 → p50 110, FP 1; n = 5 → 105, 1;
// n = 6 → 107.5, 5/6; n = 7 → 105, 6/7.
var trialSamples = []struct {
	minutes int
	pass    bool
}{{110, true}, {28, true}, {105, true}, {180, true}, {100, true}, {120, false}, {60, true}, {115, true}}

// trialStats is the dev tier's efficiency after the first n samples.
func trialStats(n int) TierStats {
	var rows []db.ModelRoutingSample
	for _, s := range trialSamples[:n] {
		rows = append(rows, db.ModelRoutingSample{Tier: "dev", Launcher: "gw-claude", Model: "claude-opus-5-5", ActualMinutes: s.minutes, FirstPass: s.pass})
	}
	return TierStatsOf(rows)
}

// testDecl is a hub with one gateway channel served over Messages (native) and Responses (an experimental bridge for
// m-exp), run by Claude Code and Codex through two aliases, on m1 (in scope, everything ready) and m2 (out of scope).
func testDecl() ExecDecl {
	d := ExecDecl{Runtimes: MergeRuntimeCaps(BuiltinRuntimeCaps(), nil), Channels: map[string]proto.ChannelSupply{},
		Machines: map[string]proto.MachineReadiness{}}
	d.Channels["gw"] = proto.ChannelSupply{Name: "gw", Kind: proto.ChannelManaged,
		Endpoints: []proto.WireProtocol{proto.ProtocolAnthropicMessages, proto.ProtocolOpenAIResponses},
		Models: []proto.ChannelModel{
			{Canonical: "m1", Efforts: []string{"low", "high"}, Edges: []proto.ChannelEdge{
				{Protocol: proto.ProtocolAnthropicMessages, Tier: proto.EdgeNative},
				{Protocol: proto.ProtocolOpenAIResponses, Tier: proto.EdgeBridgedStable}}},
			{Canonical: "m-exp", Edges: []proto.ChannelEdge{
				{Protocol: proto.ProtocolAnthropicMessages, Tier: proto.EdgeNative},
				{Protocol: proto.ProtocolOpenAIResponses, Tier: proto.EdgeBridgedExperimental, Warnings: []string{"tool calls may be dropped"}}}},
		}}
	d.Machines["m1"] = proto.MachineReadiness{Machine: "m1", Online: true, Known: true, Runtimes: []string{"claude", "codex"},
		Channels: []string{"gw"}}
	d.Machines["m2"] = proto.MachineReadiness{Machine: "m2", Online: true, Known: true, Runtimes: []string{"claude"}}
	d.Aliases = []ExecAlias{
		{Name: "gw-claude", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw"}},
		{Name: "gw-codex", Spec: proto.ExecutionSpec{Runtime: "codex", Channel: "gw"}},
	}
	d.Channels = RunnableRuntimes(d.Channels, d.Runtimes)
	return d
}

func reasonCodes(v ExecVerdict) []proto.CombinationReasonCode {
	var out []proto.CombinationReasonCode
	for _, r := range v.Reasons {
		out = append(out, r.Code)
	}
	return out
}

const pasteKeyA = "sk-example-paste-a"

const pasteKeyB = "sk-example-paste-b"

func importRequest(mux http.Handler, method, body string) *httptest.ResponseRecorder {
	r := httptest.NewRecorder()
	mux.ServeHTTP(r, httptest.NewRequest(method, "/api/v1/launchers/import?machine=m1", strings.NewReader(body)))
	return r
}

func importAnswer(t *testing.T, mux http.Handler, body string) LauncherImportResult {
	t.Helper()
	r := importRequest(mux, "POST", body)
	if r.Code != 200 {
		t.Fatalf("%d %s", r.Code, r.Body.String())
	}
	var res LauncherImportResult
	if err := json.Unmarshal(r.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	return res
}

// switchDecl is two Messages channels (one folding its effort into the model id), a Responses one and a Gemini one,
// each run by an alias per runtime that speaks it.
func switchDecl() ExecDecl {
	d := ExecDecl{Runtimes: MergeRuntimeCaps(BuiltinRuntimeCaps(), nil), Channels: map[string]proto.ChannelSupply{},
		Machines: map[string]proto.MachineReadiness{}}
	msgs := []proto.WireProtocol{proto.ProtocolAnthropicMessages}
	d.Channels["gw"] = proto.ChannelSupply{Name: "gw", Kind: proto.ChannelManaged, Endpoints: msgs,
		Models: ChannelModels([]proto.ProviderModel{{ID: "g-high"}, {ID: "g-xhigh"}, {ID: "opus"}}, "")}
	d.Channels["gw2"] = proto.ChannelSupply{Name: "gw2", Kind: proto.ChannelManaged, Endpoints: msgs}
	d.Channels["oa"] = proto.ChannelSupply{Name: "oa", Kind: proto.ChannelManaged, Endpoints: []proto.WireProtocol{proto.ProtocolOpenAIResponses}}
	d.Channels["gem"] = proto.ChannelSupply{Name: "gem", Kind: proto.ChannelManaged, Endpoints: []proto.WireProtocol{proto.ProtocolGeminiNative}}
	d.Aliases = []ExecAlias{
		{Name: "gw", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw"}},
		{Name: "gw2", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw2"}},
		{Name: "oa-codex", Spec: proto.ExecutionSpec{Runtime: "codex", Channel: "oa"}},
		{Name: "gem-agy", Spec: proto.ExecutionSpec{Runtime: "agy", Channel: "gem"}},
	}
	return d
}

const importKeyA = "sk-test-import-a"

const importKeyB = "sk-test-import-b"

const importHeader = "X-Test-Secret: hdr-test-value"

func ptr[T any](v T) *T { return &v }
