package cursor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

func TestProbeCursorACPContextsWorkspaceTrustFallback(t *testing.T) {
	home := t.TempDir()
	cursorHome := filepath.Join(home, ".cursor")
	t.Setenv("PERSONA_CURSOR_HOME", cursorHome)
	untrustedDir := t.TempDir()
	trustedDir := t.TempDir()
	if canonicalTrusted, err := filepath.EvalSymlinks(trustedDir); err == nil && canonicalTrusted != "" {
		trustedDir = canonicalTrusted
	}
	untrustedAlias := filepath.Join(home, "untrusted-alias")
	if err := os.Symlink(untrustedDir, untrustedAlias); err != nil {
		t.Fatalf("symlink untrusted alias: %v", err)
	}

	srv := newFakeACPServer(t, cursorHome, "parameterized", "72345678-1234-4321-8123-1234567890ab")
	srv.untrustedCwd = untrustedDir

	prevProbe := openCursorACPProbeTransport
	prevTrusted := probeCursorACPTrustedDirs
	openCursorACPProbeTransport = func(ctx context.Context, cwd string) (cursorACPTransport, error) {
		return srv.open(ctx, cwd, "", nil)
	}
	probeCursorACPTrustedDirs = func(string) []string {
		return []string{untrustedDir, untrustedAlias, filepath.Join(home, "nonexistent"), trustedDir}
	}
	t.Cleanup(func() {
		openCursorACPProbeTransport = prevProbe
		probeCursorACPTrustedDirs = prevTrusted
	})

	models := []proto.AgentModel{
		{ID: "gemini-4-neon", Name: "Gemini Neon", Efforts: []string{"low", "medium", "high", "xhigh"}},
	}
	contexts := defaultProbeCursorACPContexts(context.Background(), untrustedDir, models)
	got, ok := contexts["gemini-4-neon"]
	if !ok || got.DefaultWindow != 300_000 || !got.Has1M || got.ThoughtConfigID != "reasoning_effort" {
		t.Fatalf("workspace-trust fallback probed context = (%+v, %v), want 300k/Has1M/reasoning_effort", got, ok)
	}
	newEvents := srv.findEvents("session/new")
	if len(newEvents) != 2 || newEvents[0]["cwd"] != untrustedDir || newEvents[1]["cwd"] != trustedDir {
		t.Fatalf("session/new fallback sequence = %+v, want [untrustedDir, trustedDir]", newEvents)
	}

	// Non-trust errors (e.g. auth required) must NOT retry fallback directories.
	authSrv := newFakeACPServer(t, cursorHome, "auth_required", "82345678-1234-4321-8123-1234567890ab")
	openCursorACPProbeTransport = func(ctx context.Context, cwd string) (cursorACPTransport, error) {
		return authSrv.open(ctx, cwd, "", nil)
	}
	if got := defaultProbeCursorACPContexts(context.Background(), untrustedDir, models); len(got) != 0 {
		t.Fatalf("auth_required probe returned %+v, want empty", got)
	}
	if authEvents := authSrv.findEvents("session/new"); len(authEvents) > 1 {
		t.Fatalf("auth_required should not retry trusted dirs, got %d session/new calls", len(authEvents))
	}
}

func TestFormatCursorTerminalCLIModel(t *testing.T) {
	contexts := map[string]cursorACPModelContext{
		"gemini-4-neon": {
			DefaultWindow:   300_000,
			Has1M:           true,
			ThoughtConfigID: "reasoning_effort",
			ThoughtDefault:  "high",
			ThoughtValues:   []string{"low", "medium", "high", "xhigh"},
		},
		"gpt-6.2-sol": {
			DefaultWindow:   272_000,
			Has1M:           true,
			ThoughtConfigID: "reasoning",
			ThoughtDefault:  "high",
			ThoughtValues:   []string{"low", "medium", "high", "xhigh", "max"},
			HasFastOption:   true,
		},
		"gpt-5.5": {
			DefaultWindow:   272_000,
			Has1M:           true,
			ThoughtConfigID: "reasoning",
			ThoughtDefault:  "medium",
			ThoughtValues:   []string{"none", "low", "medium", "high", "extra-high"},
			HasFastOption:   true,
		},
		"muse-spark-1.3": {
			DefaultWindow:   300_000,
			Has1M:           true,
			ThoughtConfigID: "effort",
			ThoughtDefault:  "high",
			ThoughtValues:   []string{"minimal", "low", "medium", "high", "xhigh", "max"},
		},
		"aws-bedrock-ergo-1-0": {
			DefaultWindow: 300_000,
			Has1M:         true,
		},
		"standard-only": {
			DefaultWindow:   300_000,
			Has1M:           false,
			ThoughtConfigID: "reasoning_effort",
			ThoughtDefault:  "high",
			ThoughtValues:   []string{"low", "medium", "high"},
		},
	}

	okCases := []struct {
		in   string
		ctx  map[string]cursorACPModelContext
		want string
	}{
		{"gemini-4-neon-high[1m]", contexts, "gemini-4-neon[context=1m,reasoning_effort=high]"},
		{"gemini-4-neon[1m]", contexts, "gemini-4-neon[context=1m,reasoning_effort=high]"},
		{"gpt-6.2-sol-high[1m]", contexts, "gpt-6.2-sol[context=1m,reasoning=high,fast=false]"},
		{"gpt-6.2-sol-high-fast[1m]", contexts, "gpt-6.2-sol[context=1m,reasoning=high,fast=true]"},
		{"gpt-5.5-xhigh[1m]", contexts, "gpt-5.5[context=1m,reasoning=extra-high,fast=false]"},
		{"gpt-5.5-extra-high-fast[1m]", contexts, "gpt-5.5[context=1m,reasoning=extra-high,fast=true]"},
		{"muse-spark-1.3-high[1m]", contexts, "muse-spark-1.3[context=1m,effort=high]"},
		{"aws-bedrock-ergo-1-0[1m]", contexts, "aws-bedrock-ergo-1-0[context=1m]"},
		// Non-1m and already-parameterized models pass through untouched.
		{"gemini-4-neon-high", contexts, "gemini-4-neon-high"},
		{"gemini-4-neon[context=1m,reasoning_effort=high]", contexts, "gemini-4-neon[context=1m,reasoning_effort=high]"},
		{"", contexts, ""},
	}
	for _, tc := range okCases {
		got, err := formatCursorTerminalCLIModel(tc.in, "", tc.ctx)
		if err != nil {
			t.Errorf("formatCursorTerminalCLIModel(%q) unexpected error: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("formatCursorTerminalCLIModel(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// Explicit effort takes precedence over both model suffix and ACP default.
	if got, err := formatCursorTerminalCLIModel("gpt-5.5-high[1m]", "low", contexts); err != nil || got != "gpt-5.5[context=1m,reasoning=low,fast=false]" {
		t.Fatalf("explicit effort over suffix = (%q, %v), want (gpt-5.5[context=1m,reasoning=low,fast=false], nil)", got, err)
	}
	if got, err := formatCursorTerminalCLIModel("gemini-4-neon[1m]", "low", contexts); err != nil || got != "gemini-4-neon[context=1m,reasoning_effort=low]" {
		t.Fatalf("explicit effort over default = (%q, %v), want (gemini-4-neon[context=1m,reasoning_effort=low], nil)", got, err)
	}

	// Counterexamples: explicit [1m] MUST return an actionable error instead of
	// silently stripping "[1m]" and downgrading to the default context tier.
	errCases := []struct {
		name        string
		in          string
		effort      string
		ctx         map[string]cursorACPModelContext
		wantContain string
	}{
		{"missing metadata cache", "gemini-4-neon-high[1m]", "", nil, "catalog metadata is unavailable"},
		{"unknown base model", "unknown-model-high[1m]", "", contexts, "no ACP catalog metadata found"},
		{"model does not support 1m", "standard-only-high[1m]", "", contexts, "does not support the 1M context tier"},
		{"unsupported effort level", "gemini-4-neon-max[1m]", "", contexts, "is not supported"},
		{"unsupported explicit effort", "gemini-4-neon-high[1m]", "max", contexts, "is not supported"},
	}
	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := formatCursorTerminalCLIModel(tc.in, tc.effort, tc.ctx)
			if err == nil {
				t.Fatalf("formatCursorTerminalCLIModel(%q, %q) = %q, nil; want error (must not silently downgrade)", tc.in, tc.effort, got)
			}
			if got != "" {
				t.Fatalf("formatCursorTerminalCLIModel(%q, %q) returned model %q alongside error %v", tc.in, tc.effort, got, err)
			}
			if !strings.Contains(err.Error(), tc.wantContain) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.wantContain)
			}
		})
	}
}

func snapshotCursorTrustFiles(cursorRoot string) map[string]string {
	out := map[string]string{}
	matches, _ := filepath.Glob(filepath.Join(cursorRoot, "projects", "*", ".workspace-trusted"))
	for _, p := range matches {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		sum := sha256.Sum256(raw)
		out[p] = hex.EncodeToString(sum[:])
	}
	return out
}

func snapshotCursorChatFiles(cursorRoot string) map[string]bool {
	out := map[string]bool{}
	chatsRoot := filepath.Join(cursorRoot, "chats")
	_ = filepath.WalkDir(chatsRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if rel, err := filepath.Rel(chatsRoot, path); err == nil {
			out[rel] = true
		}
		return nil
	})
	return out
}

func TestCursorACPRealLiveCatalogProbeAndTerminalCLI(t *testing.T) {
	if os.Getenv("PERSONA_REAL_CURSOR_ACP") != "1" {
		t.Skip("set PERSONA_REAL_CURSOR_ACP=1 to run live cursor-agent catalog probe verification")
	}
	realCursorRoot := cursorUsageRoot(userHome())
	beforeTrust := snapshotCursorTrustFiles(realCursorRoot)
	beforeChats := snapshotCursorChatFiles(realCursorRoot)

	untrustedDir := t.TempDir()
	models := []proto.AgentModel{
		{ID: "gemini-4-neon", Name: "Gemini Neon", Efforts: []string{"low", "medium", "high", "xhigh"}},
	}
	contexts := defaultProbeCursorACPContexts(context.Background(), untrustedDir, models)
	got, ok := contexts["gemini-4-neon"]
	if !ok || !got.Has1M || got.DefaultWindow != 300_000 || got.ThoughtConfigID != "reasoning_effort" {
		t.Fatalf("live probe on %s = (%+v, %v), want 300k/Has1M/reasoning_effort", untrustedDir, got, ok)
	}
	cli, err := TerminalCLIModel("gemini-4-neon-high[1m]", "")
	if err != nil || cli != "gemini-4-neon[context=1m,reasoning_effort=high]" {
		t.Fatalf("TerminalCLIModel(gemini-4-neon-high[1m]) = (%q, %v), want (gemini-4-neon[context=1m,reasoning_effort=high], nil)", cli, err)
	}

	// Verify read-only catalog probe neither mutated .workspace-trusted nor created user chat entries.
	afterTrust := snapshotCursorTrustFiles(realCursorRoot)
	if len(afterTrust) != len(beforeTrust) {
		t.Fatalf("catalog probe changed .workspace-trusted file count: before=%d after=%d", len(beforeTrust), len(afterTrust))
	}
	for k, v := range beforeTrust {
		if afterTrust[k] != v {
			t.Fatalf("catalog probe modified .workspace-trusted file %s", k)
		}
	}
	afterChats := snapshotCursorChatFiles(realCursorRoot)
	for rel := range afterChats {
		if !beforeChats[rel] {
			t.Fatalf("catalog probe unexpectedly created user chat file %s", rel)
		}
	}
}

func TestPrepareAndResolveTerminalCLIModel(t *testing.T) {
	reset := func() {
		cursorACPContextCacheMu.Lock()
		cursorACPContextCache = map[string]cursorACPModelContext{}
		cursorACPContextCacheMu.Unlock()
	}
	t.Cleanup(reset)

	// Non-1M models do not require refresh and pass through unchanged.
	reset()
	refreshes := 0
	got, err := PrepareTerminalCLIModel("gemini-4-neon-high", "", func() error {
		refreshes++
		return nil
	})
	if err != nil || got != "gemini-4-neon-high" || refreshes != 0 {
		t.Fatalf("non-1M PrepareTerminalCLIModel = (%q, %v, refreshes=%d), want (gemini-4-neon-high, nil, 0)", got, err, refreshes)
	}

	// Explicit [1m] with empty cache and refresh failing to populate metadata must fail loudly (no downgrade).
	reset()
	if _, err := PrepareTerminalCLIModel("gemini-4-neon-high[1m]", "", func() error {
		refreshes++
		return nil
	}); err == nil {
		t.Fatal("expected error for explicit [1m] when refresh does not populate ACP metadata")
	}
	if refreshes != 1 {
		t.Fatalf("refreshes = %d, want 1", refreshes)
	}

	// Explicit [1m] refreshes once and succeeds when ACP metadata confirms 1M + explicit effort overrides suffix.
	reset()
	refreshes = 0
	got, err = PrepareTerminalCLIModel("gemini-4-neon-high[1m]", "low", func() error {
		refreshes++
		rememberCursorACPContexts(map[string]cursorACPModelContext{
			"gemini-4-neon": {
				DefaultWindow:   300_000,
				Has1M:           true,
				ThoughtConfigID: "reasoning_effort",
				ThoughtValues:   []string{"low", "medium", "high", "xhigh"},
			},
		})
		return nil
	})
	if err != nil || got != "gemini-4-neon[context=1m,reasoning_effort=low]" || refreshes != 1 {
		t.Fatalf("PrepareTerminalCLIModel after refresh = (%q, %v, refreshes=%d), want (gemini-4-neon[context=1m,reasoning_effort=low], nil, 1)", got, err, refreshes)
	}

	// CachedTerminalCLIModel honors explicit effort over suffix for cursor and returns empty for other kinds.
	if cached := CachedTerminalCLIModel("cursor", "gemini-4-neon-high[1m]", "low"); cached != "gemini-4-neon[context=1m,reasoning_effort=low]" {
		t.Fatalf("CachedTerminalCLIModel(cursor, low) = %q, want gemini-4-neon[context=1m,reasoning_effort=low]", cached)
	}
	if cached := CachedTerminalCLIModel("claude", "gemini-4-neon-high[1m]", "low"); cached != "" {
		t.Fatalf("CachedTerminalCLIModel(claude) = %q, want empty", cached)
	}

	// ResolveTerminalRestoreModel uses persisted cliModel across restarts even when cache is cold.
	reset()
	if cli, ok := ResolveTerminalRestoreModel("cursor-agent", "gemini-4-neon-high[1m]", "", "gemini-4-neon[context=1m,reasoning_effort=high]", nil); !ok || cli != "gemini-4-neon[context=1m,reasoning_effort=high]" {
		t.Fatalf("ResolveTerminalRestoreModel with persisted cliModel = (%q, %v), want (gemini-4-neon[context=1m,reasoning_effort=high], true)", cli, ok)
	}
	// Explicit [1m] with no persisted cliModel and cold cache refuses restore when refresh is nil or fails to populate metadata.
	if cli, ok := ResolveTerminalRestoreModel("cursor-agent", "gemini-4-neon-high[1m]", "", "", nil); ok || cli != "" {
		t.Fatalf("ResolveTerminalRestoreModel unconfirmed [1m] = (%q, %v), want (\"\", false)", cli, ok)
	}
	// Cold backfilled restore refreshes catalog once and honors explicit effort over the model suffix.
	backfillRefreshes := 0
	if cli, ok := ResolveTerminalRestoreModel("cursor-agent", "gemini-4-neon-high[1m]", "low", "", func() error {
		backfillRefreshes++
		rememberCursorACPContexts(map[string]cursorACPModelContext{
			"gemini-4-neon": {
				DefaultWindow:   300_000,
				Has1M:           true,
				ThoughtConfigID: "thinking",
				ThoughtValues:   []string{"low", "medium", "high"},
			},
		})
		return nil
	}); !ok || cli != "gemini-4-neon[context=1m,thinking=low]" || backfillRefreshes != 1 {
		t.Fatalf("ResolveTerminalRestoreModel backfill refresh = (%q, %v, refreshes=%d), want (gemini-4-neon[context=1m,thinking=low], true, 1)", cli, ok, backfillRefreshes)
	}
	// Non-cursor program signals "no cursor override" ("", true) so caller uses spec.Model.
	if cli, ok := ResolveTerminalRestoreModel("claude", "claude-opus-4-6[1m]", "", "", nil); !ok || cli != "" {
		t.Fatalf("ResolveTerminalRestoreModel(claude) = (%q, %v), want (\"\", true)", cli, ok)
	}
	// Non-1M cursor model requires no CLI override even with cold cache.
	reset()
	if cli, ok := ResolveTerminalRestoreModel("cursor-agent", "gemini-4-neon-high", "", "", nil); !ok || cli != "" {
		t.Fatalf("ResolveTerminalRestoreModel(cursor non-1M) = (%q, %v), want (\"\", true)", cli, ok)
	}
	// Explicit [1m] with no persisted cliModel resolves from warm cache when metadata confirms 1M.
	rememberCursorACPContexts(map[string]cursorACPModelContext{
		"gemini-4-neon": {
			DefaultWindow:   300_000,
			Has1M:           true,
			ThoughtConfigID: "reasoning_effort",
			ThoughtValues:   []string{"low", "medium", "high", "xhigh"},
		},
	})
	if cli, ok := ResolveTerminalRestoreModel("cursor-agent", "gemini-4-neon-high[1m]", "", "", nil); !ok || cli != "gemini-4-neon[context=1m,reasoning_effort=high]" {
		t.Fatalf("ResolveTerminalRestoreModel(cursor warm-cache 1M) = (%q, %v), want (gemini-4-neon[context=1m,reasoning_effort=high], true)", cli, ok)
	}
}

func TestFormatCursorTerminalCLIModelFailClosedModifiersAndThoughtIDs(t *testing.T) {
	// findACPThoughtConfigOption recognizes thinking and thought_level IDs even without category thought_level.
	for _, id := range []string{"thinking", "thought_level", "reasoning_effort", "reasoning", "effort"} {
		opt, ok := findACPThoughtConfigOption([]acpConfigOption{{ID: id, CurrentValue: "high"}})
		if !ok || opt.ID != id {
			t.Fatalf("findACPThoughtConfigOption(%q) = (%+v, %v), want match", id, opt, ok)
		}
	}

	// Parsed effort or fast variants must fail closed rather than silently dropping the variant when ACP metadata lacks that option.
	contexts := map[string]cursorACPModelContext{
		"gemini-4-neon": {
			DefaultWindow: 300_000,
			Has1M:         true,
		},
	}
	if got, err := formatCursorTerminalCLIModel("gemini-4-neon-high[1m]", "", contexts); err == nil {
		t.Fatalf("expected error when effort cannot be encoded, got %q", got)
	}
	if got, err := formatCursorTerminalCLIModel("gemini-4-neon[1m]", "low", contexts); err == nil {
		t.Fatalf("expected error when explicit effort cannot be encoded, got %q", got)
	}
	if got, err := formatCursorTerminalCLIModel("gemini-4-neon-fast[1m]", "", contexts); err == nil {
		t.Fatalf("expected error when fast cannot be encoded, got %q", got)
	}
	if got, err := formatCursorTerminalCLIModel("gemini-4-neon[1m]", "", contexts); err != nil || got != "gemini-4-neon[context=1m]" {
		t.Fatalf("plain 1m without variants = (%q, %v), want (gemini-4-neon[context=1m], nil)", got, err)
	}
}
