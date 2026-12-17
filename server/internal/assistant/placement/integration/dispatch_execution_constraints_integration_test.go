package integration_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

func newDispatchExecutionFixture(t *testing.T) (*assistant.Service, *intTestHub) {
	t.Helper()
	svc, hub, devs, _ := newIntegrationService(t, nil)
	hub.dispatchOn = true
	hub.mu.Lock()
	hub.launchers["low-disk"] = []proto.Launcher{{Name: "claude", Agent: "claude", Source: "path"}}
	hub.launchers["healthy-disk"] = []proto.Launcher{{Name: "codex", Agent: "codex", Source: "path"}}
	hub.mu.Unlock()
	devs.mu.Lock()
	devs.samples["low-disk"] = makeSample(0.2, 64, 16, 0, proto.DiskSpace{Mount: "/", Free: 500 * testGiB, Total: 1000 * testGiB})
	devs.samples["healthy-disk"] = makeSample(1.2, 32, 12, 1, proto.DiskSpace{Mount: "/", Free: 240 * testGiB, Total: 500 * testGiB})
	devs.mu.Unlock()
	return svc, hub
}

func dispatchExecutionArgs(field, candidates string) string {
	return fmt.Sprintf(`{"machine":"auto","cwd":"/home/dev/repo","prompt":"choose","placement_constraints":{"candidate_machines":%s},%s}`, candidates, field)
}

type dispatchStartWire struct {
	Speed string `json:"speed"`
	Exec  struct {
		Spec proto.ExecutionSpec `json:"spec"`
	} `json:"exec"`
}

func readDispatchStart(t *testing.T, hub *intTestHub) (string, dispatchStartWire) {
	t.Helper()
	var started dispatchStartWire
	var machine string
	select {
	case machine = <-hub.starts:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for dispatch start")
	}
	hub.mu.Lock()
	raw := hub.lastStart
	hub.mu.Unlock()
	if err := json.Unmarshal(raw, &started); err != nil {
		t.Fatal(err)
	}
	return machine, started
}

func TestDispatchStartAutoChecksExecutionConstraints(t *testing.T) {
	for _, tc := range []struct {
		name      string
		field     string
		wantSpec  func(proto.ExecutionSpec) bool
		wantLabel string
	}{
		{
			name:  "runtime only skips a computer without it",
			field: `"runtime":"  codex  "`,
			wantSpec: func(spec proto.ExecutionSpec) bool {
				return spec.Runtime == "codex"
			},
			wantLabel: "runtime codex",
		},
		{
			name:  "channel only skips a computer without it",
			field: `"channel":"  native:codex  "`,
			wantSpec: func(spec proto.ExecutionSpec) bool {
				return spec.Channel == "native:codex"
			},
			wantLabel: "channel native:codex",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, hub := newDispatchExecutionFixture(t)
			res := dispatchNodeResult(t, svc, "hub-box", "caller-1", dispatchExecutionArgs(tc.field, `["low-disk","healthy-disk"]`))
			if res.IsError {
				t.Fatalf("auto dispatch failed: %+v", res)
			}
			machine, started := readDispatchStart(t, hub)
			if machine != "healthy-disk" || !tc.wantSpec(started.Exec.Spec) {
				t.Fatalf("started on %q with runtime=%q channel=%q, want healthy-disk and %s",
					machine, started.Exec.Spec.Runtime, started.Exec.Spec.Channel, tc.wantLabel)
			}
		})
	}

	t.Run("unsupported speed refuses during candidate selection", func(t *testing.T) {
		svc, hub := newDispatchExecutionFixture(t)
		res := dispatchNodeResult(t, svc, "hub-box", "caller-1",
			dispatchExecutionArgs(`"speed":"  ultrafast  "`, `["low-disk"]`))
		if !res.IsError || !strings.Contains(fmt.Sprint(res), "no available computer") {
			t.Fatalf("unsupported speed result = %+v, want auto selection refusal", res)
		}
		select {
		case machine := <-hub.starts:
			t.Fatalf("incompatible speed started on %q", machine)
		default:
		}
	})

	t.Run("supported speed is trimmed and carried to the start", func(t *testing.T) {
		svc, hub := newDispatchExecutionFixture(t)
		res := dispatchNodeResult(t, svc, "hub-box", "caller-1",
			dispatchExecutionArgs(`"speed":"  fast  "`, `["low-disk"]`))
		if res.IsError {
			t.Fatalf("supported speed failed: %+v", res)
		}
		machine, started := readDispatchStart(t, hub)
		if machine != "low-disk" || started.Speed != "fast" {
			t.Fatalf("started on %q with speed %q, want low-disk / fast", machine, started.Speed)
		}
	})
}
