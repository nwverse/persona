package rolepipeline

import (
	"cmp"
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// WorkerParams are the start parameters every stage Agent and review seat shares. A read-only stage on instructions
// alone names its mode. An enforced one names none, so the resolved launch supplies the legacy plan value beside
// enforce_readonly.
func WorkerParams(resolved assistantwire.ResolvedLaunchWire, readonlyRole bool, fit func() dispatchcap.TaskLauncher, key proto.StartIdempotencyKey) map[string]any {
	params := map[string]any{"cwd": resolved.Workdir}
	if key != "" {
		params["idempotency_key"] = key
	}
	if resolved.Capability == "readonly" {
		params["readonly"] = true
	}
	switch {
	case !resolved.PromptOnlyReadonly():
	case resolved.ReadonlyMode == assistantwire.ReadonlyModeInstructions:
		params["permission_mode"] = dispatchcap.ReviewMode(fit(), resolved.ReviewModeLimit)
	default:
		params["permission_mode"] = dispatchcap.PromptOnlyReadonlyMode(fit(), readonlyRole)
	}
	return params
}

// CheckResolvedWorker validates the resolved launch's legacy permission compatibility, replacement check, quota status, and node boundary.
func CheckResolvedWorker(d assistantwire.LaunchDraftInput, resolved *assistantwire.ResolvedLaunchWire, supportsMode func(string) bool, errPermChanged error, checkReplacement func() error, quotaBlocked bool, quotaNote string, bc *proto.BoundaryConstraints, requireBoundary func(*proto.BoundaryConstraints) error) error {
	if !d.ReadonlyWork && d.LegacyPermissionMode != "" && (resolved.EffectiveLegacyMode() != d.LegacyPermissionMode || !supportsMode(d.LegacyPermissionMode) || resolved.Capability == "readonly") {
		return errPermChanged
	}
	if checkReplacement != nil {
		if err := checkReplacement(); err != nil {
			return err
		}
	}
	if quotaBlocked {
		return errors.New(cmp.Or(quotaNote, "quota blocked"))
	}
	if bc.Active() {
		resolved.BoundaryConstraints = bc
		if requireBoundary != nil {
			return requireBoundary(bc)
		}
	}
	return nil
}

// ApplyWorkerExtras attaches the prompt, tab name, boundary constraints, and orchestrator config to WorkerParams.
func ApplyWorkerExtras(params map[string]any, resolved *assistantwire.ResolvedLaunchWire, prompt, tabName string, bc *proto.BoundaryConstraints, orch proto.OrchestratorConfig) {
	params["prompt"], params["tab_name"] = prompt, tabName
	if bc.Active() {
		resolved.BoundaryConstraints, params[proto.ParamBoundaryConstraints] = bc, bc
	}
	if orch != (proto.OrchestratorConfig{}) {
		params["orchestrator"] = orch
	}
}

// StageCarriesTaskContext reports whether a newly started role-pipeline stage worker should carry
// slim project background, task decisions, and handoff memory. Read-only stages, verdict/review/verify
// stages, and parallel verification seats receive only working rules (<persona-agent-notes>) to avoid
// narrative bias during review or verification.
func StageCarriesTaskContext(stage assistantwire.RolePipelineStage, resolved assistantwire.ResolvedLaunchWire, readonlyRole bool) bool {
	if stage.ReadOnly || stage.Contract.Verdict || len(stage.ParallelRoles) > 0 ||
		stage.Kind == assistantwire.RoleStageReview || stage.Kind == assistantwire.RoleStageVerify {
		return false
	}
	return resolved.Capability != "readonly" && !readonlyRole
}

// RunOnStarted invokes fn when a worker start succeeded with a non-empty session ID and enabled is true.
func RunOnStarted(sid string, err error, enabled bool, fn func()) {
	if err == nil && sid != "" && enabled && fn != nil {
		fn()
	}
}

// WorkerPrompt assembles a newly started role worker's initial prompt in canonical order:
// role instruction, optional non-review task context, and owner working rules (<persona-agent-notes>).
func WorkerPrompt(prompt string, stage assistantwire.RolePipelineStage, resolved assistantwire.ResolvedLaunchWire, readonlyRole bool,
	withRole func(agent, prompt string) string,
	background func(prompt string) string,
	withNotes func(prompt string) string,
) string {
	agent := cmp.Or(resolved.Agent, resolved.Runtime)
	if withRole != nil {
		prompt = withRole(agent, prompt)
	}
	if StageCarriesTaskContext(stage, resolved, readonlyRole) && background != nil {
		if bg := background(prompt); bg != "" {
			prompt = agentprompt.AppendSection(prompt, bg)
		}
	}
	if withNotes != nil {
		prompt = withNotes(prompt)
	}
	return prompt
}

// losesReadonlyGuard reports whether prior runs on instructions alone while next must be enforced: the owner turned
// the protection back on between two read-only stages, or the computer can hold a review now that it could not, and a
// running Agent cannot gain the guard.
func losesReadonlyGuard(prior, next assistantwire.ResolvedLaunchWire) bool {
	return prior.PromptOnlyReadonly() && next.EnforcesReadonly()
}

// limitReview keeps a review on instructions within the mode of the work it reviews, when that is on record.
func limitReview(h ManagerHost, p *assistantwire.RolePipeline, resolved assistantwire.ResolvedLaunchWire) assistantwire.ResolvedLaunchWire {
	if !resolved.PipelineReview {
		return resolved
	}
	if writer, ok := latestWriter(p); ok {
		if launch, ok := h.ResolvedLaunchFor(string(writer.MachineID), string(writer.SessionID)); ok {
			resolved.ReviewModeLimit = cmpOr(WriterMode(launch), resolved.ReviewModeLimit)
		}
	}
	return resolved
}

// startWorker starts a stage's Agent and says how it was started. A computer that finds only now that it cannot hold a
// review's Agent refuses before anything starts, so the same Agent is started once more under the same key, on its
// instructions. Any other answer, one that may have started it above all, stands.
func startWorker(ctx context.Context, h ManagerHost, todoID string, stage assistantwire.RolePipelineStage, resolved assistantwire.ResolvedLaunchWire, pick, worker any,
	prompt, title string, key proto.StartIdempotencyKey) (proto.Session, assistantwire.ResolvedLaunchWire, error) {
	c, err := h.StartWorker(ctx, todoID, stage, resolved, pick, worker, prompt, title, key)
	if next, again := relyOnInstructions(resolved, err); again && c.SessionID == "" {
		h.Logf("task %s: %s cannot be held to read-only on %s: its review runs on instructions", todoID, resolved.Runtime, resolved.Machine)
		resolved = next
		c, err = h.StartWorker(ctx, todoID, stage, resolved, pick, worker, prompt, title, key)
	}
	return c, resolved, err
}
