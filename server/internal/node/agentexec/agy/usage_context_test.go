package agy

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestAgyContextWindowResolution(t *testing.T) {
	catalog := proto.ManagedLauncher{
		Name:  "agy-gw",
		Agent: AgentName,
		Models: []proto.ProviderModel{
			{ID: "gemini-4-carbon", ContextWindow: 1_000_000},
			{ID: "gemini-4-carbon-xhigh", ContextWindow: 2_000_000},
			{ID: "route-narrow/gemini-4-carbon", ContextWindow: 512_000},
			{ID: "gemini-3.8-flash", ContextWindow: 200_000},
			{ID: "claude-sonnet-4-6", ContextWindow: 200_000},
		},
	}
	capped := catalog
	capped.MaxContext = 750_000
	undeclared := proto.ManagedLauncher{
		Name:   "agy-bare",
		Agent:  AgentName,
		Models: []proto.ProviderModel{{ID: "gemini-4-neon"}},
	}
	agyCatalog := map[string]int{
		"gemini-4-argon":      1_048_576,
		"gemini-4-neon-high":  1_000_000,
		"gpt-oss-120b-medium": 128_000,
		"claude-opus-4-6":     512_000,
	}
	lookup := func(id string) int { return lookupWindowMap(agyCatalog, id) }

	for _, tc := range []struct {
		name           string
		launcher       *proto.ManagedLauncher
		model          string
		recorded, used int
		catalog        func(string) int
		fallbacks      []string
		want           int
	}{
		{"transcript recorded window wins", &capped, "gemini-4-carbon-high", 400_000, 50_000, lookup, nil, 400_000},
		{"launcher MaxContext overrides model entry", &capped, "gemini-4-carbon-high", 0, 50_000, lookup, nil, 750_000},
		{"exact effort-suffixed launcher model wins over base", &catalog, "gemini-4-carbon-xhigh", 0, 50_000, nil, nil, 2_000_000},
		{"effort-suffixed model matches base launcher model", &catalog, "gemini-4-carbon-high", 0, 50_000, nil, nil, 1_000_000},
		{"routed effort-suffixed model matches launcher base model", &catalog, "passthrough/gemini-4-carbon-medium", 0, 50_000, nil, nil, 1_000_000},
		{"exact routed launcher entry beats bare suffix", &catalog, "route-narrow/gemini-4-carbon", 0, 50_000, nil, nil, 512_000},
		{"fallback model resolves via launcher when transcript echoed opaque id", &catalog, "ep-opaque", 0, 50_000, nil, []string{"gemini-4-carbon-low"}, 1_000_000},
		{"200k Claude entry promotes to 1M over 200k used", &catalog, "claude-sonnet-4-6-high", 0, 260_000, nil, nil, 1_000_000},
		{"agyModelList catalog resolves effort-suffixed base model", &undeclared, "gemini-4-argon-high", 0, 50_000, lookup, nil, 1_048_576},
		{"agyModelList catalog resolves exact effort model", nil, "gemini-4-neon-high", 0, 50_000, lookup, nil, 1_000_000},
		{"agyModelList catalog beats built-in fallback when launcher lacks entry", &undeclared, "claude-opus-4-6-medium", 0, 50_000, lookup, nil, 512_000},
		{"built-in Claude 1M model with agy effort suffix", nil, "claude-opus-5-5-high", 0, 50_000, nil, nil, 1_000_000},
		{"built-in Claude 200k model with agy effort suffix", nil, "claude-opus-4-6-medium", 0, 50_000, nil, nil, 200_000},
		{"built-in Claude 200k model promotes over 200k usage", nil, "claude-opus-4-6-medium", 0, 250_000, nil, nil, 1_000_000},
		{"Gemini without a declared window", &undeclared, "gemini-4-neon-high", 0, 50_000, nil, nil, 1_048_576},
		{"Gemini cap survives usage past 200k", &catalog, "gemini-3.8-flash-high", 0, 210_000, lookup, nil, 200_000},
		{"recorded window beats discovered size", nil, "gemini-4-neon-high", 200_000, 40_000, lookup, nil, 200_000},
		{"known requested model for an opaque reply", nil, "ep-opaque", 0, 50_000, nil, []string{"gpt-oss-120b-medium"}, 131_072},
		{"unlisted Gemini variant stays unknown", &undeclared, "gemini-4-custom-high", 0, 50_000, nil, nil, 0},
		{"unknown opaque model stays 0", nil, "unknown-model-high", 0, 50_000, lookup, nil, 0},
		{"synthetic placeholder stays 0", &catalog, "<synthetic>", 0, 5_000, lookup, nil, 0},
		{"empty model without MaxContext stays 0", &catalog, "", 0, 5_000, lookup, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := contextWindow(tc.launcher, tc.model, tc.recorded, tc.used, tc.catalog, tc.fallbacks...)
			if got != tc.want {
				t.Fatalf("contextWindow = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestAgyTranscriptWindowFollowsTheModel(t *testing.T) {
	var u agytranscript.AgyTranscriptUsage
	u.ObservePlanner(*agytranscript.NewAgyStep().SetModel("custom").SetContextWindow(200_000).SetInputTokens(8000))
	u.ObservePlanner(*agytranscript.NewAgyStep().SetInputTokens(8500))
	if u.ContextWindow() != 200_000 {
		t.Fatalf("same model lost its recorded window: %+v", u)
	}
	u.ObservePlanner(*agytranscript.NewAgyStep().SetModel("gemini-4-argon-low").SetInputTokens(9000))
	if got := contextWindow(nil, u.Model(), u.ContextWindow(), u.ContextTokens(), nil); got != 1_048_576 {
		t.Fatalf("window after switching to Gemini = %d", got)
	}
}

func TestAgyContextBreakdown(t *testing.T) {
	l, dir := &Local{}, t.TempDir()
	const firstTurn = "" +
		`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"Read only."}` + "\n" +
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Inspect the sample."}` + "\n" +
		`{"step_index":2,"type":"PLANNER_RESPONSE","content":"Looking now.","thinking":"Read the file first.","input_tokens":500,"tool_calls":[{"name":"read_file","args":{"path":"sample.txt"}}]}` + "\n" +
		`{"step_index":3,"type":"GENERIC","content":"The sample has one line of plain text."}` + "\n" +
		`{"step_index":4,"type":"PLANNER_RESPONSE","content":"The file looks good.","input_tokens":500}` + "\n"
	const secondTurn = "" +
		`{"step_index":6,"type":"USER_INPUT","content":"What next?"}` + "\n" +
		`{"step_index":7,"type":"PLANNER_RESPONSE","content":"Try the example.","input_tokens":800,"context_window":10000}` + "\n"
	const checkpoint = `{"step_index":5,"type":"CHECKPOINT","content":"Summary of prior work","input_tokens":2000}` + "\n"

	merge := func(t *testing.T, raw string, existing *proto.ContextBreakdown) *proto.ContextBreakdown {
		t.Helper()
		writeExport(t, dir, metaTestID, raw)
		s := proto.Session{Agent: AgentName}
		s.SetContextBreakdown(existing)
		meta, readable := l.ReadMeta(dir, metaTestID, time.Now().UTC(), agytranscript.TranscriptPath)
		if !readable || !ApplyTranscriptContext(&s, meta.Usage(), nil, "") {
			ResolveContext(&s, agytranscript.AgyTranscriptUsage{}, false)
		}
		return s.ContextBreakdown()
	}
	bd := merge(t, firstTurn+secondTurn, nil)
	if bd == nil || bd.Source != proto.ContextBreakdownEstimated ||
		bd.SystemAndRules == nil || *bd.SystemAndRules <= 0 ||
		bd.ToolsAndMCP != nil || // no tool/MCP definition schemas in AGY transcripts; call name/args are ToolOutputs
		bd.Conversation == nil || bd.ToolOutputs == nil || *bd.Conversation <= *bd.ToolOutputs || *bd.ToolOutputs <= 0 ||
		bd.Free == nil || *bd.Free != 9200 {
		t.Fatalf("multi-turn category breakdown = %+v", bd)
	}
	if got := *bd.SystemAndRules + *bd.Conversation + *bd.ToolOutputs; got != 800 { // ToolsAndMCP omitted: tool calls are ToolOutputs
		t.Fatalf("classified %d context tokens, want 800", got)
	}

	steps, _ := agytranscript.ParseSteps([]byte(firstTurn+checkpoint+secondTurn), metaTestID)
	stats := agytranscript.ExtractUsage(steps).ContextStats()
	if want := (transcript.ContextStats{ConversationBytes: 26, CompactedInWindow: true}); stats != want {
		t.Fatalf("post-checkpoint stats = %+v, want %+v", stats, want)
	}
	bd = merge(t, firstTurn+checkpoint+secondTurn, nil)
	if want := (&proto.ContextBreakdown{Source: proto.ContextBreakdownEstimated, Conversation: proto.Int(800), Free: proto.Int(9200)}); !bd.Equal(want) {
		t.Fatalf("post-checkpoint breakdown = %+v, want %+v", bd, want)
	}

	// A pending or usage-only step can leave one of the two inputs to estimation absent.
	for name, raw := range map[string]string{
		"empty":          "",
		"missing usage":  `{"type":"USER_INPUT","content":"Hello"}` + "\n",
		"no input count": `{"type":"PLANNER_RESPONSE","content":"Hello","output_tokens":4}` + "\n",
		"no text":        `{"type":"PLANNER_RESPONSE","input_tokens":800,"context_window":10000}` + "\n",
		"after compact":  firstTurn + checkpoint,
	} {
		t.Run(name, func(t *testing.T) {
			if got := merge(t, raw, bd); got != nil {
				t.Fatalf("breakdown without evidence = %+v", got)
			}
		})
	}
	exact := &proto.ContextBreakdown{Source: proto.ContextBreakdownExact, Conversation: proto.Int(111), Free: proto.Int(9200)}
	if got := merge(t, firstTurn+secondTurn, exact); !got.Equal(exact) {
		t.Fatalf("native breakdown replaced: %+v, want %+v", got, exact)
	}
}

func TestAgyContextStatsBoundTextAndIgnoreMedia(t *testing.T) {
	blob := strings.Repeat("A+/a", 128<<10)
	stats := agytranscript.ExtractUsage([]agytranscript.AgyStep{*agytranscript.NewAgyStep().SetType("USER_INPUT").SetContent("Input").SetMedia(json.RawMessage(`[{"uri":"data:image/png;base64,` + blob + `"}]`)), *agytranscript.NewAgyStep().SetType("PLANNER_RESPONSE").SetThinking("考え").SetToolCalls([]*agytranscript.AgyToolCall{agytranscript.NewAgyToolCall().SetName("upload").SetArgs(json.RawMessage(`{"data":"` + blob + `"}`))}), *agytranscript.NewAgyStep().SetType("GENERIC").SetContent(strings.Repeat("actual tool output ", 8192))}).ContextStats()
	if stats.ConversationBytes != 13 || stats.SystemBytes != 0 || stats.ToolsBytes != 0 || // call name/args are ToolOutputs, not schemas
		stats.ToolOutputBytes <= 4096 || stats.ToolOutputBytes > 4096+100 { // clipped call prefix adds on top of the 4096 output sample
		t.Fatalf("bounded context stats = %+v", stats)
	}
}
