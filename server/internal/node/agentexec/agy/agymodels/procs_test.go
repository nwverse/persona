package agymodels

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/agyfakeacp"
)

func TestModelRunAgyWarmProcessKeysCoexist(t *testing.T) {
	fx := setupFakeAgyWarm(t, nil)
	setAgyWarmManaged(fx.node, proto.ManagedLauncher{Name: "agy-gw", Agent: agyAgent, BaseURL: "https://gateway.example", APIKey: "fixture-key-1"})

	for i := range 3 {
		mustAgyWarmRun(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: fmt.Sprintf("native-%d", i)})
		mustAgyWarmRun(t, fx.node, proto.ModelRunParams{Launcher: "agy-gw", Prompt: fmt.Sprintf("gateway-%d", i)})
	}
	startups := countAgyStartups(t, fx.tracePath)
	if len(startups) != 2 {
		t.Fatalf("alternating two launchers started %d workers, want 2 (one each, no thrash)", len(startups))
	}
	pids := fx.node.agyRuns().agyPool().workerPIDs()
	if len(pids) != 2 || pids["shell:agy"] == 0 || pids["managed:agy-gw"] == 0 || pids["shell:agy"] == pids["managed:agy-gw"] {
		t.Fatalf("expected two coexisting workers, got %v", pids)
	}
	var native, gateway agyfakeacp.TraceEvent
	for _, st := range startups {
		if st.GeminiKey != "" {
			gateway = st
		} else {
			native = st
		}
	}
	if strings.Contains(native.SettingsJSON, "modelProvider") || native.GeminiBaseURL != "" {
		t.Fatalf("native sign-in worker got a provider: settings=%s base=%q", native.SettingsJSON, native.GeminiBaseURL)
	}
	if !strings.Contains(gateway.SettingsJSON, `"modelProvider":"gemini"`) || gateway.GeminiKey != "fixture-key-1" {
		t.Fatalf("gateway worker lacks its provider or key: settings=%s", gateway.SettingsJSON)
	}

	// A new key on the same launcher is another channel connection: its own worker replaces the old one's slot only
	// through the LRU, never by destroying the other launcher's worker.
	setAgyWarmManaged(fx.node, proto.ManagedLauncher{Name: "agy-gw", Agent: agyAgent, BaseURL: "https://gateway.example", APIKey: "fixture-key-2"})
	mustAgyWarmRun(t, fx.node, proto.ModelRunParams{Launcher: "agy-gw", Prompt: "rotated key"})
	if got := fx.node.agyRuns().agyPool().workerPIDs()["shell:agy"]; got != pids["shell:agy"] {
		t.Fatalf("native worker changed after the gateway's key changed: %d -> %d", pids["shell:agy"], got)
	}
	if n := len(countAgyStartups(t, fx.tracePath)); n != 3 {
		t.Fatalf("a new key should start one more worker, startups=%d", n)
	}
}

func TestModelRunAgyWarmLRUEvictsLeastRecentlyUsedIdle(t *testing.T) {
	fx := setupFakeAgyWarm(t, nil)
	setAgyWarmManaged(fx.node,
		proto.ManagedLauncher{Name: "gw-a", Agent: agyAgent, APIKey: "fixture-a"},
		proto.ManagedLauncher{Name: "gw-b", Agent: agyAgent, APIKey: "fixture-b"},
		proto.ManagedLauncher{Name: "gw-c", Agent: agyAgent, APIKey: "fixture-c"},
	)
	pool := fx.node.agyRuns().agyPool()
	pool.SetMaxWorkers(2)

	mustAgyWarmRun(t, fx.node, proto.ModelRunParams{Launcher: "gw-a", Prompt: "a1"})
	mustAgyWarmRun(t, fx.node, proto.ModelRunParams{Launcher: "gw-b", Prompt: "b1"})
	mustAgyWarmRun(t, fx.node, proto.ModelRunParams{Launcher: "gw-a", Prompt: "a2"}) // a is now the most recent
	before := pool.workerPIDs()
	var dirB string
	if w := agyWarmWorkerFromMP(pool.WorkerForLauncher("managed:gw-b")); w != nil {
		dirB = w.WorkerDir()
	}

	mustAgyWarmRun(t, fx.node, proto.ModelRunParams{Launcher: "gw-c", Prompt: "c1"})
	after := pool.workerPIDs()
	if len(after) != 2 || after["managed:gw-b"] != 0 {
		t.Fatalf("expected gw-b (least recently used) evicted, workers=%v", after)
	}
	if after["managed:gw-a"] != before["managed:gw-a"] || after["managed:gw-c"] == 0 {
		t.Fatalf("expected gw-a kept and gw-c started, before=%v after=%v", before, after)
	}
	if _, err := os.Stat(dirB); !os.IsNotExist(err) {
		t.Fatalf("evicted worker's directory left behind: %s", dirB)
	}
}

func TestModelRunAgyWarmModelChangeReusesWorker(t *testing.T) {
	fx := setupFakeAgyWarm(t, nil)
	setAgyWarmManaged(fx.node, proto.ManagedLauncher{Name: "agy-gw", Agent: agyAgent, APIKey: "fixture-key", Model: "gemini-4-neon-high"})

	first := mustAgyWarmRun(t, fx.node, proto.ModelRunParams{Launcher: "agy-gw", Prompt: "default model"})
	second := mustAgyWarmRun(t, fx.node, proto.ModelRunParams{Launcher: "agy-gw", Model: "gemini-4-hydrogen-low", Prompt: "other model"})
	mustAgyWarmRun(t, fx.node, proto.ModelRunParams{Launcher: "agy-gw", Model: "gemini-4-argon", Effort: "high", Prompt: "effort"})
	if first.Model != "gemini-4-neon-high" || second.Model != "gemini-4-hydrogen-low" {
		t.Fatalf("models answered: %q, %q", first.Model, second.Model)
	}
	if n := len(countAgyStartups(t, fx.tracePath)); n != 1 {
		t.Fatalf("model and effort changes started %d workers, want 1", n)
	}
	var models, efforts []string
	for _, ev := range readFakeTrace(t, fx.tracePath) {
		switch ev.Method {
		case "session/set_model":
			models = append(models, ev.Model)
		case "session/set_config_option":
			efforts = append(efforts, ev.Effort)
		}
	}
	if strings.Join(models, ",") != "gemini-4-neon-high,gemini-4-hydrogen-low,gemini-4-argon" || strings.Join(efforts, ",") != "high" {
		t.Fatalf("per-session model / effort: models=%v efforts=%v", models, efforts)
	}
}

func TestAgyWarmKeyManagedPooledWithoutSecretInKey(t *testing.T) {
	n := newTestNode(t.TempDir())
	const secret = "fixture-secret-gemini-key"
	const base = "https://gateway.example/private-path"
	setAgyWarmManaged(n, proto.ManagedLauncher{
		Name: "agy-gw", Agent: agyAgent, BaseURL: base, APIKey: secret, Model: "gemini-4-neon-high",
		Effort: "high", Headers: "X-Fixture: header-secret", Env: "FIXTURE_ENV=env-secret", Proxy: "http://proxy.example:8080",
	})
	key, launch, req, ok, err := n.agyRuns().agyWarmKeyFor(context.Background(), proto.ModelRunParams{Launcher: "agy-gw", Prompt: "x"}, false)
	if err != nil || !ok {
		t.Fatalf("a managed agy launcher with a key and base URL must be pooled: ok=%v err=%v", ok, err)
	}
	if key.Provider() != agyGeminiProvider || req.Model != "gemini-4-neon-high" {
		t.Fatalf("provider=%q model=%q", key.Provider(), req.Model)
	}
	for _, form := range []string{fmt.Sprintf("%v", key), fmt.Sprintf("%+v", key), fmt.Sprintf("%#v", key), fmt.Sprintf("%#v", key.Proc())} {
		for _, leak := range []string{secret, base, "header-secret", "env-secret", "proxy.example"} {
			if strings.Contains(form, leak) {
				t.Fatalf("pool key string form carries %q: %s", leak, form)
			}
		}
	}
	if !strings.Contains(strings.Join(launch.ManagedEnv(), "\n"), "GEMINI_API_KEY="+secret) {
		t.Fatal("the key must reach the worker's environment")
	}

	// The model and effort are not part of the process key; the channel is.
	setAgyWarmManaged(n, proto.ManagedLauncher{Name: "agy-gw", Agent: agyAgent, BaseURL: base, APIKey: secret, Model: "gemini-4-argon",
		Effort: "low", Headers: "X-Fixture: header-secret", Env: "FIXTURE_ENV=env-secret", Proxy: "http://proxy.example:8080"})
	key2, _, _, _, _ := n.agyRuns().agyWarmKeyFor(context.Background(), proto.ModelRunParams{Launcher: "agy-gw", Model: "other", Effort: "max"}, false)
	if key2 != key {
		t.Fatalf("model / effort changed the process key")
	}
	for _, change := range []proto.ManagedLauncher{
		{Name: "agy-gw", Agent: agyAgent, BaseURL: base, APIKey: "another-key"},
		{Name: "agy-gw", Agent: agyAgent, BaseURL: "https://other.example", APIKey: secret},
		{Name: "agy-gw", Agent: agyAgent, BaseURL: base, APIKey: secret, Proxy: "http://other-proxy.example:8080"},
	} {
		setAgyWarmManaged(n, change)
		k, _, _, _, _ := n.agyRuns().agyWarmKeyFor(context.Background(), proto.ModelRunParams{Launcher: "agy-gw"}, false)
		if k.Proc() == key.Proc() {
			t.Fatalf("a channel change kept the process key: %+v", change.Name)
		}
	}

	// A launcher without a key or base URL runs on agy's own sign-in.
	setAgyWarmManaged(n, proto.ManagedLauncher{Name: "agy-plain", Agent: agyAgent})
	plain, plainLaunch, _, ok, _ := n.agyRuns().agyWarmKeyFor(context.Background(), proto.ModelRunParams{Launcher: "agy-plain"}, false)
	if !ok || plain.Provider() != "" || strings.Contains(string(plainLaunch.SettingsJSON()), "modelProvider") {
		t.Fatalf("sign-in managed launcher: ok=%v provider=%q settings=%s", ok, plain.Provider(), plainLaunch.SettingsJSON())
	}
}
