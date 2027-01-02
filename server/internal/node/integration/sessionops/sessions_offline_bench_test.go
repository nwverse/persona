//go:build !windows

package sessionops_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// BenchmarkScanOffline measures cold-start offline scanning through sessions.list
// in a directory populated with 7–30 day non-Space transcripts and >200 fresh (<7d)
// transcripts (matching the production ratio where stale non-Space and over-cap
// files dominate total disk reads).
func BenchmarkScanOffline(b *testing.B) {
	now := time.Now().UTC().Truncate(time.Second)
	home := b.TempDir()
	data := filepath.Join(home, ".persona")
	codexHome := filepath.Join(home, ".codex")
	for _, dir := range []string{data, codexHome} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			b.Fatal(err)
		}
	}
	b.Setenv("HOME", home)
	b.Setenv("PERSONA_HOME", "")
	b.Setenv("PATH", b.TempDir())
	b.Setenv("CODEX_HOME", codexHome)
	b.Setenv("CLAUDE_CONFIG_DIR", "")
	b.Setenv("HERDR_SOCKET_PATH", filepath.Join(home, "herdr.sock"))
	b.Setenv("TMUX", "")
	b.Setenv("TMUX_PANE", "")
	b.Setenv("PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES", "1")

	workDir := filepath.Join(home, ".claude", "projects", "-work-monorepo")
	// 1,200 stale 7–30d non-Space files (modeled on the 6,494 production ratio).
	for i := range 1200 {
		id := fmt.Sprintf("41000000-0000-4000-8000-%012d", i)
		at := now.Add(-8*24*time.Hour - time.Duration(i)*time.Minute)
		writeOfflineClaudeTranscript(b, workDir, id, "/work/monorepo", "sdk-cli", "stale bench", at)
	}
	// 400 fresh <7d non-Space files (every 10th is a one-shot run, rest are valid CLI sessions).
	for i := range 400 {
		id := fmt.Sprintf("42000000-0000-4000-8000-%012d", i)
		at := now.Add(-time.Duration(i+1) * time.Minute)
		ep := "cli"
		if i%10 == 0 {
			ep = "sdk-cli"
		}
		writeOfflineClaudeTranscript(b, workDir, id, "/work/monorepo", ep, "fresh bench", at)
	}

	ctx, cancel := context.WithCancel(context.Background())
	nodeEnd, hubEnd := net.Pipe()
	hub := rpc.New("hub", hubEnd)
	hub.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "state.load" {
			return map[string]any{"sessions": map[string]any{}}, nil
		}
		return map[string]any{}, nil
	}
	hub.OnEvent = func(string, json.RawMessage) {}
	nd, err := node.New("bench")
	if err != nil {
		b.Fatal(err)
	}
	cfg := node.LocalConfig{
		DataDir:     data,
		AttachPath:  filepath.Join(data, "attach.sock"),
		HookPath:    filepath.Join(data, "hook.sock"),
		RuntimePath: filepath.Join(data, "runtime.sock"),
	}
	var wg sync.WaitGroup
	wg.Go(func() { _ = node.ServeStandalone(ctx, nd, cfg, nodeEnd, nodeEnd) })
	wg.Go(func() { _ = hub.Serve(ctx, hubEnd) })
	b.Cleanup(func() {
		cancel()
		_ = hubEnd.Close()
		_ = nodeEnd.Close()
		wg.Wait()
	})

	var dummy any
	if err := hub.Call(ctx, "node.configure", map[string]any{
		"engine":     "none",
		"machine_id": "bench-box",
		"codex": map[string]any{
			"homes":       []string{codexHome},
			"legacy_home": codexHome,
			"discovery":   false,
		},
	}, &dummy); err != nil {
		b.Fatal(err)
	}

	var out struct {
		Sessions []proto.Session `json:"sessions"`
	}
	// Warm up one call so launcher/state setup is complete before timing cold offline rescans.
	if err := hub.Call(ctx, "sessions.list", map[string]any{}, &out); err != nil {
		b.Fatal(err)
	}
	if len(out.Sessions) != 80 {
		b.Fatalf("expected 80 offline sessions, got %d", len(out.Sessions))
	}

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		claude.ClearEntrypointCache()
		// setKept calls forgetOfflineScan(), forcing a cold scanOffline() on every iteration.
		if err := hub.Call(ctx, "node.configure", map[string]any{"keep_sessions": []string{}}, &dummy); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		if err := hub.Call(ctx, "sessions.list", map[string]any{}, &out); err != nil {
			b.Fatal(err)
		}
	}
}

func writeColdScanTranscript(tb testing.TB, dir, id, cwd, entrypoint string, at time.Time, approxBytes int) string {
	tb.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		tb.Fatal(err)
	}
	ts := at.UTC().Format(time.RFC3339Nano)
	var sb strings.Builder
	sb.Grow(approxBytes + 2048)
	fmt.Fprintf(&sb, `{"type":"user","uuid":"u0","sessionId":%q,"timestamp":%q,"cwd":%q,"entrypoint":%q,"message":{"role":"user","content":"cold scan benchmark turn"}}`+"\n", id, ts, cwd, entrypoint)
	chunk := strings.Repeat("a", 1500)
	for seq := 1; sb.Len() < approxBytes; seq++ {
		fmt.Fprintf(&sb, `{"type":"assistant","uuid":"a%d","parentUuid":"u0","sessionId":%q,"timestamp":%q,"cwd":%q,"entrypoint":%q,"message":{"role":"assistant","content":[{"type":"text","text":"step %d %s"}]}}`+"\n", seq, id, ts, cwd, entrypoint, seq, chunk)
	}
	fmt.Fprintf(&sb, `{"type":"assistant","uuid":"aend","parentUuid":"u0","sessionId":%q,"timestamp":%q,"cwd":%q,"entrypoint":%q,"message":{"role":"assistant","content":[{"type":"text","text":"final cold scan answer"}]}}`+"\n", id, ts, cwd, entrypoint)
	p := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(p, []byte(sb.String()), 0o600); err != nil {
		tb.Fatal(err)
	}
	if err := os.Chtimes(p, at, at); err != nil {
		tb.Fatal(err)
	}
	return p
}

// BenchmarkScanOfflineColdStartMultiFile measures true cold-start offline scanning
// (brand-new Node with empty transcriptMetaCache and bgScan cache per iteration)
// across realistic <=4 MiB JSONL transcripts (ordinary + assistant buckets) that
// trigger synchronous readQuickMetaSince + ScanBackground full-file scans.
func BenchmarkScanOfflineColdStartMultiFile(b *testing.B) {
	now := time.Now().UTC().Truncate(time.Second)
	home := b.TempDir()
	data := filepath.Join(home, ".persona")
	codexHome := filepath.Join(home, ".codex")
	for _, dir := range []string{data, codexHome} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			b.Fatal(err)
		}
	}
	b.Setenv("HOME", home)
	b.Setenv("PERSONA_HOME", "")
	b.Setenv("PATH", b.TempDir())
	b.Setenv("CODEX_HOME", codexHome)
	b.Setenv("CLAUDE_CONFIG_DIR", "")
	b.Setenv("HERDR_SOCKET_PATH", filepath.Join(home, "herdr.sock"))
	b.Setenv("TMUX", "")
	b.Setenv("TMUX_PANE", "")
	b.Setenv("PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES", "1")

	workDir := filepath.Join(home, ".claude", "projects", "-work-coldbench")
	assistDir := identity.AssistantDir(home)
	assistProj := filepath.Join(home, ".claude", "projects", claudeProjectName(assistDir))

	// 80 ordinary + 40 assistant transcripts (~512 KiB each, <=4 MiB sync bgScan limit).
	const (
		ordinaryCount  = 80
		assistantCount = 40
		approxSize     = 512 << 10
	)
	for i := range ordinaryCount {
		id := fmt.Sprintf("61000000-0000-4000-8000-%012d", i)
		at := now.Add(-time.Duration(i+1) * time.Minute)
		writeColdScanTranscript(b, workDir, id, "/work/coldbench", "cli", at, approxSize)
	}
	for i := range assistantCount {
		id := fmt.Sprintf("62000000-0000-4000-8000-%012d", i)
		at := now.Add(-time.Duration(i+1) * time.Minute)
		writeColdScanTranscript(b, assistProj, id, assistDir, "sdk-cli", at, approxSize)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		claude.ClearEntrypointCache()
		ctx, cancel := context.WithCancel(context.Background())
		nodeEnd, hubEnd := net.Pipe()
		hub := rpc.New("hub", hubEnd)
		hub.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == "state.load" {
				return map[string]any{"sessions": map[string]any{}}, nil
			}
			return map[string]any{}, nil
		}
		hub.OnEvent = func(string, json.RawMessage) {}
		nd, err := node.New("coldbench")
		if err != nil {
			cancel()
			b.Fatal(err)
		}
		cfg := node.LocalConfig{
			DataDir:     data,
			AttachPath:  filepath.Join(data, "attach.sock"),
			HookPath:    filepath.Join(data, "hook.sock"),
			RuntimePath: filepath.Join(data, "runtime.sock"),
		}
		var wg sync.WaitGroup
		wg.Go(func() { _ = node.ServeStandalone(ctx, nd, cfg, nodeEnd, nodeEnd) })
		wg.Go(func() { _ = hub.Serve(ctx, hubEnd) })

		var dummy any
		if err := hub.Call(ctx, "node.configure", map[string]any{
			"engine":        "none",
			"machine_id":    "cold-bench-box",
			"keep_sessions": []string{},
			"codex": map[string]any{
				"homes":       []string{codexHome},
				"legacy_home": codexHome,
				"discovery":   false,
			},
		}, &dummy); err != nil {
			cancel()
			_ = hubEnd.Close()
			_ = nodeEnd.Close()
			wg.Wait()
			b.Fatal(err)
		}

		var out struct {
			Sessions []proto.Session `json:"sessions"`
		}
		b.StartTimer()
		err = hub.Call(ctx, "sessions.list", map[string]any{}, &out)
		b.StopTimer()

		cancel()
		_ = hubEnd.Close()
		_ = nodeEnd.Close()
		wg.Wait()

		if err != nil {
			b.Fatal(err)
		}
		if len(out.Sessions) != ordinaryCount+assistantCount {
			b.Fatalf("expected %d offline sessions, got %d", ordinaryCount+assistantCount, len(out.Sessions))
		}
	}
}
