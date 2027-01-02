package mcpserver

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/toolfold"
)

func TestSOTAConnectionConfiguredBudgets(t *testing.T) {
	// Unconfigured: the shipped defaults are unchanged.
	state := &sotaConnection{}
	state.initializeBudget("claude-code", 0)
	if b := state.clientBudget(); b.BudgetBytes != 40_000 || b.Client != assistantwire.CapabilityBudgetClaudeCode {
		t.Fatalf("default claude-code budget = %+v", b)
	}
	state.initializeBudget("codex", 0)
	if b := state.clientBudget(); b.BudgetBytes != toolfold.SOTADiscoveryBudget(0) {
		t.Fatalf("default undeclared budget = %+v", b)
	}
	// Saved startup budget caps the startup declaration; the manager's limits ride on the snapshot.
	state.initializeBudget("claude-code", 0)
	state.setBudgets(&assistantwire.SOTAToolBudgets{StartupBytes: 12_000})
	if startup, discovery := state.limits(); startup != 12_000 || discovery != 0 {
		t.Fatalf("limits = %d, %d", startup, discovery)
	}
	if b := state.clientBudget(); b.BudgetBytes != 40_000 {
		t.Fatalf("saved startup must not change the client discovery default: %+v", b)
	}
	// A saved discovery budget caps a client declaration and supplies the Claude Code default.
	state.setBudgets(&assistantwire.SOTAToolBudgets{StartupBytes: 12_000, DiscoveryBytes: 30_000})
	if b := state.clientBudget(); b.BudgetBytes != 30_000 {
		t.Fatalf("saved discovery for claude-code = %+v, want 30000", b)
	}
	state.initializeBudget("antigravity-client", 26_000)
	if b := state.clientBudget(); b.BudgetBytes != 26_000 {
		t.Fatalf("antigravity below the discovery budget = %+v", b)
	}
	state.initializeBudget("fixture", 100_000)
	if b := state.clientBudget(); b.BudgetBytes != 30_000 {
		t.Fatalf("discovery budget must cap a larger declaration: %+v", b)
	}
	// Clearing the saved budgets restores today's behavior.
	state.setBudgets(nil)
	state.initializeBudget("claude-code", 0)
	if startup, discovery := state.limits(); state.clientBudget().BudgetBytes != 40_000 || startup != 0 || discovery != 0 {
		t.Fatalf("cleared budgets: %+v %d %d", state.clientBudget(), startup, discovery)
	}
}

func TestSOTAConnectionCodexClientAndUndeclaredConfiguredBudgets(t *testing.T) {
	// Codex CLI sends "codex-mcp-client" without declaring persona/toolBudgetBytes.
	state := &sotaConnection{}
	state.initializeBudget("codex-mcp-client", 0)
	if b := state.clientBudget(); b.Client != assistantwire.CapabilityBudgetCodex || b.BudgetBytes != toolfold.MainSOTABudget {
		t.Fatalf("default codex-mcp-client = %+v, want codex/%d", b, toolfold.MainSOTABudget)
	}
	state.initializeBudget("CODEX-MCP-CLIENT", 0)
	if b := state.clientBudget(); b.Client != assistantwire.CapabilityBudgetCodex {
		t.Fatalf("case-insensitive codex-mcp-client = %+v, want codex", b)
	}

	// Raising startup above MainSOTABudget with discovery unset must not be clamped back to 20 KB.
	state.setBudgets(&assistantwire.SOTAToolBudgets{StartupBytes: 28_672})
	if b := state.clientBudget(); b.Client != assistantwire.CapabilityBudgetCodex || b.BudgetBytes != 28_672 {
		t.Fatalf("codex-mcp-client with startup 28672 = %+v, want codex/28672", b)
	}
	// Order independence: initializeBudget after setBudgets produces the same ceiling.
	reordered := &sotaConnection{}
	reordered.setBudgets(&assistantwire.SOTAToolBudgets{StartupBytes: 28_672})
	reordered.initializeBudget("codex-mcp-client", 0)
	if b := reordered.clientBudget(); b.Client != assistantwire.CapabilityBudgetCodex || b.BudgetBytes != 28_672 {
		t.Fatalf("reordered codex-mcp-client with startup 28672 = %+v, want codex/28672", b)
	}

	// A smaller startup budget must not shrink the undeclared discovery floor below MainSOTABudget.
	state.setBudgets(&assistantwire.SOTAToolBudgets{StartupBytes: 12_000})
	if b := state.clientBudget(); b.BudgetBytes != toolfold.MainSOTABudget {
		t.Fatalf("codex-mcp-client with startup 12000 = %+v, want %d", b, toolfold.MainSOTABudget)
	}

	// Configured discovery supplies the undeclared client's budget and caps a larger startup.
	state.setBudgets(&assistantwire.SOTAToolBudgets{StartupBytes: 28_672, DiscoveryBytes: 40_000})
	if b := state.clientBudget(); b.BudgetBytes != 40_000 {
		t.Fatalf("codex-mcp-client with startup 28672, discovery 40000 = %+v, want 40000", b)
	}
	state.setBudgets(&assistantwire.SOTAToolBudgets{StartupBytes: 50_000, DiscoveryBytes: 30_000})
	if b := state.clientBudget(); b.BudgetBytes != 30_000 {
		t.Fatalf("codex-mcp-client with startup 50000, discovery 30000 = %+v, want 30000", b)
	}

	// Undeclared claude-code with startup > 40 KB and discovery unset honors startup.
	state.initializeBudget("claude-code", 0)
	state.setBudgets(&assistantwire.SOTAToolBudgets{StartupBytes: 60_000})
	if b := state.clientBudget(); b.Client != assistantwire.CapabilityBudgetClaudeCode || b.BudgetBytes != 60_000 {
		t.Fatalf("claude-code with startup 60000 = %+v, want claude_code/60000", b)
	}

	// Explicit client declaration is never exceeded by a larger saved startup budget.
	state.setBudgets(&assistantwire.SOTAToolBudgets{StartupBytes: 28_672})
	state.initializeBudget("antigravity-client", 26_000)
	if b := state.clientBudget(); b.Client != assistantwire.CapabilityBudgetAntigravity || b.BudgetBytes != 26_000 {
		t.Fatalf("antigravity declared 26000 with startup 28672 = %+v, want 26000", b)
	}
}

func TestSOTACatalogUndeclaredClientHonorsRaisedStartupBudget(t *testing.T) {
	state := &sotaConnection{}
	state.initializeBudget("codex-mcp-client", 0)
	state.setBudgets(&assistantwire.SOTAToolBudgets{StartupBytes: 28_672})
	ctx := context.WithValue(t.Context(), sotaConnectionKey{}, state)
	pad := `{"type":"object","properties":{"payload":{"type":"string","description":"` + string(makePad(5500)) + `"}}}`
	tools := []map[string]any{
		{"name": "ask_user", "description": "ask", "inputSchema": json.RawMessage(pad)},
		{"name": "task_list", "description": "list", "inputSchema": json.RawMessage(pad)},
		{"name": "task_get", "description": "get", "inputSchema": json.RawMessage(pad)},
		{"name": "agent_read", "description": "read", "inputSchema": json.RawMessage(pad)},
	}
	snap := sotaCatalog(ctx, toolSnapshot{ToolLanguage: "en"}, toolfold.SceneMain, tools, nil)
	var used int
	for _, tool := range snap.Tools {
		used += definitionSize(tool)
	}
	if used <= toolfold.MainSOTABudget || used > 28_672 {
		t.Fatalf("advertised %d bytes for codex-mcp-client with startup 28672; want (%d, 28672]", used, toolfold.MainSOTABudget)
	}
}

func makePad(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = 'a'
	}
	return b
}

func TestSOTACatalogHonorsConfiguredBudgets(t *testing.T) {
	state := &sotaConnection{}
	state.setBudgets(&assistantwire.SOTAToolBudgets{StartupBytes: 2_000, DiscoveryBytes: 60_000})
	state.initializeBudget("claude-code", 60_000)
	ctx := context.WithValue(t.Context(), sotaConnectionKey{}, state)
	meta := sotaMetaTools("en")
	var metaBytes int
	for _, tool := range meta {
		metaBytes += definitionSize(tool)
	}
	if metaBytes >= 2_000 {
		t.Skip("meta tools do not fit the fixture budget")
	}
	tools := make([]map[string]any, 0, len(meta)+2)
	tools = append(tools, meta...)
	tools = append(tools,
		map[string]any{"name": "ask_user", "description": "ask", "inputSchema": json.RawMessage(`{"type":"object"}`)},
		map[string]any{"name": "task_plan", "description": "plan", "inputSchema": json.RawMessage(`{"type":"object"}`)},
	)
	snap := sotaCatalog(ctx, toolSnapshot{ToolLanguage: "en"}, toolfold.SceneMain, tools, nil)
	if snap.SOTA == nil || len(snap.Tools) == 0 {
		t.Fatal("catalog not built")
	}
	var used int
	for _, tool := range snap.Tools {
		used += definitionSize(tool)
	}
	if used > 2_000 {
		t.Fatalf("advertised %d bytes over the configured 2000 startup budget", used)
	}
}
