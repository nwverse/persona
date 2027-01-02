//go:build !node_shard || node_assistant

package node

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexAssistantSpeedFollowsLiveSwitchAndExplicitModel(t *testing.T) {
	t.Run("L0 live switch updates speedRow and setSpeed in both directions", func(t *testing.T) {
		n := codexTestNode(t)
		probedLaunchers(t, map[string]string{"codex": "codex"})
		cwd := t.TempDir()
		standard := modelExecution{Model: "standard-only", ProcFingerprint: "proc-1"}
		p, c, f := newFakeCodex(t, n, cwd, func(v *procNow) { v.Launcher, v.ProcKey, v.Model = "codex", n.processKey("codex", standard), standard })
		f.results["thread/start"] = map[string]any{
			"thread": map[string]any{"id": testThread},
			"model":  "standard-only", "serviceTier": "default",
		}
		f.results["model/list"] = map[string]any{"data": []any{
			map[string]any{"model": "standard-only"},
			map[string]any{"model": "fast-capable", "serviceTiers": []proto.ServiceTier{{ID: "priority", Name: "Fast"}}},
		}}
		if err := n.openAssistantCodex(t.Context(), c, "", cwd, false); err != nil {
			t.Fatal(err)
		}
		n.mu.Lock()
		n.processes.Register(testThread, "", p)
		n.mu.Unlock()

		// Initially on standard-only: no speed choices, setSpeed refuses.
		var row proto.Session
		n.assistantSpeedRow(c, &row)
		if len(row.ServiceTiers) != 0 {
			t.Fatalf("standard-only ServiceTiers = %+v, want empty", row.ServiceTiers)
		}
		if err := n.setCodexSpeed(t.Context(), c, "priority"); err == nil {
			t.Fatal("standard-only unexpectedly accepted priority speed")
		}

		// L0 live switch to fast-capable: speed choices appear and setSpeed succeeds.
		if !p.SwitchLive(t.Context(), "codex", (modelExecution{Model: "fast-capable", ProcFingerprint: "proc-1"}).Execution, &n.managed, n.launcherConfig()) {
			t.Fatal("expected L0 liveSwitch to fast-capable to succeed")
		}
		row = proto.Session{}
		n.assistantSpeedRow(c, &row)
		if len(row.ServiceTiers) != 2 {
			t.Fatalf("after liveSwitch to fast-capable, ServiceTiers = %+v, want 2 choices", row.ServiceTiers)
		}
		if err := n.setCodexSpeed(t.Context(), c, "priority"); err != nil {
			t.Fatalf("after liveSwitch to fast-capable, setSpeed(priority) failed: %v", err)
		}

		// L0 live switch back to standard-only: speed choices disappear and setSpeed refuses.
		if !p.SwitchLive(t.Context(), "codex", (modelExecution{Model: "standard-only", ProcFingerprint: "proc-1"}).Execution, &n.managed, n.launcherConfig()) {
			t.Fatal("expected L0 liveSwitch back to standard-only to succeed")
		}
		row = proto.Session{}
		n.assistantSpeedRow(c, &row)
		if len(row.ServiceTiers) != 0 {
			t.Fatalf("after liveSwitch back to standard-only, ServiceTiers = %+v, want empty", row.ServiceTiers)
		}
		if err := n.setCodexSpeed(t.Context(), c, "priority"); err == nil {
			t.Fatal("after liveSwitch back to standard-only, setSpeed(priority) unexpectedly succeeded")
		}
	})

	t.Run("explicit proc model works when thread/start omits model", func(t *testing.T) {
		n := codexTestNode(t)
		cwd := t.TempDir()
		_, c, f := newFakeCodex(t, n, cwd, func(v *procNow) { v.Model = modelExecution{Model: "fast-capable"} })
		f.results["thread/start"] = map[string]any{
			"thread":      map[string]any{"id": testThread},
			"serviceTier": "default",
		}
		f.results["model/list"] = map[string]any{"data": []any{
			map[string]any{"model": "fast-capable", "serviceTiers": []proto.ServiceTier{{ID: "priority", Name: "Fast"}}},
		}}
		if err := n.openAssistantCodex(t.Context(), c, "", cwd, false); err != nil {
			t.Fatal(err)
		}

		var row proto.Session
		n.assistantSpeedRow(c, &row)
		if len(row.ServiceTiers) != 2 {
			t.Fatalf("ServiceTiers with empty thread/start model = %+v, want 2 choices", row.ServiceTiers)
		}
		if err := n.setCodexSpeed(t.Context(), c, "priority"); err != nil {
			t.Fatalf("setSpeed(priority) with empty thread/start model failed: %v", err)
		}
	})

	t.Run("concurrent liveSwitch and deliver have no race on p.model", func(t *testing.T) {
		n := codexTestNode(t)
		probedLaunchers(t, map[string]string{"codex": "codex"})
		cwd := t.TempDir()
		standard := modelExecution{Model: "standard-only", ProcFingerprint: "proc-1"}
		p, c, f := newFakeCodex(t, n, cwd, func(v *procNow) { v.Launcher, v.ProcKey, v.Model = "codex", n.processKey("codex", standard), standard })
		f.results["thread/start"] = map[string]any{
			"thread": map[string]any{"id": testThread},
			"model":  "standard-only", "serviceTier": "default",
		}
		f.results["turn/start"] = map[string]any{"turn": map[string]any{"id": "turn-1", "status": "inProgress"}}
		if err := n.openAssistantCodex(t.Context(), c, "", cwd, false); err != nil {
			t.Fatal(err)
		}

		done := make(chan struct{})
		go func() {
			defer close(done)
			for range 20 {
				p.SwitchLive(t.Context(), "codex", (modelExecution{Model: "fast-capable", ProcFingerprint: "proc-1"}).Execution, &n.managed, n.launcherConfig())
				p.SwitchLive(t.Context(), "codex", (modelExecution{Model: "standard-only", ProcFingerprint: "proc-1"}).Execution, &n.managed, n.launcherConfig())
			}
		}()
		for i := range 10 {
			turn := fmt.Sprint("turn-", i)
			f.mu.Lock()
			f.results["turn/start"] = map[string]any{"turn": map[string]any{"id": turn, "status": "inProgress"}}
			f.mu.Unlock()
			if err := askCodex(t.Context(), n, c, "", "hi", nil); err != nil {
				t.Fatalf("deliver failed: %v", err)
			}
			codexEvent(t, c, "turn/completed", map[string]any{"threadId": testThread, "turn": map[string]string{"id": turn, "status": "completed"}})
		}
		<-done
	})

	t.Run("explicit default overrides priority inherited from codex config", func(t *testing.T) {
		n := codexTestNode(t)
		cwd := t.TempDir()
		_, c, f := newFakeCodex(t, n, cwd)
		f.results["thread/start"] = map[string]any{
			"thread":      map[string]any{"id": testThread},
			"model":       "fast-capable",
			"serviceTier": "priority",
		}
		f.results["model/list"] = map[string]any{"data": []any{
			map[string]any{"model": "fast-capable", "serviceTiers": []proto.ServiceTier{{ID: "priority", Name: "Fast"}}},
		}}
		if err := n.openAssistantCodex(t.Context(), c, "", cwd, false); err != nil {
			t.Fatal(err)
		}
		if err := n.setCodexSpeed(t.Context(), c, "default"); err != nil {
			t.Fatalf("setSpeed(default) failed: %v", err)
		}
		requests := f.sent("thread/settings/update")
		if len(requests) != 1 {
			t.Fatalf("speed requests = %v, want 1", requests)
		}
		var params map[string]any
		if err := json.Unmarshal(requests[0].Params, &params); err != nil {
			t.Fatal(err)
		}
		if len(params) != 2 || params["threadId"] != testThread || params["serviceTier"] != "default" {
			t.Fatalf("speed update params = %v, want threadId=%q serviceTier=default", params, testThread)
		}
		var row proto.Session
		n.assistantSpeedRow(c, &row)
		if row.ServiceTier != "default" {
			t.Fatalf("ServiceTier = %q, want %q", row.ServiceTier, "default")
		}
	})
}
