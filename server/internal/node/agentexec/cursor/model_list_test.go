package cursor

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestModelList(t *testing.T) {
	raw := "\x1b[2mAvailable models\x1b[22m\n\n" +
		"\x1b[36mauto\x1b[39m \x1b[2m- Auto\x1b[22m \x1b[2m(default)\x1b[22m\n" +
		"gpt-6.2-sol-low - GPT-6.2 Sol Low\n" +
		"\x1b[32mgpt-6.2-sol-high\x1b[39m \x1b[2m- GPT-6.2 Sol High\x1b[22m \x1b[2m(current)\x1b[22m\n" +
		"gpt-6.2-sol-xhigh - GPT-6.2 Sol Extra High\n" +
		"gpt-6.2-sol-low-fast - GPT-6.2 Sol Low Fast\u200b\u200b\n" +
		"gpt-6.2-sol-high-fast - GPT-6.2 Sol High Fast\u200b\u200b\n" +
		"gpt-5.3-codex-low - Codex 5.3 Low\n" +
		"gpt-5.3-codex - Codex 5.3\n" +
		"gpt-5.3-codex-high - Codex 5.3 High\n" +
		"gpt-5.5-low - GPT-5.5 1M Low\n" +
		"gpt-5.5-extra-high - GPT-5.5 1M Extra High\n" +
		"singleton-high - Singleton High\n" +
		"sonnet-4-thinking - Claude 4 Sonnet (Thinking)\n" +
		"bare-model-id (default)\n" +
		"gpt-6.2-sol-high - Duplicate ignored\n" +
		"--bad-flag - Ignored\n\n" +
		"Tip: use --model <id> (or /model <id> in interactive mode) to switch.\n"
	got, err := modelList([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	wantIDs := []string{
		"auto", "gpt-6.2-sol", "gpt-6.2-sol-fast", "gpt-5.3-codex",
		"gpt-5.5", "singleton-high", "sonnet-4-thinking", "bare-model-id",
	}
	if len(got) != len(wantIDs) {
		t.Fatalf("got %+v, want %d rows", got, len(wantIDs))
	}
	for i, id := range wantIDs {
		if got[i].ID != id {
			t.Fatalf("row %d ID = %q, want %q (%+v)", i, got[i].ID, id, got[i])
		}
	}
	// Folded standard row preserves current default, clean name, efforts, effort_options, and concrete mapping.
	sol := got[1]
	wantSolOpts := []proto.ModelEffortOption{
		{ID: "low", Model: "gpt-6.2-sol-low"},
		{ID: "high", Model: "gpt-6.2-sol-high"},
		{ID: "xhigh", Model: "gpt-6.2-sol-xhigh"},
	}
	if sol.Name != "GPT-6.2 Sol" || !sol.Default || sol.DefaultEffort != "high" ||
		!slices.Equal(sol.Efforts, []string{"low", "high", "xhigh"}) ||
		!slices.Equal(sol.EffortOptions, wantSolOpts) ||
		sol.EffortModels["xhigh"] != "gpt-6.2-sol-xhigh" {
		t.Fatalf("unexpected folded sol row: %+v", sol)
	}
	// Fast track folds separately with "Fast" preserved in the display name.
	solFast := got[2]
	wantFastOpts := []proto.ModelEffortOption{
		{ID: "low", Model: "gpt-6.2-sol-low-fast"},
		{ID: "high", Model: "gpt-6.2-sol-high-fast"},
	}
	if solFast.Name != "GPT-6.2 Sol Fast" || solFast.Default ||
		!slices.Equal(solFast.Efforts, []string{"low", "high"}) ||
		!slices.Equal(solFast.EffortOptions, wantFastOpts) ||
		solFast.EffortModels["low"] != "gpt-6.2-sol-low-fast" {
		t.Fatalf("unexpected folded sol-fast row: %+v", solFast)
	}
	// Bare base ID alongside level siblings joins as medium.
	codex := got[3]
	wantCodexOpts := []proto.ModelEffortOption{
		{ID: "low", Model: "gpt-5.3-codex-low"},
		{ID: "medium", Model: "gpt-5.3-codex"},
		{ID: "high", Model: "gpt-5.3-codex-high"},
	}
	if codex.Name != "Codex 5.3" || !slices.Equal(codex.Efforts, []string{"low", "medium", "high"}) ||
		!slices.Equal(codex.EffortOptions, wantCodexOpts) ||
		codex.EffortModels["medium"] != "gpt-5.3-codex" {
		t.Fatalf("unexpected folded codex row: %+v", codex)
	}
	// -extra-high normalizes to xhigh.
	if got[4].EffortModels["xhigh"] != "gpt-5.5-extra-high" ||
		!slices.Equal(got[4].EffortOptions, []proto.ModelEffortOption{
			{ID: "low", Model: "gpt-5.5-low"},
			{ID: "xhigh", Model: "gpt-5.5-extra-high"},
		}) {
		t.Fatalf("expected extra-high normalized to xhigh: %+v", got[4])
	}
	// Singleton level-like ID without siblings stays untouched.
	if got[5].Name != "Singleton High" || len(got[5].Efforts) != 0 || len(got[5].EffortOptions) != 0 {
		t.Fatalf("singleton row should not fold: %+v", got[5])
	}

	// Without a "(current)" entry, "(default)" becomes Default.
	defOnly, err := modelList([]byte("Available models\n\nauto - Auto (default)\ncomposer-2.5 - Composer 2.5\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(defOnly) != 2 || !defOnly[0].Default || defOnly[1].Default {
		t.Fatalf("default fallback: %+v", defOnly)
	}

	for name, bad := range map[string]string{
		"empty":      "Available models\n\n",
		"no account": "No models available for this account.\n",
	} {
		if _, err := modelList([]byte(bad)); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestApplyCursorACPContextsSynthesizes1MVariants(t *testing.T) {
	raw := "Available models\n\n" +
		"auto - Auto (default)\n" +
		"gemini-4-neon-low - Gemini Neon Low\n" +
		"gemini-4-neon-medium - Gemini Neon Medium\n" +
		"gemini-4-neon-high - Gemini Neon High\n" +
		"gemini-4-neon-xhigh - Gemini Neon Extra High\n" +
		"gpt-6.2-sol-low - GPT-6.2 Sol Low\n" +
		"gpt-6.2-sol-high - GPT-6.2 Sol High\n" +
		"gpt-6.2-sol-low-fast - GPT-6.2 Sol Low Fast\n" +
		"gpt-6.2-sol-high-fast - GPT-6.2 Sol High Fast\n" +
		"grok-4.7-low - Grok 4.7 Low\n" +
		"grok-4.7-high - Grok 4.7 High\n" +
		"gpt-5.6-sol-low - GPT-5.6 Sol 1M Low\n" +
		"gpt-5.6-sol-high - GPT-5.6 Sol 1M High\n" +
		"solo-1m - Solo 1M Only\n"
	base, err := modelList([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}

	// Empty contexts returns base list unchanged (graceful fallback).
	if unchanged := applyCursorACPContexts(base, nil); len(unchanged) != len(base) {
		t.Fatalf("nil contexts changed length: got %d, want %d", len(unchanged), len(base))
	}

	contexts := map[string]cursorACPModelContext{
		"gemini-4-neon": {DefaultWindow: 300_000, Has1M: true},
		"gpt-6.2-sol":   {DefaultWindow: 272_000, Has1M: true},
		"grok-4.7":      {DefaultWindow: 256_000, Has1M: false},
		"gpt-5.6-sol":   {DefaultWindow: 272_000, Has1M: true},
		"solo-1m":       {DefaultWindow: 1_000_000, Has1M: false},
	}
	got := applyCursorACPContexts(base, contexts)

	byID := make(map[string]proto.AgentModel, len(got))
	for _, m := range got {
		byID[m.ID] = m
		if !proto.ValidModelID(m.ID) {
			t.Fatalf("synthesized model ID %q failed ValidModelID", m.ID)
		}
	}

	// Base gemini-4-neon carries 300k default window; sibling [1m] carries 1M and mapped efforts.
	neonBase := byID["gemini-4-neon"]
	if neonBase.ContextWindow != 300_000 {
		t.Fatalf("gemini-4-neon ContextWindow = %d, want 300000", neonBase.ContextWindow)
	}
	neon1M, ok := byID["gemini-4-neon[1m]"]
	if !ok {
		t.Fatalf("missing gemini-4-neon[1m] in %+v", got)
	}
	wantNeon1MOpts := []proto.ModelEffortOption{
		{ID: "low", Model: "gemini-4-neon-low[1m]"},
		{ID: "medium", Model: "gemini-4-neon-medium[1m]"},
		{ID: "high", Model: "gemini-4-neon-high[1m]"},
		{ID: "xhigh", Model: "gemini-4-neon-xhigh[1m]"},
	}
	if neon1M.Name != "Gemini Neon (1M)" || neon1M.ContextWindow != 1_000_000 || neon1M.Default ||
		!slices.Equal(neon1M.Efforts, []string{"low", "medium", "high", "xhigh"}) ||
		neon1M.DefaultEffort != "high" ||
		!slices.Equal(neon1M.EffortOptions, wantNeon1MOpts) ||
		neon1M.EffortModels["xhigh"] != "gemini-4-neon-xhigh[1m]" ||
		!slices.Contains(neon1M.Aliases, "gemini-4-neon-high[1m]") {
		t.Fatalf("unexpected gemini-4-neon[1m] row: %+v", neon1M)
	}

	// -fast sibling also inherits multi-tier context and synthesizes -fast[1m].
	solFast := byID["gpt-6.2-sol-fast"]
	solFast1M, ok := byID["gpt-6.2-sol-fast[1m]"]
	if !ok || solFast.ContextWindow != 272_000 || solFast1M.ContextWindow != 1_000_000 ||
		solFast1M.Name != "GPT-6.2 Sol Fast (1M)" || solFast1M.EffortModels["high"] != "gpt-6.2-sol-high-fast[1m]" {
		t.Fatalf("unexpected fast track 1m synthesis: base=%+v 1m=%+v", solFast, solFast1M)
	}

	// Model without 1m tier (256k/500k) gets base ContextWindow only, no [1m] variant.
	if grok := byID["grok-4.7"]; grok.ContextWindow != 256_000 {
		t.Fatalf("grok-4.7 ContextWindow = %d, want 256000", grok.ContextWindow)
	}
	if _, dup := byID["grok-4.7[1m]"]; dup {
		t.Fatalf("grok-4.7 should not synthesize [1m] variant")
	}

	// Model whose display name already ends in "1M" uses "(1M context)" to stay distinct from base.
	if sol56 := byID["gpt-5.6-sol[1m]"]; sol56.Name != "GPT-5.6 Sol 1M (1M context)" || sol56.ContextWindow != 1_000_000 {
		t.Fatalf("unexpected gpt-5.6-sol[1m] row: %+v", sol56)
	}

	// Single-tier 1m-only model annotates base without synthesizing a duplicate [1m] entry.
	if solo := byID["solo-1m"]; solo.ContextWindow != 1_000_000 {
		t.Fatalf("solo-1m ContextWindow = %d, want 1000000", solo.ContextWindow)
	}
	if _, dup := byID["solo-1m[1m]"]; dup {
		t.Fatalf("solo-1m should not synthesize duplicate [1m] variant")
	}
}

func TestProbeCursorACPContextsAndFallback(t *testing.T) {
	home := t.TempDir()
	cursorHome := filepath.Join(home, ".cursor")
	t.Setenv("PERSONA_CURSOR_HOME", cursorHome)
	srv := newFakeACPServer(t, cursorHome, "parameterized", "52345678-1234-4321-8123-1234567890ab")

	prevProbe := openCursorACPProbeTransport
	openCursorACPProbeTransport = func(ctx context.Context, cwd string) (cursorACPTransport, error) {
		return srv.open(ctx, cwd, "", nil)
	}
	t.Cleanup(func() { openCursorACPProbeTransport = prevProbe })

	models := []proto.AgentModel{
		{ID: "auto-smart", Name: "Auto"},
		{ID: "gemini-4-neon", Name: "Gemini Neon", Efforts: []string{"low", "medium", "high", "xhigh"}},
		{ID: "gpt-5.3-codex", Name: "Codex 5.3"},
		{ID: "gpt-5.5", Name: "GPT-5.5"},
	}
	contexts := defaultProbeCursorACPContexts(context.Background(), t.TempDir(), models)
	got, ok := contexts["gemini-4-neon"]
	if !ok || got.DefaultWindow != 300_000 || !got.Has1M {
		t.Fatalf("probed gemini-4-neon context = (%+v, %v), want (300000, Has1M=true)", got, ok)
	}
	if _, has := contexts["gpt-5.5"]; has {
		t.Fatalf("gpt-5.5 has no ACP context option, got %+v", contexts["gpt-5.5"])
	}

	// Graceful fallback when ACP transport is unavailable.
	openCursorACPProbeTransport = func(context.Context, string) (cursorACPTransport, error) {
		return cursorACPTransport{}, errCursorACPUnavailable
	}
	if fallback := defaultProbeCursorACPContexts(context.Background(), t.TempDir(), models); len(fallback) != 0 {
		t.Fatalf("unavailable probe returned %+v, want nil/empty", fallback)
	}

	// Graceful fallback on already-canceled context.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if fallback := defaultProbeCursorACPContexts(canceled, t.TempDir(), models); len(fallback) != 0 {
		t.Fatalf("canceled probe returned %+v, want nil/empty", fallback)
	}
}
