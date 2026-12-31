package agymodels

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agygeminidir"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agytest"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testkit/agyfakeacp"
)

func waitAgyWarmUntil(t *testing.T, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	if cond() {
		return
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			if cond() {
				return
			}
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", desc)
		}
	}
}

// Scenario 1: Warm reuse hit (same PID, exact Text ignoring thought chunks, Model, Usage,
// isolated HOME/env/settings/empty agent.md, per-session brain/conversations/annotations cleanup,
// plus gemini-api-key authenticate and builtinAgyBacked direct exec).
func TestModelRunAgyWarmReuseAndSessionCleanup(t *testing.T) {
	fx := setupFakeAgyWarm(t, nil)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", fx.realAgy)
	setAgyWarmManaged(fx.node, proto.ManagedLauncher{Name: "agy-gw", Agent: agyAgent, BaseURL: "https://gateway.example", APIKey: "fixture-gemini-key"})

	wantUsage := aiwire.Usage{
		InputTokens:              120,
		OutputTokens:             35,
		CacheReadInputTokens:     400,
		CacheCreationInputTokens: 15,
	}

	var firstWorkerDir string
	for i := range 3 {
		got, err := runModelWithNode(t, fx.node, proto.ModelRunParams{
			Launcher: "agy-gw",
			Model:    "gemini-4-hydrogen-low",
			Effort:   "low",
			Prompt:   fmt.Sprintf("turn-%d", i),
		})
		a, ok := got.(proto.ModelRunAnswer)
		if err != nil || !ok {
			t.Fatalf("turn %d failed: %#v %v", i, got, err)
		}
		if a.Text != fmt.Sprintf("warm(sys=):turn-%d", i) {
			t.Fatalf("turn %d text = %q", i, a.Text)
		}
		if strings.Contains(a.Text, "SECRET_THOUGHT") {
			t.Fatalf("thought chunk leaked into answer: %q", a.Text)
		}
		if a.Model != "gemini-4-hydrogen-low" || a.Usage != wantUsage {
			t.Fatalf("turn %d model/usage mismatch: model=%q usage=%+v", i, a.Model, a.Usage)
		}
		if i == 0 {
			pool := fx.node.agyRuns().agyPool()
			pool.Lock()
			if pool.soleWorkerLocked() != nil {
				firstWorkerDir = pool.soleWorkerLocked().WorkerDir()
			}
			pool.Unlock()
		}
	}

	events := readFakeTrace(t, fx.tracePath)
	var startups, auths, news, closes []agyfakeacp.TraceEvent
	for _, ev := range events {
		switch ev.Method {
		case "startup":
			startups = append(startups, ev)
		case "authenticate":
			auths = append(auths, ev)
		case "session/new":
			news = append(news, ev)
		case "session/close":
			closes = append(closes, ev)
		}
	}
	if len(startups) != 1 {
		t.Fatalf("expected 1 warm startup, got %d", len(startups))
	}
	st := startups[0]
	if st.DisableAutoUpdate != "true" || st.ConfigDirEnv != "" {
		t.Fatalf("unexpected env: disableAutoUpdate=%q configDir=%q", st.DisableAutoUpdate, st.ConfigDirEnv)
	}
	if st.HasAgentsMD || !strings.HasSuffix(st.AgentMD, "---\n") {
		t.Fatalf("expected empty-body agent.md and no AGENTS.md: hasAgentsMD=%v agentMD=%q", st.HasAgentsMD, st.AgentMD)
	}
	if !strings.Contains(st.SettingsJSON, `"toolPermission":"strict"`) || !strings.Contains(st.SettingsJSON, `"modelProvider":"gemini"`) {
		t.Fatalf("unexpected isolated settings.json: %s", st.SettingsJSON)
	}
	// The launcher's channel reaches the worker in its own environment only.
	if st.GeminiKey != "fixture-gemini-key" || st.GeminiBaseURL != "https://gateway.example" {
		t.Fatalf("managed channel not in the worker's environment: key set=%v base=%q", st.GeminiKey != "", st.GeminiBaseURL)
	}
	if len(auths) != 1 || auths[0].AuthMethod != "gemini-api-key" {
		t.Fatalf("expected 1 gemini-api-key authenticate, got %+v", auths)
	}
	if len(news) != 3 || len(closes) != 3 {
		t.Fatalf("expected 3 session/new and 3 session/close, got %d / %d", len(news), len(closes))
	}
	for _, ev := range news {
		if ev.PID != st.PID || ev.MCPServersCount != 0 {
			t.Fatalf("expected same PID %d and mcpServers=[], got %+v", st.PID, ev)
		}
		// Guardrail ③: per-session brain/conversations/annotations must be deleted right after session/close.
		isoData := filepath.Join(st.GeminiDir, "antigravity-cli")
		for _, p := range []string{
			filepath.Join(isoData, "brain", ev.SessionID),
			filepath.Join(isoData, "conversations", ev.SessionID+".db"),
			filepath.Join(isoData, "conversations", ev.SessionID+".db-wal"),
			filepath.Join(isoData, "annotations", ev.SessionID+".pbtxt"),
		} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Errorf("session artifact leaked on disk: %s", p)
			}
		}
	}

	// Verify builtinAgyBacked direct exec path too.
	t.Run("builtin agy companion direct exec", func(t *testing.T) {
		fx2 := setupFakeAgyWarm(t, nil)
		n := newTestNode(fx2.home)
		n.host.bin = fx2.exePath
		n.verified = true
		t.Cleanup(n.agyRuns().Close)
		for range 2 {
			got, err := runModelWithNode(t, n, proto.ModelRunParams{Launcher: "agy", Prompt: "hello"})
			if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != "warm(sys=):hello" {
				t.Fatalf("builtin warm failed: %#v %v", got, err)
			}
		}
		evs := readFakeTrace(t, fx2.tracePath)
		startupCount := 0
		for _, ev := range evs {
			if ev.Method == "startup" {
				startupCount++
			}
		}
		if startupCount != 1 {
			t.Fatalf("expected 1 builtin warm worker startup across 2 turns, got %d", startupCount)
		}
	})

	fx.node.agyRuns().Close()
	if firstWorkerDir != "" {
		if _, err := os.Stat(firstWorkerDir); !os.IsNotExist(err) {
			t.Fatalf("workerDir left behind after close: %s", firstWorkerDir)
		}
	}
}

func TestAgyWarmRejectsIncompatibleProtocol(t *testing.T) {
	fx := setupFakeAgyWarm(t, map[string]string{"FAKE_ACP_MODE": "wrong_protocol"})
	got, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "version"})
	if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != "cold:version" {
		t.Fatalf("incompatible initialize must fall back before session/new: %#v %v", got, err)
	}
	for _, ev := range readFakeTrace(t, fx.tracePath) {
		if ev.Method == "session/new" {
			t.Fatal("started a session on an incompatible worker")
		}
	}
}

func TestAgyWarmUnsupportedExpiresOnUpgrade(t *testing.T) {
	fx := setupFakeAgyWarm(t, nil)
	p := proto.ModelRunParams{Launcher: "agy", Prompt: "upgrade"}
	t.Setenv("FAKE_ACP_MODE", "no_cap")
	got, err := runModelWithNode(t, fx.node, p)
	if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != "cold:upgrade" {
		t.Fatalf("unexpected fallback: %+v %v", got, err)
	}
	t.Setenv("FAKE_ACP_MODE", "")
	updated := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(fx.exePath, updated, updated); err != nil {
		t.Fatal(err)
	}
	if a := mustAgyWarmRun(t, fx.node, p); a.Text != "warm(sys=):upgrade" {
		t.Fatalf("upgraded binary did not reprobe: %+v", a)
	}
}

// Scenario 2: Dynamic System isolation (ALPHA -> BETA -> empty) and fail-closed fallback + caching
// when initialize omits systemPrompt.append capability.
func TestModelRunAgyWarmSystemIsolationAndCapabilityFallback(t *testing.T) {
	t.Run("dynamic system isolation on single worker", func(t *testing.T) {
		fx := setupFakeAgyWarm(t, nil)
		systems := []string{"ALPHA", "BETA", ""}
		for _, sys := range systems {
			got, err := runModelWithNode(t, fx.node, proto.ModelRunParams{
				Launcher: "agy",
				System:   sys,
				Prompt:   "check",
			})
			a, ok := got.(proto.ModelRunAnswer)
			if err != nil || !ok || a.Text != fmt.Sprintf("warm(sys=%s):check", sys) {
				t.Fatalf("system=%q: got %#v %v", sys, got, err)
			}
		}
		events := readFakeTrace(t, fx.tracePath)
		var news []agyfakeacp.TraceEvent
		for _, ev := range events {
			if ev.Method == "session/new" {
				news = append(news, ev)
			}
		}
		if len(news) != 3 {
			t.Fatalf("expected 3 session/new events, got %d", len(news))
		}
		if news[0].PID != news[1].PID || news[1].PID != news[2].PID {
			t.Fatalf("expected single reused PID across dynamic systems: %+v", news)
		}
		if news[0].SystemAppend != "ALPHA" || !news[0].HasMeta ||
			news[1].SystemAppend != "BETA" || !news[1].HasMeta ||
			news[2].SystemAppend != "" || news[2].HasMeta {
			t.Fatalf("unexpected _meta systemPrompt.append progression: %+v", news)
		}
	})

	t.Run("missing systemPrompt.append fails closed and caches unsupported", func(t *testing.T) {
		fx := setupFakeAgyWarm(t, map[string]string{"FAKE_ACP_MODE": "no_cap"})
		for i := range 2 {
			got, err := runModelWithNode(t, fx.node, proto.ModelRunParams{
				Launcher: "agy",
				System:   "ALPHA",
				Prompt:   fmt.Sprintf("p-%d", i),
			})
			a, ok := got.(proto.ModelRunAnswer)
			if err != nil || !ok || a.Text != fmt.Sprintf("cold:p-%d", i) {
				t.Fatalf("call %d expected cold fallback, got %#v %v", i, got, err)
			}
		}
		events := readFakeTrace(t, fx.tracePath)
		inits, colds := 0, 0
		for _, ev := range events {
			if ev.Method == "initialize" {
				inits++
			}
			if ev.Method == "cold_run" {
				colds++
			}
		}
		if inits != 1 || colds != 2 {
			t.Fatalf("expected 1 cached capability probe and 2 cold runs, got inits=%d colds=%d", inits, colds)
		}
	})
}

// Scenario 3: Static + dynamic availableCommands two-stage fallback (Stage 2 before session/prompt!)
// and path safety (/plan/file.txt stays warm).
func TestModelRunAgyWarmSlashCommandsTwoStageFallback(t *testing.T) {
	fx := setupFakeAgyWarm(t, map[string]string{"FAKE_ACP_DYNAMIC_CMDS": "plan,secretcmd"})

	// 1. First request carries dynamic unknown slash command `/secretcmd`:
	// Stage 1 doesn't know `secretcmd` yet -> enters session/new -> available_commands_update reveals `secretcmd`
	// -> Stage 2 aborts BEFORE session/prompt, calls session/close, and falls back to cold CLI.
	got, err := runModelWithNode(t, fx.node, proto.ModelRunParams{
		Launcher: "agy",
		Prompt:   "please run /secretcmd now",
	})
	if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != "cold:please run /secretcmd now" {
		t.Fatalf("stage2 dynamic slash fallback failed: %#v %v", got, err)
	}

	// 2. Second request with `/secretcmd` hits Stage 1 directly (no new session/new).
	got, err = runModelWithNode(t, fx.node, proto.ModelRunParams{
		Launcher: "agy",
		Prompt:   "/secretcmd",
	})
	if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != "cold:/secretcmd" {
		t.Fatalf("stage1 cached dynamic slash fallback failed: %#v %v", got, err)
	}

	// 3. Static built-in `/plan` falls back directly via Stage 1.
	got, err = runModelWithNode(t, fx.node, proto.ModelRunParams{
		Launcher: "agy",
		Prompt:   "please check /plan now",
	})
	if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != "cold:please check /plan now" {
		t.Fatalf("static slash fallback failed: %#v %v", got, err)
	}

	// 4. Filesystem path `/plan/file.txt` must NOT false-trigger fallback; stays on warm worker.
	got, err = runModelWithNode(t, fx.node, proto.ModelRunParams{
		Launcher: "agy",
		Prompt:   "inspect /plan/file.txt and /secretcmd/readme.md",
	})
	if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != "warm(sys=):inspect /plan/file.txt and /secretcmd/readme.md" {
		t.Fatalf("path prompt should stay on warm worker, got %#v %v", got, err)
	}

	events := readFakeTrace(t, fx.tracePath)
	acpPrompts := 0
	acpNews := 0
	acpCloses := 0
	for _, ev := range events {
		if ev.Mode != "acp" {
			continue
		}
		switch ev.Method {
		case "session/new":
			acpNews++
		case "session/prompt":
			acpPrompts++
			if strings.Contains(ev.Prompt, "/secretcmd ") || ev.Prompt == "/secretcmd" {
				t.Fatalf("session/prompt must never fire for matched slash command: %+v", ev)
			}
		case "session/close":
			acpCloses++
		}
	}
	// session/new #1 (Stage 2 aborted before prompt, closed), session/new #2 (path prompt, prompted & closed).
	if acpNews != 2 || acpPrompts != 1 || acpCloses != 2 {
		t.Fatalf("unexpected ACP counts: news=%d prompts=%d closes=%d", acpNews, acpPrompts, acpCloses)
	}
}

// Scenario 4: Security interception (session/request_permission -> cancelled, elicitation/create -> cancel,
// unexpected non-manage_task tool_call) fails closed and destroys/rebuilds the worker.
func TestModelRunAgyWarmSecurityInterceptionDestroysWorker(t *testing.T) {
	for _, tc := range []struct {
		name           string
		triggerPrompt  string
		wantReplyEvent string
		wantReplySub   string
	}{
		{"request_permission", "TRIGGER_PERMISSION", "permission_reply", `"cancelled"`},
		{"elicitation", "TRIGGER_ELICITATION", "elicitation_reply", `"cancel"`},
		{"unexpected_tool_call", "TRIGGER_TOOL_CALL", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := setupFakeAgyWarm(t, nil)
			// Warm up first to observe PID 1.
			if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "ok-1"}); err != nil {
				t.Fatalf("warmup failed: %v", err)
			}
			pool := fx.node.agyRuns().agyPool()
			pool.Lock()
			pid1 := pool.soleWorkerLocked().PID()
			dir1 := pool.soleWorkerLocked().WorkerDir()
			pool.Unlock()

			// Trigger security violation -> must fail closed and destroy worker.
			if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: tc.triggerPrompt}); err == nil {
				t.Fatalf("%s: expected fail-closed error, got nil", tc.name)
			}
			if _, err := os.Stat(dir1); !os.IsNotExist(err) {
				t.Fatalf("%s: workerDir leaked after security destroy: %s", tc.name, dir1)
			}

			// Next clean request must spawn a brand-new worker PID.
			got, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "ok-2"})
			if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != "warm(sys=):ok-2" {
				t.Fatalf("%s: rebuild failed: %#v %v", tc.name, got, err)
			}
			pool.Lock()
			pid2 := pool.soleWorkerLocked().PID()
			pool.Unlock()
			if pid2 == pid1 {
				t.Fatalf("%s: expected new worker PID after destroy, stayed %d", tc.name, pid1)
			}

			if tc.wantReplyEvent != "" {
				events := readFakeTrace(t, fx.tracePath)
				found := false
				for _, ev := range events {
					if ev.Method == tc.wantReplyEvent && strings.Contains(ev.ClientReply, tc.wantReplySub) {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("%s: did not observe expected %s containing %s in %+v", tc.name, tc.wantReplyEvent, tc.wantReplySub, events)
				}
			}
		})
	}

	// Verify benign manage_task tool_call is tolerated on warm worker.
	t.Run("manage_task tolerated", func(t *testing.T) {
		fx := setupFakeAgyWarm(t, nil)
		got, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "TRIGGER_MANAGE_TASK"})
		if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != "warm(sys=):TRIGGER_MANAGE_TASK" {
			t.Fatalf("manage_task should be tolerated, got %#v %v", got, err)
		}
	})
}

// Scenario 5: 2-way concurrent requests — 1st holds warm worker, 2nd immediately falls back to
// modelRunAgyCold without blocking or spawning a 2nd warm worker, clean under -race.
func TestModelRunAgyWarmConcurrentFallbackNoBlock(t *testing.T) {
	gate := agytest.NewFakeAgyGate(t)

	fx := setupFakeAgyWarm(t, gate.Env())

	type res struct {
		got any
		err error
	}
	ch1 := make(chan res, 1)
	go func() {
		g, e := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "BLOCK_GATE_1"})
		ch1 <- res{g, e}
	}()

	// Wait deterministically until Request 1 is inside warm session/prompt.
	conn := gate.Accept(t, agytest.FakeAgyGateTimeout)

	// Launch Request 2 while Request 1 is still holding the warm worker.
	got2, err2 := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "concurrent-2"})
	if a2, ok := got2.(proto.ModelRunAnswer); err2 != nil || !ok || a2.Text != "cold:concurrent-2" {
		_ = conn.Close()
		t.Fatalf("concurrent request #2 expected immediate cold fallback, got %#v %v", got2, err2)
	}

	// Release Request 1 and verify it finishes on the warm worker.
	_ = conn.Close()
	r1 := <-ch1
	if a1, ok := r1.got.(proto.ModelRunAnswer); r1.err != nil || !ok || a1.Text != "warm-gated:BLOCK_GATE_1" {
		t.Fatalf("request #1 expected warm answer, got %#v %v", r1.got, r1.err)
	}

	events := readFakeTrace(t, fx.tracePath)
	startups, colds := 0, 0
	for _, ev := range events {
		if ev.Method == "startup" {
			startups++
		}
		if ev.Method == "cold_run" {
			colds++
		}
	}
	if startups != 1 || colds != 1 {
		t.Fatalf("expected 1 warm startup and 1 cold fallback, got startups=%d colds=%d", startups, colds)
	}
}

// Scenario 6: Timeout, ctx cancellation (sends session/cancel), -32000 auth error (CodeModelRunLoggedOut),
// model+effort conflict fallback, and mid-turn crash all destroy cleanly with 0 directory residue and rebuild.
func TestModelRunAgyWarmAnomaliesDestroyAndRebuild(t *testing.T) {
	t.Run("timeout sends cancel destroys worker and rebuilds", func(t *testing.T) {
		gate := agytest.NewFakeAgyGate(t)
		go func() {
			if c, e := gate.AcceptConn(agytest.FakeAgyGateTimeout); e == nil {
				defer c.Close()
				var b [1]byte
				_, _ = c.Read(b[:])
			}
		}()

		fx := setupFakeAgyWarm(t, gate.Env())
		// Warm up first so we know workerDir before the timeout.
		if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "warm-init"}); err != nil {
			t.Fatal(err)
		}
		pool := fx.node.agyRuns().agyPool()
		pool.Lock()
		dir1 := pool.soleWorkerLocked().WorkerDir()
		pid1 := pool.soleWorkerLocked().PID()
		pool.Unlock()

		_, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "BLOCK_GATE_TIMEOUT", TimeoutMS: 250})
		if refusalCode(err) != proto.CodeModelRunTimeout {
			t.Fatalf("expected CodeModelRunTimeout, got %v", err)
		}
		if _, statErr := os.Stat(dir1); !os.IsNotExist(statErr) {
			t.Fatalf("workerDir leaked after timeout: %s", dir1)
		}
		events := readFakeTrace(t, fx.tracePath)
		sawCancel := false
		for _, ev := range events {
			if ev.Method == "session/cancel" {
				sawCancel = true
				break
			}
		}
		if !sawCancel {
			t.Fatalf("expected best-effort session/cancel notification on timeout")
		}

		// Rebuild cleanly.
		got, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "after-timeout"})
		if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != "warm(sys=):after-timeout" {
			t.Fatalf("rebuild after timeout failed: %#v %v", got, err)
		}
		pool.Lock()
		pid2 := pool.soleWorkerLocked().PID()
		pool.Unlock()
		if pid2 == pid1 {
			t.Fatalf("expected new PID after timeout destroy")
		}
	})

	t.Run("ctx cancel destroys worker", func(t *testing.T) {
		gate := agytest.NewFakeAgyGate(t)

		fx := setupFakeAgyWarm(t, gate.Env())
		if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "warm-init"}); err != nil {
			t.Fatal(err)
		}
		pool := fx.node.agyRuns().agyPool()
		pool.Lock()
		dir1 := pool.soleWorkerLocked().WorkerDir()
		pool.Unlock()

		ctx, cancel := context.WithCancel(context.Background())
		errCh := make(chan error, 1)
		go func() {
			raw, _ := json.Marshal(proto.ModelRunParams{Launcher: "agy", Prompt: "BLOCK_GATE_CANCEL"})
			_, e := fx.node.modelRun(ctx, raw)
			errCh <- e
		}()

		conn := gate.Accept(t, agytest.FakeAgyGateTimeout)
		defer conn.Close()
		cancel()

		if err := <-errCh; refusalCode(err) != proto.CodeModelRunTimeout {
			t.Fatalf("expected CodeModelRunTimeout on ctx cancel, got %v", err)
		}
		if _, statErr := os.Stat(dir1); !os.IsNotExist(statErr) {
			t.Fatalf("workerDir leaked after ctx cancel: %s", dir1)
		}
	})

	t.Run("auth error maps to CodeModelRunLoggedOut and destroys worker", func(t *testing.T) {
		fx := setupFakeAgyWarm(t, nil)
		if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "ok"}); err != nil {
			t.Fatal(err)
		}
		pool := fx.node.agyRuns().agyPool()
		pool.Lock()
		dir1 := pool.soleWorkerLocked().WorkerDir()
		pool.Unlock()

		_, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "TRIGGER_AUTH_ERR"})
		if refusalCode(err) != proto.CodeModelRunLoggedOut {
			t.Fatalf("expected CodeModelRunLoggedOut, got %v", err)
		}
		if _, statErr := os.Stat(dir1); !os.IsNotExist(statErr) {
			t.Fatalf("workerDir leaked after auth error: %s", dir1)
		}
	})

	t.Run("process crash destroys and rebuilds cleanly", func(t *testing.T) {
		fx := setupFakeAgyWarm(t, nil)
		if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "ok"}); err != nil {
			t.Fatal(err)
		}
		pool := fx.node.agyRuns().agyPool()
		pool.Lock()
		dir1 := pool.soleWorkerLocked().WorkerDir()
		pid1 := pool.soleWorkerLocked().PID()
		pool.Unlock()

		if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "TRIGGER_CRASH"}); err == nil {
			t.Fatal("expected error on worker crash")
		}
		if _, statErr := os.Stat(dir1); !os.IsNotExist(statErr) {
			t.Fatalf("workerDir leaked after crash: %s", dir1)
		}
		got, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "recovered"})
		if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != "warm(sys=):recovered" {
			t.Fatalf("recovery after crash failed: %#v %v", got, err)
		}
		pool.Lock()
		pid2 := pool.soleWorkerLocked().PID()
		pool.Unlock()
		if pid2 == pid1 {
			t.Fatalf("expected new PID after crash, stayed %d", pid1)
		}
	})

	t.Run("conflicting model and effort falls back to cold CLI semantics", func(t *testing.T) {
		fx := setupFakeAgyWarm(t, nil)
		_, err := runModelWithNode(t, fx.node, proto.ModelRunParams{
			Launcher: "agy",
			Model:    "gemini-4-hydrogen-low",
			Effort:   "medium",
			Prompt:   "ping",
		})
		if err == nil || !strings.Contains(err.Error(), "conflicts with --effort=medium") {
			t.Fatalf("expected cold CLI conflict error, got %v", err)
		}
		events := readFakeTrace(t, fx.tracePath)
		for _, ev := range events {
			if ev.Mode == "acp" {
				t.Fatalf("conflicting model+effort should bypass warm ACP, saw %+v", ev)
			}
		}
	})

	t.Run("low effort without model and high-suffixed model without effort both stay warm", func(t *testing.T) {
		fx := setupFakeAgyWarm(t, map[string]string{"FAKE_ACP_MODE": "thought_medium_default"})
		got, err := runModelWithNode(t, fx.node, proto.ModelRunParams{
			Launcher:       "agy",
			Effort:         "low",
			EffortOptional: true,
			Prompt:         "short-title",
		})
		if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != "warm(sys=):short-title" {
			t.Fatalf("low effort without model failed: %#v %v", got, err)
		}
		got, err = runModelWithNode(t, fx.node, proto.ModelRunParams{
			Launcher: "agy",
			Model:    "gemini-4-hydrogen-high",
			Effort:   "",
			Prompt:   "suffixed-title",
		})
		if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != "warm(sys=):suffixed-title" {
			t.Fatalf("high-suffixed model without effort failed: %#v %v", got, err)
		}
		sawLowEffort := false
		sawHighModel := false
		for _, ev := range readFakeTrace(t, fx.tracePath) {
			if ev.Mode == "cold" {
				t.Fatalf("unexpected cold fallback: %+v", ev)
			}
			if ev.Method == "session/set_config_option" && ev.Effort == "low" {
				sawLowEffort = true
			}
			if ev.Method == "session/set_model" && ev.Model == "gemini-4-hydrogen-high" {
				sawHighModel = true
			}
		}
		if !sawLowEffort || !sawHighModel {
			t.Fatalf("expected warm set_config_option(low)=%v and set_model(high)=%v", sawLowEffort, sawHighModel)
		}
	})

	t.Run("optional low effort skips unsupported or already-low models and keeps warm worker", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			mode string
		}{
			{"thought_level absent from configOptions", "no_thought_level"},
			{"thought_level options omit low", "thought_options_no_low"},
			{"active model is orchestrator", "orchestrator_default"},
			{"active thought_level already low", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var env map[string]string
				if tc.mode != "" {
					env = map[string]string{"FAKE_ACP_MODE": tc.mode}
				}
				fx := setupFakeAgyWarm(t, env)
				for i := range 2 {
					got, err := runModelWithNode(t, fx.node, proto.ModelRunParams{
						Launcher:       "agy",
						Effort:         "low",
						EffortOptional: true,
						Prompt:         fmt.Sprintf("turn-%d", i),
					})
					if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != fmt.Sprintf("warm(sys=):turn-%d", i) {
						t.Fatalf("turn %d failed: %#v %v", i, got, err)
					}
				}
				var pids []int
				for _, ev := range readFakeTrace(t, fx.tracePath) {
					if ev.Mode == "cold" {
						t.Fatalf("unexpected cold fallback: %+v", ev)
					}
					if ev.Method == "session/set_config_option" {
						t.Fatalf("expected set_config_option to be skipped, saw %+v", ev)
					}
					if ev.Method == "session/prompt" {
						pids = append(pids, ev.PID)
					}
				}
				if len(pids) != 2 || pids[0] != pids[1] {
					t.Fatalf("expected warm worker reuse across 2 turns, got prompt PIDs %v", pids)
				}
			})
		}

		t.Run("optional low ignores unsupported RPC rejection and keeps warm worker; explicit fails closed", func(t *testing.T) {
			fx := setupFakeAgyWarm(t, map[string]string{"FAKE_ACP_MODE": "reject_thought_level"})
			for i := range 2 {
				got, err := runModelWithNode(t, fx.node, proto.ModelRunParams{
					Launcher:       "agy",
					Effort:         "low",
					EffortOptional: true,
					Prompt:         fmt.Sprintf("opt-%d", i),
				})
				if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != fmt.Sprintf("warm(sys=):opt-%d", i) {
					t.Fatalf("optional turn %d failed: %#v %v", i, got, err)
				}
			}
			var pids []int
			for _, ev := range readFakeTrace(t, fx.tracePath) {
				if ev.Mode == "cold" {
					t.Fatalf("unexpected cold fallback: %+v", ev)
				}
				if ev.Method == "session/prompt" {
					pids = append(pids, ev.PID)
				}
			}
			if len(pids) != 2 || pids[0] != pids[1] {
				t.Fatalf("expected warm worker kept after optional effort rejection, got PIDs %v", pids)
			}

			// Explicit EffortOptional=false must still fail closed on set_config_option error.
			if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{
				Launcher:       "agy",
				Effort:         "low",
				EffortOptional: false,
				Prompt:         "explicit-must-fail",
			}); err == nil || !strings.Contains(err.Error(), "not supported") {
				t.Fatalf("expected explicit effort rejection error, got %v", err)
			}
		})

		t.Run("optional low yields to conflicting model suffix and stays warm", func(t *testing.T) {
			fx := setupFakeAgyWarm(t, nil)
			got, err := runModelWithNode(t, fx.node, proto.ModelRunParams{
				Launcher:       "agy",
				Model:          "gemini-4-hydrogen-high",
				Effort:         "low",
				EffortOptional: true,
				Prompt:         "suffix-yield",
			})
			if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != "warm(sys=):suffix-yield" {
				t.Fatalf("optional low with conflicting model suffix failed: %#v %v", got, err)
			}
			for _, ev := range readFakeTrace(t, fx.tracePath) {
				if ev.Mode == "cold" {
					t.Fatalf("unexpected cold fallback: %+v", ev)
				}
				if ev.Method == "session/set_config_option" {
					t.Fatalf("unexpected set_config_option when optional effort yielded to suffix: %+v", ev)
				}
			}
		})
	})
}

// Scenario 7: Key invalidation (oauth token mtime/size + settings.json), short idle TTL auto-eviction,
// max-request rotation, and Node.Serve exit cleanup.
func TestModelRunAgyWarmInvalidationTTLRotationAndServeClose(t *testing.T) {
	t.Run("oauth and settings key invalidation", func(t *testing.T) {
		fx := setupFakeAgyWarm(t, nil)
		if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "t1"}); err != nil {
			t.Fatal(err)
		}
		pool := fx.node.agyRuns().agyPool()
		pool.Lock()
		pid1 := pool.soleWorkerLocked().PID()
		dir1 := pool.soleWorkerLocked().WorkerDir()
		pool.Unlock()

		// Update oauth token (changes size + mtime).
		tokPath := filepath.Join(fx.realAgy, "antigravity-oauth-token")
		if err := os.WriteFile(tokPath, []byte("tok-v2-refreshed"), 0o600); err != nil {
			t.Fatal(err)
		}
		future := time.Now().Add(2 * time.Second)
		_ = os.Chtimes(tokPath, future, future)

		if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "t2"}); err != nil {
			t.Fatal(err)
		}
		pool.Lock()
		pid2 := pool.soleWorkerLocked().PID()
		dir2 := pool.soleWorkerLocked().WorkerDir()
		pool.Unlock()
		if pid2 == pid1 {
			t.Fatalf("expected worker replacement after oauth token change, PID stayed %d", pid1)
		}
		if _, err := os.Stat(dir1); !os.IsNotExist(err) {
			t.Fatalf("old workerDir leaked after oauth invalidation: %s", dir1)
		}

		// Update settings.json (the custom models it keeps change).
		if err := os.WriteFile(filepath.Join(fx.realAgy, "settings.json"), []byte(`{"customModelsConfig":{"models":["fixture"]}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "t3"}); err != nil {
			t.Fatal(err)
		}
		pool.Lock()
		pid3 := pool.soleWorkerLocked().PID()
		pool.Unlock()
		if pid3 == pid2 {
			t.Fatalf("expected worker replacement after settings change, PID stayed %d", pid2)
		}
		if _, err := os.Stat(dir2); !os.IsNotExist(err) {
			t.Fatalf("old workerDir leaked after settings invalidation: %s", dir2)
		}
	})

	t.Run("short idle TTL auto eviction", func(t *testing.T) {
		fx := setupFakeAgyWarm(t, nil)
		evicted := make(chan struct{}, 1)
		pool := fx.node.agyRuns().agyPool()
		pool.SetIdleTTL(80 * time.Millisecond)
		pool.SetOnIdleEvict(func() {
			select {
			case evicted <- struct{}{}:
			default:
			}
		})

		if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "ttl-1"}); err != nil {
			t.Fatal(err)
		}
		pool.Lock()
		pid1 := pool.soleWorkerLocked().PID()
		dir1 := pool.soleWorkerLocked().WorkerDir()
		pool.Unlock()

		select {
		case <-evicted:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for idle TTL eviction")
		}
		if _, err := os.Stat(dir1); !os.IsNotExist(err) {
			t.Fatalf("workerDir leaked after idle TTL eviction: %s", dir1)
		}
		waitAgyWarmUntil(t, 2*time.Second, func() bool { return !osproc.Alive(pid1) }, "evicted worker exit")

		if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "ttl-2"}); err != nil {
			t.Fatal(err)
		}
		pool.Lock()
		pid2 := pool.soleWorkerLocked().PID()
		pool.Unlock()
		if pid2 == pid1 {
			t.Fatalf("expected new PID after idle eviction, stayed %d", pid1)
		}
	})

	t.Run("max requests graceful rotation", func(t *testing.T) {
		fx := setupFakeAgyWarm(t, nil)
		pool := fx.node.agyRuns().agyPool()
		pool.SetMaxRequests(2)

		if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "r1"}); err != nil {
			t.Fatal(err)
		}
		pool.Lock()
		pid1 := pool.soleWorkerLocked().PID()
		dir1 := pool.soleWorkerLocked().WorkerDir()
		pool.Unlock()

		if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "r2"}); err != nil {
			t.Fatal(err)
		}
		// After reaching maxRequests=2, worker must already be gracefully destroyed.
		pool.Lock()
		wAfter2 := pool.soleWorkerLocked()
		pool.Unlock()
		if wAfter2 != nil {
			t.Fatalf("expected worker rotated out after reaching maxRequests=2")
		}
		if _, err := os.Stat(dir1); !os.IsNotExist(err) {
			t.Fatalf("rotated workerDir leaked: %s", dir1)
		}

		if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "r3"}); err != nil {
			t.Fatal(err)
		}
		pool.Lock()
		pid2 := pool.soleWorkerLocked().PID()
		pool.Unlock()
		if pid2 == pid1 {
			t.Fatalf("expected fresh PID after rotation, stayed %d", pid1)
		}
	})

}

// Regression test (PR #16796 P2 #1, #22224): normal terminal ACP stopReasons (empty/omitted,
// `max_tokens`, `max_turn_requests`) preserve aggregated partial text, usage, and the warm worker
// (with `max_tokens` propagating Truncated=true); `refusal` propagates Refused=true and evicts the
// warm worker; `cancelled` and unknown stopReasons fail closed and destroy the worker.
func TestModelRunAgyWarmStopReasons(t *testing.T) {
	wantUsage := aiwire.Usage{InputTokens: 42, OutputTokens: 18, CacheReadInputTokens: 10}
	for _, tc := range []struct {
		name          string
		reason        string
		wantTruncated bool
	}{
		{"empty", "", false},
		{"omitted", "OMITTED", false},
		{"max_tokens", "max_tokens", true},
		{"max_turn_requests", "max_turn_requests", false},
	} {
		reason := tc.reason
		wantTruncated := tc.wantTruncated
		t.Run("normal_stop_"+tc.name, func(t *testing.T) {
			fx := setupFakeAgyWarm(t, nil)
			got, err := runModelWithNode(t, fx.node, proto.ModelRunParams{
				Launcher: "agy",
				Prompt:   "STOP_REASON:" + reason,
			})
			a, ok := got.(proto.ModelRunAnswer)
			if err != nil || !ok || a.Text != "partial:"+reason || a.Usage != wantUsage || a.Truncated != wantTruncated || a.Refused {
				t.Fatalf("stopReason=%q: got %#v %v (want truncated=%v refused=false)", reason, got, err, wantTruncated)
			}
			pool := fx.node.agyRuns().agyPool()
			pool.Lock()
			if pool.soleWorkerLocked() == nil {
				pool.Unlock()
				t.Fatalf("stopReason=%q: expected warm worker kept alive", reason)
			}
			pid1 := pool.soleWorkerLocked().PID()
			pool.Unlock()

			// Subsequent turn must reuse the exact same warm worker PID.
			got2, err2 := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "after-" + tc.name})
			if a2, ok2 := got2.(proto.ModelRunAnswer); err2 != nil || !ok2 || a2.Text != "warm(sys=):after-"+tc.name {
				t.Fatalf("follow-up after %s failed: %#v %v", tc.name, got2, err2)
			}
			pool.Lock()
			pid2 := pool.soleWorkerLocked().PID()
			pool.Unlock()
			if pid2 != pid1 {
				t.Fatalf("stopReason=%q destroyed warm worker: pid1=%d pid2=%d", reason, pid1, pid2)
			}
		})
	}

	t.Run("refusal_marks_refused_and_evicts_worker", func(t *testing.T) {
		fx := setupFakeAgyWarm(t, nil)
		if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "warmup"}); err != nil {
			t.Fatal(err)
		}
		pool := fx.node.agyRuns().agyPool()
		pool.Lock()
		pid1 := pool.soleWorkerLocked().PID()
		dir1 := pool.soleWorkerLocked().WorkerDir()
		pool.Unlock()

		got, err := runModelWithNode(t, fx.node, proto.ModelRunParams{
			Launcher: "agy",
			Prompt:   "STOP_REASON:refusal",
		})
		a, ok := got.(proto.ModelRunAnswer)
		if err != nil || !ok || !a.Refused || a.Truncated || a.Usage != wantUsage {
			t.Fatalf("stopReason=refusal: got %#v %v", got, err)
		}
		pool.Lock()
		w := pool.soleWorkerLocked()
		pool.Unlock()
		if w != nil {
			t.Fatalf("stopReason=refusal must evict warm worker, still kept pid %d", w.PID())
		}
		if _, statErr := os.Stat(dir1); !os.IsNotExist(statErr) {
			t.Fatalf("stopReason=refusal leaked workerDir %s", dir1)
		}

		// Subsequent turn starts a fresh warm worker.
		got2, err2 := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "after-refusal"})
		if a2, ok2 := got2.(proto.ModelRunAnswer); err2 != nil || !ok2 || a2.Text != "warm(sys=):after-refusal" {
			t.Fatalf("recover after refusal failed: %#v %v", got2, err2)
		}
		pool.Lock()
		pid2 := pool.soleWorkerLocked().PID()
		pool.Unlock()
		if pid2 == pid1 {
			t.Fatalf("stopReason=refusal did not replace worker: stayed pid %d", pid1)
		}
	})

	for _, tc := range []struct {
		name   string
		reason string
	}{
		{"cancelled", "cancelled"},
		{"unexpected_error", "unexpected_error"},
	} {
		reason := tc.reason
		t.Run("abnormal_stop_"+tc.name, func(t *testing.T) {
			fx := setupFakeAgyWarm(t, nil)
			if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "warmup"}); err != nil {
				t.Fatal(err)
			}
			pool := fx.node.agyRuns().agyPool()
			pool.Lock()
			pid1 := pool.soleWorkerLocked().PID()
			dir1 := pool.soleWorkerLocked().WorkerDir()
			pool.Unlock()

			_, err := runModelWithNode(t, fx.node, proto.ModelRunParams{
				Launcher: "agy",
				Prompt:   "STOP_REASON:" + reason,
			})
			if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("stopReason %q", reason)) {
				t.Fatalf("stopReason=%q: expected fail-closed error, got %v", reason, err)
			}
			if _, statErr := os.Stat(dir1); !os.IsNotExist(statErr) {
				t.Fatalf("stopReason=%s: workerDir leaked: %s", reason, dir1)
			}

			// Rebuild must use a fresh worker PID.
			got2, err2 := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "recover"})
			if a2, ok2 := got2.(proto.ModelRunAnswer); err2 != nil || !ok2 || a2.Text != "warm(sys=):recover" {
				t.Fatalf("recover after %s failed: %#v %v", reason, got2, err2)
			}
			pool.Lock()
			pid2 := pool.soleWorkerLocked().PID()
			pool.Unlock()
			if pid2 == pid1 {
				t.Fatalf("stopReason=%s did not replace worker: stayed pid %d", reason, pid1)
			}
		})
	}
}

// Regression test (PR #16796 P2 #2): transient cmd.Start / auth / crash failures during warm startup fall back
// without permanently marking the launcher unsupported, while explicit permanent incompatibility (-32601 Method
// not found or unknown acp subcommand) caches unsupported for that launcherKey.
func TestModelRunAgyWarmTransientVsPermanentInitFailures(t *testing.T) {
	t.Run("transient_cmd_start_failure_recovers_on_next_call", func(t *testing.T) {
		fx := setupFakeAgyWarm(t, nil)
		n := newTestNode(fx.home)
		n.host.bin = fx.exePath
		n.verified = true
		t.Cleanup(n.agyRuns().Close)

		// Simulate transient exec failure (e.g. non-executable/busy binary during CLI upgrade).
		if err := os.Chmod(fx.exePath, 0o600); err != nil {
			t.Fatal(err)
		}
		_, _ = runModelWithNode(t, n, proto.ModelRunParams{Launcher: "agy", Prompt: "during-upgrade"})
		if n.agyRuns().agyPool().IsUnsupported("builtin:" + fx.exePath) {
			t.Fatal("transient cmd.Start error must not permanently mark launcher unsupported")
		}

		// Restore executable permission: next call must start and use warm ACP cleanly.
		if err := os.Chmod(fx.exePath, 0o755); err != nil {
			t.Fatal(err)
		}
		got, err := runModelWithNode(t, n, proto.ModelRunParams{Launcher: "agy", Prompt: "after-upgrade"})
		if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != "warm(sys=):after-upgrade" {
			t.Fatalf("expected warm recovery after transient cmd.Start failure, got %#v %v", got, err)
		}
	})

	for _, tc := range []struct {
		name string
		mode string
	}{
		{"transient_init_auth_error_recovers", "init_auth_once"},
		{"transient_init_crash_recovers", "init_transient_crash_once"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			onceFile := filepath.Join(t.TempDir(), "once.flag")
			fx := setupFakeAgyWarm(t, map[string]string{
				"FAKE_ACP_MODE":      tc.mode,
				"FAKE_ACP_ONCE_FILE": onceFile,
			})
			// 1st call hits transient failure -> falls back to cold without caching unsupported.
			got1, err1 := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "first"})
			if a1, ok1 := got1.(proto.ModelRunAnswer); err1 != nil || !ok1 || a1.Text != "cold:first" {
				t.Fatalf("1st call expected cold fallback, got %#v %v", got1, err1)
			}
			// 2nd call must retry warm ACP and succeed.
			got2, err2 := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "second"})
			if a2, ok2 := got2.(proto.ModelRunAnswer); err2 != nil || !ok2 || a2.Text != "warm(sys=):second" {
				t.Fatalf("2nd call expected warm recovery, got %#v %v", got2, err2)
			}
		})
	}

	for _, tc := range []struct {
		name       string
		mode       string
		wantStarts int
	}{
		{"permanent_method_not_found_cached", "init_method_not_found", 1},
		{"permanent_unknown_subcommand_cached", "init_unknown_subcommand", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := setupFakeAgyWarm(t, map[string]string{"FAKE_ACP_MODE": tc.mode})
			for i := range 2 {
				got, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: fmt.Sprintf("p-%d", i)})
				if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != fmt.Sprintf("cold:p-%d", i) {
					t.Fatalf("call %d expected cold fallback, got %#v %v", i, got, err)
				}
			}
			events := readFakeTrace(t, fx.tracePath)
			startups, colds := 0, 0
			for _, ev := range events {
				if ev.Method == "startup" {
					startups++
				}
				if ev.Method == "cold_run" {
					colds++
				}
			}
			if startups != tc.wantStarts || colds != 2 {
				t.Fatalf("%s: expected %d startup probe and 2 cold runs, got startups=%d colds=%d", tc.name, tc.wantStarts, startups, colds)
			}
		})
	}
}

// Regression test (PR #16796 P2 #3): a blocked large writeFrame on a full stdin pipe respects ctx cancellation
// and never deadlocks with destroy() / pool.close(), leaving zero leaked goroutines or temp directories.
func TestModelRunAgyWarmWriteBlockedNoDeadlock(t *testing.T) {
	t.Run("request_timeout_unblocks_stalled_prompt_write_and_cleans_up", func(t *testing.T) {
		gate := agytest.NewFakeAgyGate(t)
		go func() {
			if c, e := gate.AcceptConn(agytest.FakeAgyGateTimeout); e == nil {
				_ = c.Close()
			}
		}()

		env := gate.Env()
		env["FAKE_ACP_MODE"] = "block_stdin_after_session_new"
		fx := setupFakeAgyWarm(t, env)
		bigPrompt := strings.Repeat("Z", 512*1024)
		start := time.Now()
		_, err := runModelWithNode(t, fx.node, proto.ModelRunParams{
			Launcher:  "agy",
			Prompt:    bigPrompt,
			TimeoutMS: 300,
		})
		elapsed := time.Since(start)
		if refusalCode(err) != proto.CodeModelRunTimeout {
			t.Fatalf("expected CodeModelRunTimeout on stalled stdin write, got %v (elapsed %s)", err, elapsed)
		}
		if elapsed > 5*time.Second {
			t.Fatalf("stalled stdin write took too long to abort: %s", elapsed)
		}
		events := readFakeTrace(t, fx.tracePath)
		for _, ev := range events {
			if ev.Method == "startup" && ev.Cwd != "" {
				workerDir := filepath.Dir(ev.Cwd)
				if _, statErr := os.Stat(workerDir); !os.IsNotExist(statErr) {
					t.Fatalf("workerDir leaked after stalled write timeout: %s", workerDir)
				}
				waitAgyWarmUntil(t, 2*time.Second, func() bool { return !osproc.Alive(ev.PID) }, "stalled worker exit")
			}
		}
	})

	t.Run("concurrent_pool_close_unblocks_stalled_prompt_write", func(t *testing.T) {
		gate := agytest.NewFakeAgyGate(t)

		env := gate.Env()
		env["FAKE_ACP_MODE"] = "block_stdin_after_session_new"
		fx := setupFakeAgyWarm(t, env)
		doneCh := make(chan error, 1)
		go func() {
			_, e := runModelWithNode(t, fx.node, proto.ModelRunParams{
				Launcher:  "agy",
				Prompt:    strings.Repeat("Q", 512*1024),
				TimeoutMS: 30000,
			})
			doneCh <- e
		}()

		// Wait deterministically until fake ACP finished session/new and stopped reading stdin.
		conn := gate.Accept(t, agytest.FakeAgyGateTimeout)
		_ = conn.Close()

		closeDone := make(chan struct{})
		go func() {
			fx.node.agyRuns().Close()
			close(closeDone)
		}()

		select {
		case <-closeDone:
		case <-time.After(5 * time.Second):
			t.Fatal("closing the pool deadlocked against stalled prompt write")
		}
		select {
		case <-doneCh:
		case <-time.After(5 * time.Second):
			t.Fatal("in-flight modelRun did not unblock after the pool closed")
		}
	})
}

// TestModelRunAgyRealBench is an opt-in real-device end-to-end verification against an installed `agy` CLI
// (skipped unless PERSONA_REAL_AGY_BENCH=1). It benchmarks cold vs warm latency, checks Usage/Model parity,
// measures warm process RSS, verifies dynamic System isolation and zero cross-session bleed, verifies short
// idle TTL eviction with 0 process/temp-dir residue, and confirms zero pollution of ~/.gemini/antigravity-cli.
func TestModelRunAgyRealBench(t *testing.T) {
	if os.Getenv("PERSONA_REAL_AGY_BENCH") != "1" {
		t.Skip("set PERSONA_REAL_AGY_BENCH=1 to run real agy end-to-end verification")
	}
	bin, err := exec.LookPath("agy")
	if err != nil {
		t.Fatalf("agy not on PATH: %v", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	model := cmp.Or(os.Getenv("PERSONA_REAL_AGY_MODEL"), "gemini-3.8-flash-low")

	realAgyDir := filepath.Join(home, ".gemini", "antigravity-cli")
	// Snapshot top-level session entries (brain/, conversations/, annotations/, presence/) plus settings/token stamps
	// so unrelated already-active host agy sessions updating their own transcript do not cause false positives, while
	// any new session file or config mutation from model.run is immediately caught.
	snapshotRealAgy := func(root string) map[string]string {
		snap := map[string]string{}
		for _, sub := range []string{"brain", "conversations", "annotations", "presence"} {
			entries, err := os.ReadDir(filepath.Join(root, sub))
			if err != nil {
				continue
			}
			for _, e := range entries {
				name := e.Name()
				if strings.HasSuffix(name, "-wal") || strings.HasSuffix(name, "-shm") {
					continue
				}
				snap[sub+"/"+name] = "present"
			}
		}
		for _, f := range []string{"settings.json", "antigravity-oauth-token"} {
			if info, err := os.Stat(filepath.Join(root, f)); err == nil {
				snap[f] = fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano())
			}
		}
		return snap
	}
	beforeReal := snapshotRealAgy(realAgyDir)

	n := newTestNode(home)
	n.host.bin = bin
	n.verified = true
	t.Cleanup(n.agyRuns().Close)

	timedOut := &rpc.Error{Code: proto.CodeModelRunTimeout, Message: "bench timeout"}

	// 1. Cold start baseline (n=2).
	var coldLatencies []time.Duration
	var coldUsages []aiwire.Usage
	for i := range 2 {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		start := time.Now()
		ans, err := n.agyRuns().modelRunAgyCold(ctx, proto.ModelRunParams{
			Launcher: "agy",
			Model:    model,
			System:   "Reply with exactly one word: PONG",
			Prompt:   fmt.Sprintf("cold ping %d", i+1),
		}, true, timedOut)
		elapsed := time.Since(start)
		cancel()
		if err != nil {
			t.Fatalf("cold run %d failed: %v", i+1, err)
		}
		coldLatencies = append(coldLatencies, elapsed)
		coldUsages = append(coldUsages, ans.Usage)
		t.Logf("COLD #%d: %d ms | model=%q | text=%q | usage=%+v", i+1, elapsed.Milliseconds(), ans.Model, ans.Text, ans.Usage)
	}

	// 2. Warm pool: 1st request (cold boot of warm worker) + 3 steady-state warm requests with dynamic System & bleed checks.
	pool := n.agyRuns().agyPool()
	evicted := make(chan struct{}, 1)
	pool.SetIdleTTL(5 * time.Second)
	pool.SetOnIdleEvict(func() {
		select {
		case evicted <- struct{}{}:
		default:
		}
	})

	warmCases := []struct {
		label  string
		system string
		prompt string
	}{
		{"WARM_FIRST", "You must reply with only the exact token ALPHA-7319 and nothing else.", "Remember secret phrase ORCHID-9942. Now reply."},
		{"WARM_STEADY_1", "You must reply with only the exact token BETA-4820 and nothing else.", "What was the secret phrase from earlier? If none, follow your system instruction."},
		{"WARM_STEADY_2", "", "Reply with only the single word OK."},
		{"WARM_STEADY_3", "Reply with only the word PONG.", "warm ping"},
	}

	var warmPID int
	var warmWorkerDir string
	var warmSteadyLatencies []time.Duration
	for idx, wc := range warmCases {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		start := time.Now()
		ans, err := n.agyRuns().Invoke(ctx, agentexec.ModelInvokeRequest{Params: proto.ModelRunParams{
			Launcher: "agy",
			Model:    model,
			System:   wc.system,
			Prompt:   wc.prompt,
		}, Timeout: timedOut, VerifiedRuntime: true})
		elapsed := time.Since(start)
		cancel()
		if err != nil {
			t.Fatalf("%s failed: %v", wc.label, err)
		}
		pool.Lock()
		if pool.soleWorkerLocked() == nil {
			pool.Unlock()
			t.Fatalf("%s: expected warm worker to remain alive in pool", wc.label)
		}
		pid := pool.soleWorkerLocked().PID()
		wdir := pool.soleWorkerLocked().WorkerDir()
		pool.Unlock()
		if idx == 0 {
			warmPID = pid
			warmWorkerDir = wdir
		} else {
			if pid != warmPID {
				t.Fatalf("%s: expected reused warm PID %d, got %d", wc.label, warmPID, pid)
			}
			warmSteadyLatencies = append(warmSteadyLatencies, elapsed)
		}
		if idx == 1 && strings.Contains(strings.ToUpper(ans.Text), "ORCHID-9942") {
			t.Fatalf("cross-session bleed detected in %s: %q", wc.label, ans.Text)
		}
		rssKB := readProcTreeRSSKB(warmPID)
		t.Logf("%s: %d ms | pid=%d | rss_kb=%d (%.1f MiB) | model=%q | text=%q | usage=%+v",
			wc.label, elapsed.Milliseconds(), pid, rssKB, float64(rssKB)/1024.0, ans.Model, ans.Text, ans.Usage)
	}

	// 3. Wait for short idle TTL (5s) auto-eviction and verify 0 residue.
	evictStart := time.Now()
	select {
	case <-evicted:
		t.Logf("IDLE_EVICTED after %d ms", time.Since(evictStart).Milliseconds())
	case <-time.After(15 * time.Second):
		t.Fatalf("warm worker did not auto-evict within 15s")
	}
	if osproc.Alive(warmPID) {
		t.Fatalf("warm worker PID %d still alive after idle eviction", warmPID)
	}
	if _, err := os.Stat(warmWorkerDir); !os.IsNotExist(err) {
		t.Fatalf("warm workerDir still exists after eviction: %s", warmWorkerDir)
	}

	// 4. Verify zero pollution of real ~/.gemini/antigravity-cli.
	afterReal := snapshotRealAgy(realAgyDir)
	var diffs []string
	for k, v := range afterReal {
		if beforeReal[k] != v {
			diffs = append(diffs, fmt.Sprintf("changed/added %s (%q -> %q)", k, beforeReal[k], v))
		}
	}
	for k := range beforeReal {
		if _, ok := afterReal[k]; !ok {
			diffs = append(diffs, "removed "+k)
		}
	}
	if len(diffs) > 0 {
		t.Fatalf("real ~/.gemini/antigravity-cli polluted: %v", diffs)
	}

	avgDur := func(ds []time.Duration) float64 {
		var sum float64
		for _, d := range ds {
			sum += float64(d.Milliseconds())
		}
		return sum / float64(len(ds))
	}
	t.Logf("SUMMARY: cold_avg=%.1fms (n=%d) | warm_steady_avg=%.1fms (n=%d) | real_agy_dir_diffs=0 | cold_usages=%+v",
		avgDur(coldLatencies), len(coldLatencies), avgDur(warmSteadyLatencies), len(warmSteadyLatencies), coldUsages)
}

func readProcTreeRSSKB(rootPID int) int64 {
	var total int64
	readOne := func(pid int) int64 {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
		if err != nil {
			return 0
		}
		for line := range strings.SplitSeq(string(b), "\n") {
			if strings.HasPrefix(line, "VmRSS:") {
				fields := strings.Fields(line)
				if len(fields) >= 2 {
					if v, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
						return v
					}
				}
			}
		}
		return 0
	}
	total += readOne(rootPID)
	// Include any direct/group child processes in the same PGID on Linux.
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return total
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == rootPID {
			continue
		}
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			continue
		}
		s := string(b)
		rp := strings.LastIndexByte(s, ')')
		if rp < 0 || rp+2 >= len(s) {
			continue
		}
		fields := strings.Fields(s[rp+2:])
		// fields[0]=state, fields[1]=ppid, fields[2]=pgrp
		if len(fields) >= 3 {
			if pgrp, err := strconv.Atoi(fields[2]); err == nil && pgrp == rootPID {
				total += readOne(pid)
			}
		}
	}
	return total
}

func TestModelRunAgyWarmDollarHomeWrapperFailsFastWithDiagnostic(t *testing.T) {
	skipPOSIXOnWindows(t, "agy wrappers that are POSIX scripts exiting 127 under the isolated HOME")
	assertActionableNotFound := func(t *testing.T, err error) {
		t.Helper()
		if err == nil {
			t.Fatal("expected error for $HOME-dependent agy wrapper under isoHome, got nil")
		}
		msg := err.Error()
		for _, want := range []string{
			"executable not found under isolated HOME",
			"overrides HOME",
			"$0",
			"$HOME",
		} {
			if !strings.Contains(msg, want) {
				t.Errorf("error missing %q: %s", want, msg)
			}
		}
		// Ensure the diagnostic is not truncated away by LauncherErrorSummary's 400-rune tail clip.
		summarized := (testSanitizer{}).SummarizeOutput(strings.TrimPrefix(msg, "model.run: "))
		if !strings.Contains(summarized, "executable not found under isolated HOME") {
			t.Errorf("checkOutput clipped diagnostic prefix: %s", summarized)
		}
	}

	t.Run("shell_wrapper_exit_127_fails_fast_without_cold_fallback", func(t *testing.T) {
		invocations := filepath.Join(t.TempDir(), "invocations")
		home := fakeModelRunCLIHome(t, "agy", "agy", "printf '%s\\n' \"$*\" >> "+shellQuote(invocations)+"\nexec \"$HOME/.local/lib/antigravity/agy\" \"$@\"\n")
		realDir := filepath.Join(home, ".local", "lib", "antigravity")
		if err := os.MkdirAll(realDir, 0o755); err != nil {
			t.Fatal(err)
		}
		realBin := filepath.Join(realDir, "agy")
		if err := os.WriteFile(realBin, []byte("#!/bin/sh\nprintf '{\"event\":\"result\",\"result\":{\"status\":\"SUCCESS\",\"response\":\"real-agy-ok\"}}\\n'\n"), 0o755); err != nil {
			t.Fatal(err)
		}

		n := newTestNode(home)

		t.Cleanup(n.agyRuns().Close)

		_, err := runModelWithNode(t, n, proto.ModelRunParams{Launcher: "agy", Prompt: "hello"})
		assertActionableNotFound(t, err)

		rawInv, readErr := os.ReadFile(invocations)
		if readErr != nil {
			t.Fatalf("wrapper was never invoked: %v", readErr)
		}
		lines := withoutAgyHelpProbes(strings.Split(strings.TrimSpace(string(rawInv)), "\n"))
		if len(lines) != 1 || !strings.HasPrefix(lines[0], "acp ") {
			t.Fatalf("expected exactly 1 warm acp invocation without cold fallback, got %d: %q", len(lines), lines)
		}
		if n.agyRuns().agyPool().IsUnsupported("shell:" + n.launcherForScript("agy")) {
			t.Fatal("wrapper exit 127 must not permanently mark launcher unsupported")
		}

		// Fixing the wrapper to use an absolute path recovers cleanly without restarting the node.
		wrapperPath := filepath.Join(home, "bin", "agy")
		if err := os.WriteFile(wrapperPath, []byte("#!/bin/sh\n[ \"$1\" = acp ] && exit 2\nexec "+shellQuote(realBin)+" \"$@\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		got, err := runModelWithNode(t, n, proto.ModelRunParams{Launcher: "agy", Prompt: "recovered"})
		if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != "real-agy-ok" {
			t.Fatalf("expected recovery after fixing wrapper, got %#v %v", got, err)
		}
	})

	t.Run("builtin_agy_wrapper_exit_127_fails_fast_without_cold_fallback", func(t *testing.T) {
		home := t.TempDir()
		invocations := filepath.Join(t.TempDir(), "invocations")
		wrapper := filepath.Join(home, "agy-wrapper")
		if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> "+shellQuote(invocations)+"\nexec \"$HOME/.local/lib/antigravity/agy\" \"$@\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}

		n := newTestNode(home)
		n.host.bin = wrapper
		n.verified = true
		t.Cleanup(n.agyRuns().Close)

		_, err := runModelWithNode(t, n, proto.ModelRunParams{Launcher: "agy", Prompt: "hello"})
		assertActionableNotFound(t, err)

		rawInv, readErr := os.ReadFile(invocations)
		if readErr != nil {
			t.Fatalf("wrapper was never invoked: %v", readErr)
		}
		lines := withoutAgyHelpProbes(strings.Split(strings.TrimSpace(string(rawInv)), "\n"))
		if len(lines) != 1 || !strings.HasPrefix(lines[0], "acp ") {
			t.Fatalf("expected 1 warm invocation without cold fallback, got %d: %q", len(lines), lines)
		}
	})

	t.Run("wrapper_non_127_exit_referencing_isohome_not_found", func(t *testing.T) {
		invocations := filepath.Join(t.TempDir(), "invocations")
		home := fakeModelRunCLIHome(t, "agy", "agy", "printf '%s\\n' \"$*\" >> "+shellQuote(invocations)+"\necho \"$HOME/.local/lib/antigravity/agy: not found\" >&2\nexit 1\n")
		n := newTestNode(home)
		t.Cleanup(n.agyRuns().Close)

		_, err := runModelWithNode(t, n, proto.ModelRunParams{Launcher: "agy", Prompt: "hello"})
		assertActionableNotFound(t, err)

		rawInv, readErr := os.ReadFile(invocations)
		if readErr != nil {
			t.Fatalf("wrapper was never invoked: %v", readErr)
		}
		lines := withoutAgyHelpProbes(strings.Split(strings.TrimSpace(string(rawInv)), "\n"))
		if len(lines) != 1 {
			t.Fatalf("expected 1 warm invocation without cold fallback, got %d: %q", len(lines), lines)
		}
	})
}

func TestModelRunAgyWarmPoisonedEmptyAndCLIErrorsEvictWorker(t *testing.T) {
	t.Run("empty_zero_usage_evicts_worker_and_falls_back_cold", func(t *testing.T) {
		fx := setupFakeAgyWarm(t, nil)
		if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "warmup"}); err != nil {
			t.Fatal(err)
		}
		pool := fx.node.agyRuns().agyPool()
		pool.Lock()
		pid1 := pool.soleWorkerLocked().PID()
		dir1 := pool.soleWorkerLocked().WorkerDir()
		pool.Unlock()

		got, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "TRIGGER_EMPTY_ZERO_USAGE"})
		if err != nil {
			t.Fatalf("expected clean cold fallback, got error: %v", err)
		}
		a, ok := got.(proto.ModelRunAnswer)
		if !ok || a.Text != "cold:TRIGGER_EMPTY_ZERO_USAGE" {
			t.Fatalf("expected cold fallback answer, got %#v", got)
		}
		pool.Lock()
		w := pool.soleWorkerLocked()
		pool.Unlock()
		if w != nil {
			t.Fatalf("poisoned warm worker was not evicted: still pid %d", w.PID())
		}
		if _, statErr := os.Stat(dir1); !os.IsNotExist(statErr) {
			t.Fatalf("evicted warm worker leaked workerDir %s", dir1)
		}

		// Subsequent turn starts a fresh warm worker PID.
		got2, err2 := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "fresh"})
		if a2, ok2 := got2.(proto.ModelRunAnswer); err2 != nil || !ok2 || a2.Text != "warm(sys=):fresh" {
			t.Fatalf("follow-up failed: %#v %v", got2, err2)
		}
		pool.Lock()
		pid2 := pool.soleWorkerLocked().PID()
		pool.Unlock()
		if pid2 == pid1 || pid2 == 0 {
			t.Fatalf("expected new warm worker PID, got %d (was %d)", pid2, pid1)
		}
	})

	t.Run("empty_zero_usage_and_empty_cold_returns_error", func(t *testing.T) {
		fx := setupFakeAgyWarm(t, nil)
		_, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "TRIGGER_EMPTY_BOTH"})
		if err == nil || !strings.Contains(err.Error(), "empty response") {
			t.Fatalf("expected empty response error when both warm and cold are empty, got %v", err)
		}
		if got := warmWorkerPID(t, fx); got != 0 {
			t.Fatalf("expected warm worker evicted, still kept pid %d", got)
		}
	})

	t.Run("empty_with_usage_non_truncated_evicts_and_errors", func(t *testing.T) {
		fx := setupFakeAgyWarm(t, nil)
		if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "warmup"}); err != nil {
			t.Fatal(err)
		}
		_, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "TRIGGER_EMPTY_WITH_USAGE"})
		if err == nil || !strings.Contains(err.Error(), "empty response") {
			t.Fatalf("expected empty response error, got %v", err)
		}
		if got := warmWorkerPID(t, fx); got != 0 {
			t.Fatalf("expected warm worker evicted, still kept pid %d", got)
		}
	})

	t.Run("empty_max_tokens_with_usage_propagates_truncated", func(t *testing.T) {
		fx := setupFakeAgyWarm(t, nil)
		got, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "TRIGGER_EMPTY_MAX_TOKENS_WITH_USAGE"})
		a, ok := got.(proto.ModelRunAnswer)
		if err != nil || !ok || !a.Truncated || a.Text != "" || a.Usage.OutputTokens != 256 {
			t.Fatalf("expected truncated answer with usage, got %#v %v", got, err)
		}
	})

	for _, tc := range []struct {
		name string
		line string
	}{
		{"internal_500", "⚠ INTERNAL (code 500): Backend unavailable"},
		{"multiline_warning", "⚠ RESOURCE_EXHAUSTED (code 429): Quota hit.\nResets in 12h."},
		{"codeless_warning", "⚠ UNAVAILABLE: Service temporarily overloaded"},
		{"stream_interrupted", "API error: The stream was interrupted"},
		{"exec_terminated", "Agent execution terminated due to error"},
	} {
		t.Run("cli_error_evicts_"+tc.name, func(t *testing.T) {
			fx := setupFakeAgyWarm(t, nil)
			if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "warmup"}); err != nil {
				t.Fatal(err)
			}
			got, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "TRIGGER_CLI_ERROR:" + tc.line})
			a, ok := got.(proto.ModelRunAnswer)
			if err != nil || !ok || a.Text != tc.line {
				t.Fatalf("expected raw CLI error answer to pass through for manager classification, got %#v %v", got, err)
			}
			if pid := warmWorkerPID(t, fx); pid != 0 {
				t.Fatalf("CLI error %q must evict warm worker, still kept pid %d", tc.line, pid)
			}
		})
	}
}

// An agy listing --gemini-dir gets its folder by flag through the shell launcher (a wrapper passing "$@" on), warm and
// cold, with the user's HOME; the folder is gone afterwards. One without the flag, or refusing the cached answer
// (replaced by an older agy: asked again, the run repeated), gets a replaced HOME.
func TestModelRunAgyGeminiDirFlagAndFallback(t *testing.T) {
	run := func(env map[string]string, stale bool, want string, check func(*fakeAgyWarmFixture, agyfakeacp.TraceEvent)) (fx *fakeAgyWarmFixture) {
		fx = setupFakeAgyWarm(t, env)
		if stale { // a cached "takes the flag"
			agygeminidir.Takes(context.Background(), agygeminidir.Shell(fx.node.launcherForScript("agy")), func(context.Context, agygeminidir.Target) (string, bool) { return "--gemini-dir", true })
		}
		if got, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "hi"}); err != nil || !strings.HasPrefix(got.(proto.ModelRunAnswer).Text, want) {
			t.Fatalf("want %s: %#v %v", want, got, err)
		}
		if want == "warm(" { // the warm folder goes with its worker
			fx.node.agyRuns().Close()
		}
		var ev agyfakeacp.TraceEvent
		for _, e := range readFakeTrace(t, fx.tracePath) {
			if e.Method == "cold_run" || e.Method == "startup" {
				ev = e
			}
		}
		check(fx, ev)
		return fx
	}
	byFlag := func(fx *fakeAgyWarmFixture, ev agyfakeacp.TraceEvent, flag string, at int) {
		if _, err := os.Stat(ev.GeminiDir); ev.Home != fx.home || len(ev.Args) < at+2 || ev.Args[at] != flag || ev.Args[at+1] != ev.GeminiDir || strings.HasPrefix(ev.GeminiDir, fx.home) || !os.IsNotExist(err) {
			t.Fatalf("want HOME %s and %s <own folder, removed after>: %+v %v", fx.home, flag, ev, err)
		}
	}
	replaced := func(fx *fakeAgyWarmFixture, ev agyfakeacp.TraceEvent) {
		if ev.Home == fx.home || filepath.Base(ev.Home) != "agy-home" || ev.GeminiDir != filepath.Join(ev.Home, ".gemini") || slices.Contains(ev.Args, "--gemini-dir") || slices.Contains(ev.Args, "--gemini_dir") {
			t.Fatalf("want a replaced HOME and no folder flag: %+v", ev)
		}
	}
	cold, legacy := map[string]string{"FAKE_ACP_MODE": "init_unknown_subcommand"}, map[string]string{"FAKE_AGY_NO_GEMINI_DIR": "1"}
	legacyCold := map[string]string{"FAKE_ACP_MODE": "init_unknown_subcommand", "FAKE_AGY_NO_GEMINI_DIR": "1"}
	run(nil, false, "warm(", func(fx *fakeAgyWarmFixture, ev agyfakeacp.TraceEvent) { byFlag(fx, ev, "--gemini-dir", 1) })
	run(cold, false, "cold:", func(fx *fakeAgyWarmFixture, ev agyfakeacp.TraceEvent) { byFlag(fx, ev, "--gemini_dir", 0) })
	run(legacy, false, "warm(", replaced)
	run(legacyCold, false, "cold:", replaced)
	fx := run(legacyCold, true, "cold:", replaced)
	_, probeFacts, _ := fx.node.agyRuns().resolver.Resolve(context.Background(), proto.ModelRunParams{Launcher: "agy"}, false)
	if agygeminidir.Takes(context.Background(), agygeminidir.Shell(fx.node.launcherForScript("agy")), func(ctx context.Context, t agygeminidir.Target) (string, bool) {
		return fx.node.agyRuns().runAgyGeminiDirProbe(ctx, t, probeFacts)
	}) {
		t.Fatal("a refused flag must drop the cached answer")
	}
	fx = run(legacy, true, "cold:", replaced) // the warm start refused the flag: cold this once, warm after
	mustAgyWarmRun(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "again"})
}

// withoutAgyHelpProbes drops the `acp --help` folder-flag probes from a wrapper's invocation log.
func withoutAgyHelpProbes(lines []string) []string {
	return slices.DeleteFunc(lines, func(l string) bool { return l == "acp --help" })
}
