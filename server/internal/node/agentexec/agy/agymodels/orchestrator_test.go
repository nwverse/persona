package agymodels

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// Warm ACP pool must bypass whenever Orchestrator overrides are present (moved from the root orchestrator test).
func TestAgyModelRunWarmBypassesOrchestrator(t *testing.T) {
	n := newTestNode(t.TempDir())
	if _, handled, err := n.agyRuns().modelRunAgyWarm(context.Background(), proto.ModelRunParams{
		Launcher:     "agy",
		Model:        "gemini-pro-orchestrator-neon",
		Orchestrator: &proto.OrchestratorConfig{Planner: "gemini-4-neon-xhigh"},
	}, false, errors.New("timeout")); handled || err != nil {
		t.Fatalf("expected modelRunAgyWarm bypass, got handled=%v err=%v", handled, err)
	}
}
