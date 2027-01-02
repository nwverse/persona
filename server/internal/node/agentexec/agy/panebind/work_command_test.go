package panebind_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// The start command of a terminal agy takes its orchestrator roles from the launch settings, by their display names.
func TestAgyWorkAgentCommandAndEffortModel(t *testing.T) {
	if got, _ := proto.ResolveEffortVariantModel("gemini-4-neon-high", "xhigh"); got != "gemini-4-neon-xhigh" {
		t.Fatalf("agyEffortModel regular = %q, want gemini-4-neon-xhigh", got)
	}
	if got, _ := proto.ResolveEffortVariantModel("gemini-pro-orchestrator-neon", "xhigh"); got != "gemini-pro-orchestrator-neon" {
		t.Fatalf("agyEffortModel orchestrator = %q, want gemini-pro-orchestrator-neon", got)
	}

	catalog := []proto.AgentModel{
		{ID: "gemini-4-neon-high", Name: "Gemini 4 Neon (High)", Efforts: []string{"high", "xhigh"}, DefaultEffort: "high"},
		{ID: "gemini-4-neon-xhigh", Name: "Gemini 4 Neon (XHigh)", Efforts: []string{"high", "xhigh"}, DefaultEffort: "xhigh"},
		{ID: "gemini-4-hydrogen-medium", Name: "Gemini 4 Hydrogen (Medium)", Efforts: []string{"medium", "high"}, DefaultEffort: "medium"},
		{ID: "gemini-4-hydrogen-high", Name: "Gemini 4 Hydrogen (High)", Efforts: []string{"medium", "high"}, DefaultEffort: "high"},
		{ID: "gemini-pro-orchestrator-neon", Name: "Orchestrator (Neon)", Orchestrator: &proto.OrchestratorSpec{
			DefaultPlanner: "gemini-4-neon-high", DefaultExecutor: "gemini-4-hydrogen-high",
		}},
	}
	settingsJSON := panebind.AgyLaunchSettingsJSON("gemini", &proto.OrchestratorConfig{
		Planner:  "gemini-4-neon-xhigh",
		Executor: "gemini-4-hydrogen-medium",
	}, catalog)
	if settingsJSON == "" {
		t.Fatal("expected non-empty settingsJSON")
	}
	cmd := agentexec.WorkAgentCommand("agy", "agy", "gemini-pro-orchestrator-neon", "xhigh", "auto", settingsJSON, hostproc.LocalShellQuote)
	if strings.Contains(cmd, "--effort") || strings.Contains(cmd, "gemini-pro-orchestrator-neon-xhigh") {
		t.Fatalf("unexpected effort flag or suffix in command: %s", cmd)
	}
	if !strings.Contains(cmd, "--settings ") {
		t.Fatalf("expected --settings in command: %s", cmd)
	}
	if !strings.Contains(cmd, "Gemini 4 Neon (XHigh)") || !strings.Contains(cmd, "Gemini 4 Hydrogen (Medium)") || !strings.Contains(cmd, "modelProvider") {
		t.Fatalf("expected resolved role display names & modelProvider in settings payload: %s", cmd)
	}
}
