package gates

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
)

// ValidatePlanBoundary validates a task's optional BoundaryConstraints and monotonically
// merges any active parent constraints so delegated child tasks can only tighten boundaries.
func ValidatePlanBoundary(bc, parent *proto.BoundaryConstraints) (*proto.BoundaryConstraints, error) {
	norm, err := bc.Normalize()
	if err != nil {
		return nil, err
	}
	if !parent.Active() {
		return norm, nil
	}
	parentNorm, err := parent.Normalize()
	if err != nil {
		return nil, err
	}
	merged := proto.MergeBoundaryConstraints(parentNorm, norm)
	return merged.Normalize()
}

// EvaluateHubTool deterministically enforces BoundaryConstraints for a hub-mediated MCP tool call.
// It returns (true, reason) when the call must be refused fail-closed.
func EvaluateHubTool(bc *proto.BoundaryConstraints, name string, _ json.RawMessage, isConnector, known, readOnly bool) (bool, string) {
	if !bc.Active() {
		return false, ""
	}
	norm, err := bc.Normalize()
	if err != nil {
		return true, fmt.Sprintf("Blocked by task boundary_constraints (invalid_boundary): %v", err)
	}
	if !norm.Active() {
		return false, ""
	}

	candidates := hubToolCandidates(name)
	for _, cand := range candidates {
		for _, denied := range norm.DeniedTools {
			if cand == denied || strings.ReplaceAll(cand, "-", "_") == strings.ReplaceAll(denied, "-", "_") {
				return true, fmt.Sprintf("Blocked by task boundary_constraints (denied_tool): tool %q is listed in denied_tools", cand)
			}
		}
	}

	if norm.NoOutwardSend {
		if isConnector && (!known || !readOnly) {
			return true, fmt.Sprintf("Blocked by task boundary_constraints (no_outward_send): outward connector tool %q is forbidden", name)
		}
		for _, cand := range candidates {
			if isHubOutwardSendTool(cand, known, readOnly) {
				return true, fmt.Sprintf("Blocked by task boundary_constraints (no_outward_send): outward tool %q is forbidden", cand)
			}
		}
	}

	if norm.NoFileWrites {
		for _, cand := range candidates {
			if isHubFileWriteTool(cand) {
				return true, fmt.Sprintf("Blocked by task boundary_constraints (no_file_writes): write tool %q is forbidden", cand)
			}
		}
	}

	if norm.NoGitPushMerge {
		for _, cand := range candidates {
			if isHubGitPushMergeTool(cand) {
				return true, fmt.Sprintf("Blocked by task boundary_constraints (no_git_push_merge): git push/merge tool %q is forbidden", cand)
			}
		}
	}

	return false, ""
}

func hubToolCandidates(name string) []string {
	raw := strings.ToLower(strings.TrimSpace(name))
	if raw == "" {
		return nil
	}
	out := []string{raw}
	if id := strings.ToLower(strings.TrimSpace(compat.MCPToolIdentity(name))); id != "" && !slices.Contains(out, id) {
		out = append(out, id)
	}
	if rest, ok := strings.CutPrefix(raw, "mcp__"); ok {
		if _, after, ok := strings.Cut(rest, "__"); ok && after != "" && !slices.Contains(out, after) {
			out = append(out, after)
		}
	}
	return out
}

func isHubOutwardSendTool(name string, known, readOnly bool) bool {
	norm := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), "-", "_")
	switch norm {
	case "mail_send", "imessage_send", "channel_reply", "larkx_reply", "a2a_send",
		"phone_notify", "notify_user", "outbound_doc_prepare",
		"lark_send", "lark_send_message", "lark_reply", "lark_post",
		"github_pr_create", "github_pr_comment", "github_pr_review", "github_pr_merge",
		"github_issue_create", "github_issue_comment", "github_merge_pr":
		return true
	}
	if known && !readOnly {
		for _, suffix := range []string{"_send", "_send_message", "_reply", "_post", "_comment", "_publish", "_email", "_notify", "_dm"} {
			if strings.HasSuffix(norm, suffix) {
				return true
			}
		}
	}
	return false
}

func isHubFileWriteTool(name string) bool {
	norm := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), "-", "_")
	switch norm {
	case "file_transfer", "browser_fetch_download", "kb_write", "kb_create", "kb_edit", "kb_delete", "note_write", "artifact_write":
		return true
	}
	return false
}

func isHubGitPushMergeTool(name string) bool {
	norm := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), "-", "_")
	switch norm {
	case "git_push", "git_merge", "github_pr_merge", "github_merge_pr", "github_merge_pull_request", "pr_merge":
		return true
	}
	return false
}

// ValidOwnerStep reports whether step is an allowed owner_step value for task_plan.
func ValidOwnerStep(step string) bool {
	switch step {
	case "", "money", "outward", "irreversible":
		return true
	}
	return false
}

// PickOwnerStep gives irreversible work priority across a batch of tasks, then uses the first declared step.
func PickOwnerStep(n int, stepAt func(int) string) string {
	step := ""
	for i := range n {
		cur := stepAt(i)
		if cur == "irreversible" {
			return "irreversible"
		}
		if step == "" {
			step = cur
		}
	}
	return step
}

// PlanCardSource maps an owner_step to the card ledger source key for a plan waiting on Start.
func PlanCardSource(step string) string {
	switch step {
	case "money":
		return "plan_money"
	case "outward":
		return "plan_outward"
	case "irreversible":
		return "plan_irreversible"
	}
	return "plan_waiting"
}

// ResolveSessionBoundary combines persisted launch constraints with any task-brief constraints
// into the strictest active boundary constraint set for a session.
func ResolveSessionBoundary(launchBC, briefBC *proto.BoundaryConstraints) *proto.BoundaryConstraints {
	return proto.MergeBoundaryConstraints(launchBC, briefBC)
}

// RefuseHubTool evaluates boundary constraints against a hub MCP call and returns the error
// text and true when the tool call must be blocked.
func RefuseHubTool(bc *proto.BoundaryConstraints, name string, args json.RawMessage, isConnector, known, readOnly bool) (string, bool) {
	if !bc.Active() {
		return "", false
	}
	denied, reason := EvaluateHubTool(bc, name, args, isConnector, known, readOnly)
	return reason, denied
}

// PlanAwaitsOwnerStart evaluates whether a leader/main-orchestrated plan's active tasks
// still require explicit owner Start confirmation.
func PlanAwaitsOwnerStart(orchestrates, confirmOutbound bool, activeCount int, taskHasGate func(int) bool, stepAt func(int) string) bool {
	if !orchestrates || confirmOutbound {
		return true
	}
	for i := range activeCount {
		if taskHasGate(i) {
			return true
		}
	}
	return PickOwnerStep(activeCount, stepAt) != ""
}

// IrreversibleEditChanged reports whether a Start edit attempted to change any protected field
// of an irreversible task plan, including its brief or structured boundary constraints.
func IrreversibleEditChanged(
	sameCore, sameWorkspace bool,
	beforeGoal, editGoal string,
	beforeDone, editDone []string,
	beforeBounds, editBounds []string,
	beforeBC, editBC *proto.BoundaryConstraints,
) bool {
	goal := strings.TrimSpace(editGoal)
	return !sameCore || !sameWorkspace ||
		(goal != "" && goal != beforeGoal) ||
		(editDone != nil && !slices.Equal(beforeDone, editDone)) ||
		(editBounds != nil && !slices.Equal(beforeBounds, editBounds)) ||
		(editBC != nil && !beforeBC.Equal(editBC))
}

// ErrContinued formats the refusal when a continuation targets a to-do that already has an open successor.
func ErrContinued(prev, succID, succTitle string) error {
	return fmt.Errorf("continues: %s is already carried on by to-do %s (%q), which is still open. Do not open a second "+
		"to-do for the same work: plan the task with todo_id %s (it runs on that to-do), or send its agent what is new "+
		"(agent_send)", prev, succID, succTitle, succID)
}

// ErrContinuationScopeChanged formats the refusal when a continuation's brief scope changed before Start.
func ErrContinuationScopeChanged(todoID string) error {
	return fmt.Errorf("the scope of %s changed or is unavailable; read its brief and plan the continuation again", todoID)
}
