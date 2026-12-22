//go:build !node_shard || node_cursoracp

package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCursorHookKindAcceptsPaneLessPreCompactAndPersistsSnapshot(t *testing.T) {
	dir := t.TempDir()
	n := &Node{home: dir, dir: dir}
	conv := "d347d7ba-2fc0-455e-b4b4-cc1af2b96f96"

	// Non-preCompact events still require a pane.
	if res := n.cursorHookKind(sockRequest{
		Kind:  nodeclient.CursorHookKind,
		Input: json.RawMessage(`{"event":"stop","conversation":"` + conv + `"}`),
	}); res["ok"] != false {
		t.Fatalf("pane-less stop = %v, want ok=false", res)
	}

	// Pane-less PreCompact (both camelCase and PascalCase) succeeds and persists snapshot.
	payload := `{"event":"PreCompact","conversation":"` + conv + `","trigger":"auto","context_usage_percent":90.2,` +
		`"context_tokens":180400,"context_window_size":200000,"message_count":40,"messages_to_compact":28,"is_first_compaction":true}`
	if res := n.cursorHookKind(sockRequest{
		Kind:  nodeclient.CursorHookKind,
		Input: json.RawMessage(payload),
	}); res["ok"] != true {
		t.Fatalf("pane-less PreCompact = %v, want ok=true", res)
	}

	snap, ok := n.cursorPreCompactSnapshot(conv)
	if !ok {
		t.Fatal("missing snapshot after preCompact hook")
	}
	if snap.Trigger != "auto" || snap.ContextTokens != 180400 || snap.ContextWindowSize != 200000 ||
		snap.MessageCount != 40 || snap.MessagesToCompact != 28 || !snap.IsFirstCompaction || snap.Compactions != 1 {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}

	// A fresh Node instance reloads the persisted snapshot from <dir>/run/cursor-precompact-snapshots.json.
	n2 := &Node{home: dir, dir: dir}
	reloaded, ok := n2.cursorPreCompactSnapshot(conv)
	if !ok || reloaded.ContextTokens != 180400 || reloaded.ContextWindowSize != 200000 || reloaded.Compactions != 1 {
		t.Fatalf("reloaded snapshot = %+v (ok=%v)", reloaded, ok)
	}

	// A second compaction increments the compaction count and preserves history.
	payload2 := `{"event":"preCompact","conversation":"` + conv + `","trigger":"manual","context_tokens":175000,"context_window_size":200000,"is_first_compaction":false}`
	if res := n2.cursorHookKind(sockRequest{
		Kind:  nodeclient.CursorHookKind,
		Input: json.RawMessage(payload2),
	}); res["ok"] != true {
		t.Fatalf("second preCompact = %v, want ok=true", res)
	}
	reloaded2, ok := n2.cursorPreCompactSnapshot(conv)
	if !ok || reloaded2.Compactions != 2 || reloaded2.Trigger != "manual" || reloaded2.IsFirstCompaction {
		t.Fatalf("second snapshot = %+v (ok=%v)", reloaded2, ok)
	}
}

func TestCursorACPPreCompactRoutesToLiveSessionCalibratesAndResetsWarning(t *testing.T) {
	// Ensure proto.ContextNearlyFullShare (0.85) for Claude/Codex is unchanged.
	if proto.ContextNearlyFullShare != 0.85 {
		t.Fatalf("ContextNearlyFullShare = %v, want 0.85", proto.ContextNearlyFullShare)
	}
	if cursor.ContextWarnShare != 0.75 {
		t.Fatalf("ContextWarnShare = %v, want 0.75", cursor.ContextWarnShare)
	}

	dir := t.TempDir()
	conv := "a1b2c3d4-e5f6-4789-abcd-ef0123456789"
	sid := cursor.ECursorIDPrefix + conv

	bridge := cursor.NewBridgeForTest(dir)
	bridge.SetContextWindowLookup(contextWindowOf)
	s := cursor.NewSessionForTest(sid, conv, proto.StatusIdle, false, nil)
	s.SetModelForTest("claude-opus-4-6")
	bridge.SessionsForTest()[sid] = s

	rh := &RuntimeHost{}
	rh.cursorACP().active = bridge
	n := &Node{home: dir, dir: dir, runtimeHost: rh}

	// Below 75% of 200k (e.g. ~50k tokens): no warning emitted.
	s.MuLockForTest()
	s.AppendItemLockedForTest(proto.Item{Role: "user", Kind: proto.KindText, Text: strings.Repeat("a", 200_000)}) // ~50k tokens
	if _, warned := s.MaybeEmitContextWarningLockedForTest(contextWindowOf); warned {
		s.MuUnlockForTest()
		t.Fatal("warned below 75% threshold")
	}
	if s.ContextTokensForTest() < 45_000 || s.ContextWindowForTest() != 200_000 {
		s.MuUnlockForTest()
		t.Fatalf("usage = %d / %d", s.ContextTokensForTest(), s.ContextWindowForTest())
	}

	// Push over 75% (add ~110k tokens -> ~160k / 200k = 80%, still below 85% Claude/Codex share).
	s.AppendItemLockedForTest(proto.Item{Role: "assistant", Kind: proto.KindText, Text: strings.Repeat("b", 440_000)})
	warn1, warned := s.MaybeEmitContextWarningLockedForTest(contextWindowOf)
	if !warned {
		s.MuUnlockForTest()
		t.Fatalf("expected 75%% early warning at %d/%d", s.ContextTokensForTest(), s.ContextWindowForTest())
	}
	if warn1.Role != "system" || warn1.Kind != proto.KindNotice || !strings.Contains(warn1.Text, "90%") {
		s.MuUnlockForTest()
		t.Fatalf("unexpected warning notice: %+v", warn1)
	}
	// Deduplicated: calling again above 75% must not emit a second warning.
	if _, again := s.MaybeEmitContextWarningLockedForTest(contextWindowOf); again {
		s.MuUnlockForTest()
		t.Fatal("emitted duplicate 75% warning before compaction")
	}
	s.MuUnlockForTest()

	// Session row exposes estimated context_tokens and context_window.
	row := s.RowMapForTest()
	if row["context_tokens"].(int) < 150_000 || row["context_window"].(int) != 200_000 {
		t.Fatalf("rowMap context = %v / %v", row["context_tokens"], row["context_window"])
	}

	// Deliver pane-less PreCompact ground truth (180k / 200k) through cursorHookKind.
	preCompactPayload := `{"event":"preCompact","conversation":"` + conv + `","trigger":"auto","context_usage_percent":90,` +
		`"context_tokens":180000,"context_window_size":200000,"message_count":20,"messages_to_compact":16,"is_first_compaction":true}`
	if res := n.cursorHookKind(sockRequest{
		Kind:  nodeclient.CursorHookKind,
		Input: json.RawMessage(preCompactPayload),
	}); res["ok"] != true {
		t.Fatalf("cursorHookKind preCompact = %v, want ok=true", res)
	}

	s.MuLockForTest()
	if s.CompactionsForTest() != 1 {
		s.MuUnlockForTest()
		t.Fatalf("compactions = %d, want 1", s.CompactionsForTest())
	}
	if s.ContextWarnedForTest() {
		s.MuUnlockForTest()
		t.Fatal("contextWarned was not reset after PreCompact")
	}
	if s.CalibrationRatioForTest() <= 1.0 || s.CalibrationRatioForTest() > 1.3 {
		s.MuUnlockForTest()
		t.Fatalf("calibrationRatio = %v, expected ~1.125", s.CalibrationRatioForTest())
	}
	if s.ContextTokensForTest() >= 150_000 {
		s.MuUnlockForTest()
		t.Fatalf("post-compaction contextTokens = %d, expected drop well below 75%%", s.ContextTokensForTest())
	}
	items := s.ItemsForTest()
	lastItem := items[len(items)-1]
	if lastItem.Kind != proto.KindNotice || lastItem.Compact == nil || lastItem.Compact.PreTokens != 180000 || lastItem.Compact.Trigger != "auto" {
		s.MuUnlockForTest()
		t.Fatalf("expected compaction notice item, got %+v", lastItem)
	}

	// After compaction, crossing 75% again triggers a fresh warning (using calibrated estimator).
	s.AppendItemLockedForTest(proto.Item{Role: "user", Kind: proto.KindText, Text: strings.Repeat("c", 500_000)})
	warn2, warned2 := s.MaybeEmitContextWarningLockedForTest(contextWindowOf)
	s.MuUnlockForTest()
	if !warned2 || !strings.Contains(warn2.Text, "90%") {
		t.Fatalf("expected fresh warning after compaction reset, got warned=%v item=%+v", warned2, warn2)
	}
}

func TestCursorContextConcurrentAccess(t *testing.T) {
	dir := t.TempDir()
	conv := "b2c3d4e5-f6a7-4890-bcde-f01234567890"
	sid := cursor.ECursorIDPrefix + conv
	bridge := cursor.NewBridgeForTest(dir)
	bridge.SetContextWindowLookup(contextWindowOf)
	s := cursor.NewSessionForTest(sid, conv, proto.StatusIdle, false, nil)
	s.SetModelForTest("auto")
	bridge.SessionsForTest()[sid] = s
	rh := &RuntimeHost{}
	rh.cursorACP().active = bridge
	n := &Node{home: dir, dir: dir, runtimeHost: rh}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if idx%2 == 0 {
				payload := `{"event":"preCompact","conversation":"` + conv + `","trigger":"auto","context_tokens":180000,"context_window_size":200000}`
				n.cursorHookKind(sockRequest{Kind: nodeclient.CursorHookKind, Input: json.RawMessage(payload)})
			} else {
				s.MuLockForTest()
				s.AppendItemLockedForTest(proto.Item{Role: "user", Kind: proto.KindText, Text: strings.Repeat("x", 4000)})
				s.MaybeEmitContextWarningLockedForTest(contextWindowOf)
				s.MuUnlockForTest()
				_ = s.RowMapForTest()
			}
		}(i)
	}
	wg.Wait()
}

func TestCursorContextWindowResolution(t *testing.T) {
	if got := cursor.ResolveContextWindow(contextWindowOf, "auto", "", 300_000, 10_000); got != 300_000 {
		t.Fatalf("recorded window = %d, want 300000", got)
	}
	if got := cursor.ResolveContextWindow(contextWindowOf, "auto", "1m", 0, 10_000); got != 1_000_000 {
		t.Fatalf("acpContext 1m = %d, want 1000000", got)
	}
	if got := cursor.ResolveContextWindow(contextWindowOf, "auto", "300k", 0, 10_000); got != 300_000 {
		t.Fatalf("acpContext 300k = %d, want 300000", got)
	}
	if got := cursor.ResolveContextWindow(contextWindowOf, "claude-opus-4-6[1m]", "", 0, 10_000); got != 1_000_000 {
		t.Fatalf("model 1m = %d, want 1000000", got)
	}
	if got := cursor.ResolveContextWindow(contextWindowOf, "auto", "", 0, 10_000); got != cursor.DefaultContextWindow {
		t.Fatalf("fallback window = %d, want %d", got, cursor.DefaultContextWindow)
	}
}

func TestCursorHooksIncludesPreCompactPreservesUserAndOptOut(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".persona")
	cursorDir := filepath.Join(home, ".cursor")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cursorDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_CURSOR_HOME", "")

	hooksPath := filepath.Join(cursorDir, "hooks.json")
	existing := `{"version":1,"hooks":{"preCompact":[{"command":"my-custom-precompact","timeout":10}],"stop":[{"command":"my-stop"}]}}`
	if err := os.WriteFile(hooksPath, []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}

	want := cursor.ECursorHooksWanted("/opt/personad", dir, home)
	if _, ok := want[nodeclient.CursorEventPreCompact]; !ok {
		t.Fatal("cursorHooksWanted missing preCompact")
	}

	changed, err := cursor.EEditCursorHooks(hooksPath, want)
	if err != nil || !changed {
		t.Fatalf("first editCursorHooks: changed=%v err=%v", changed, err)
	}
	// Idempotent second call.
	changed2, err := cursor.EEditCursorHooks(hooksPath, want)
	if err != nil || changed2 {
		t.Fatalf("second editCursorHooks: changed=%v err=%v", changed2, err)
	}

	raw, err := os.ReadFile(hooksPath)
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Hooks map[string][]struct {
			Command string `json:"command"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	pc := parsed.Hooks[nodeclient.CursorEventPreCompact]
	if len(pc) != 2 || pc[0].Command != "my-custom-precompact" || !strings.Contains(pc[1].Command, "--cursor preCompact") {
		t.Fatalf("preCompact hooks = %+v, want user entry first then Persona entry", pc)
	}

	// Opt-out file prevents ensureCursorHooksForLaunch from modifying hooks.json.
	if err := os.WriteFile(filepath.Join(dir, cursor.ECursorHooksOffFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hooksPath, []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}
	n := &Node{home: home, dir: dir, bin: "/opt/personad"}
	n.ensureCursorHooksForLaunch()
	afterOptOut, _ := os.ReadFile(hooksPath)
	if string(afterOptOut) != existing {
		t.Fatalf("opt-out ignored: hooks.json changed to %s", afterOptOut)
	}
}
