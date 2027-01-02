package assistant

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

func exited(start agentexec.ProcessStart) *Process {
	p := newProcess(start)
	close(p.exitCh)
	return p
}

// No process, one that is gone, or one a recovery replaces keeps no settings, whatever edit is queued.
func TestOnlyALiveProcessKeepsItsSettings(t *testing.T) {
	claude := agentexec.ProcessStart{ID: "conv", Agent: "claude"}
	for name, tc := range map[string]struct {
		p              *Process
		recovery, want bool
	}{
		"none":                {},
		"gone":                {p: exited(claude)},
		"claude":              {p: newProcess(claude), want: true},
		"codex":               {p: newProcess(agentexec.ProcessStart{Agent: "codex"}), want: true},
		"another agent":       {p: newProcess(agentexec.ProcessStart{Agent: "traex"})},
		"a recovery's target": {p: newProcess(claude), recovery: true},
	} {
		if got := tc.p.CanKeepSettings(tc.recovery); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// A chain that a newer message ended, or another replaced, holds nothing: its send is refused.
func TestOnlyTheStandingChainHoldsItsConversation(t *testing.T) {
	rs, old, standing := NewRecoveries(), &Recovery{switched: true}, &Recovery{switched: true}
	if current, switched := rs.Holds("conv", nil); current || switched {
		t.Fatal("no chain holds the conversation")
	}
	rs.byID["conv"] = standing
	if current, switched := rs.Holds("conv", old); current || switched {
		t.Fatalf("the replaced chain: current %v, switched %v", current, switched)
	}
	if current, switched := rs.Holds("conv", standing); !current || !switched {
		t.Fatalf("the standing chain: current %v, switched %v", current, switched)
	}
	var none *Process
	if none.RecoveryRestarts(false) || !none.RecoveryRestarts(true) {
		t.Fatal("without a process only the recovery's own request restarts")
	}
}

// A policy that is unknown, or unverified and without the OS sandbox p has, never replaces p.
func TestAnUnverifiedPolicyKeepsTheSandbox(t *testing.T) {
	boxed := proto.AssistantWriteBoundary{Mode: "workspace", OSSandbox: true}
	open := proto.AssistantWriteBoundary{Mode: "workspace"}
	p := newProcess(agentexec.ProcessStart{Agent: "claude", WritePolicy: boxed})
	for name, tc := range map[string]struct {
		launch                proto.AssistantWriteBoundary
		known, verified, want bool
	}{
		"none known":                {verified: true},
		"unverified, no sandbox":    {launch: open, known: true},
		"verified, no sandbox":      {launch: open, known: true, verified: true, want: true},
		"verified off":              {known: true, verified: true, want: true},
		"the same":                  {launch: boxed, known: true, verified: true},
		"unverified, other sandbox": {launch: proto.AssistantWriteBoundary{Mode: "other", OSSandbox: true}, known: true, want: true},
	} {
		if got := p.WritePolicyStale(tc.launch, tc.known, tc.verified); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// Claude Code is replaced when the MCP mounts prepared for its directory changed; Codex reads them elsewhere.
func TestChangedMCPMountsReplaceOnlyClaude(t *testing.T) {
	var o Owner
	if o.NoAskStale(nil, "") {
		t.Fatal("no process is stale")
	}
	claude := newProcess(agentexec.ProcessStart{Agent: "claude", MCPRevision: "before"})
	codex := newProcess(agentexec.ProcessStart{Agent: "codex", MCPRevision: "before"})
	if !o.NoAskStale(claude, "") || o.NoAskStale(codex, "") {
		t.Fatalf("claude %v, codex %v", o.NoAskStale(claude, ""), o.NoAskStale(codex, ""))
	}
}

// The way out is chosen from the one look taken with the comparison: a process that exits while the send waits for it to
// settle does not change it.
func TestReplacementPlanKeepsItsLook(t *testing.T) {
	ask := agentexec.ReplacementAsk{OtherTools: true}
	claude := newProcess(agentexec.ProcessStart{Agent: "claude"})
	plan := claude.ReplacementPlan(modelswitch.Execution{}, ask, false)
	close(claude.exitCh)
	if !plan.Alive() || !plan.NeedsSettle() {
		t.Fatalf("alive %v, settles %v", plan.Alive(), plan.NeedsSettle())
	}
	if plan.SetActive(true); !plan.Need().Active || plan.NeedsSettle() {
		t.Fatal("a process that began to work is not waited for again")
	}

	codex := appServer("conv", "key")
	codex.busy = false
	for name, tc := range map[string]struct {
		recovery, roleChanged, wantRole, wantOrdinary bool
	}{
		"ordinary":    {wantOrdinary: true},
		"role change": {roleChanged: true, wantRole: true},
		"recovery":    {recovery: true},
	} {
		plan := codex.ReplacementPlan(modelswitch.Execution{}, ask, tc.recovery)
		role, ordinary, _ := plan.Exit(tc.roleChanged)
		if role != tc.wantRole || ordinary != tc.wantOrdinary || plan.NeedsSettle() {
			t.Errorf("%s: role %v, ordinary %v, settles %v", name, role, ordinary, plan.NeedsSettle())
		}
	}
}

func TestStaleReasonsNameEveryCause(t *testing.T) {
	ask := agentexec.ReplacementAsk{ExecutionChanged: true, McpSchemaStale: true, OtherTools: true, CategoriesStale: true, WritePolicyStale: true}
	want := []string{"dead", "execution", "mode", "mcp_schema", "no_ask", "tools", "tool_search", "categories", "write_boundary", "recovery"}
	if got := StaleReasons(ask, true, true, true, false, true); !slices.Equal([]string(got), want) {
		t.Fatalf("reasons %v", got)
	}
	if got := StaleReasons(agentexec.ReplacementAsk{}, false, false, false, true, false); len(got) != 0 {
		t.Fatalf("nothing stale: %v", got)
	}
}
