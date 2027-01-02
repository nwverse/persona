package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/proto"
)

// sanitizeModelDeps is the node lookups sanitizePersistedModel performs.
type sanitizeModelDeps interface {
	ModelUnavailable(launcher, model string) bool
	ClaudeArg(launcher, model string) string
	AssistantAgent(ctx context.Context, launcher string) (string, error)
	ResolveClaudeArg(ctx context.Context, launcher, model string) (string, error)
	PersistedAvailable(ctx context.Context, launcher, model string, requireKnown bool) bool
	Logf(format string, args ...any)
}

// SanitizePersistedModel resets a persisted execution identity that would
// trap the conversation on a stale/unavailable/recovery-selected model. It
// mutates e in place, preserving the node-only execution fields the root holds.
func SanitizePersistedModel(d sanitizeModelDeps, ctx context.Context, id, launcher string, modelFromRecovery bool, recovery *proto.ModelRecovery, e *modelswitch.Execution, crossEngine, followsSetting bool, callerEffort string) {
	model := e.Model
	if model == "" {
		return
	}
	drop := func(reason string) {
		d.Logf("assistant %s: dropping persisted model %q on %s (%s); falling back to launcher default", id, model, launcher, reason)
		e.Model = ""
		e.Effort = callerEffort
		e.UseEffort = true
		e.Fingerprint = "launcher-default"
		e.PersistedModel = false
	}
	if !proto.ValidModelID(model) {
		drop("invalid model id")
		return
	}
	if d.ModelUnavailable(launcher, model) {
		drop("marked unavailable")
		return
	}
	if resolved := d.ClaudeArg(launcher, model); resolved != "" && resolved != model && d.ModelUnavailable(launcher, resolved) {
		drop("resolved model marked unavailable")
		return
	}
	if modelFromRecovery {
		drop("persisted from automatic recovery")
		return
	}
	if assistantrecovery.TargetsModel(recovery, model) {
		if !crossEngine && recovery.From != "" && recovery.From != model && proto.ValidModelID(recovery.From) && !d.ModelUnavailable(launcher, recovery.From) &&
			d.PersistedAvailable(ctx, launcher, recovery.From, false) {
			d.Logf("assistant %s: restoring configured model %q in place of recovery model %q on %s", id, recovery.From, model, launcher)
			e.Model = recovery.From
			return
		}
		drop("persisted from model recovery")
		return
	}
	if agent, err := d.AssistantAgent(ctx, launcher); err == nil && agent == "claude" {
		if _, err := d.ResolveClaudeArg(ctx, launcher, model); err != nil {
			drop("unresolved tier alias")
			return
		}
	}
	if !crossEngine {
		return
	}
	// The request's options belonged to a different engine, but the saved model may belong to the launcher we are
	// actually resuming on. For a session that follows global settings, require proof from that launcher before
	// reusing a saved model; an unknown legacy model still falls back to the launcher's default.
	if !d.PersistedAvailable(ctx, launcher, model, followsSetting) {
		drop("not in launcher configuration or catalog")
	}
}

// ResultKinds classifies the just-ended failed turn from the transcript
// meta the node read fresh.
func ResultKinds(resumes bool, text, kind string, gatewayQuota, taskExecution bool) []string {
	if resumes {
		return []string{proto.TurnErrorUsageLimit, assistantrecovery.RecordKind}
	}
	if text == "" {
		return nil // no failed turn written (yet): the words decide
	}
	if kind == proto.TurnErrorUsageLimit && gatewayQuota {
		if taskExecution {
			// Only strict tasks own a bounded same-model retry.
			return []string{proto.TurnErrorTransient, assistantrecovery.RecordKind}
		}
	}
	return []string{kind, assistantrecovery.RecordKind}
}

// ExecutionForModel keeps the requested effort when the fallback supports
// it, matching the model picker.
func ExecutionForModel(e modelswitch.Execution, list proto.LauncherModels, id string) modelswitch.Execution {
	e.Model = id
	e.Effort = assistantrecovery.NormalizeEffort(list, id, e.Effort)
	return e
}

// routeFailureDeps is the root state handleModelRouteFailureForced reads
// and mutates. It embeds the note/clear primitives so the same-package helpers
// can run without routing back through the root forwards.
type routeFailureDeps interface {
	routeNoteDeps
	Logf(format string, args ...any)
}

// staleModels is the record store's stale-model clear operation.
type staleModels interface {
	ClearStaleModel(id, launcher, badModel string) bool
}

// HandleRouteFailure clears a stale persisted/recovery-selected model on
// a model-not-found/route failure. The node supplies the process and state
// snapshot; this holds the predicates and branch order. unmark: the mark names the failed model too, and is to go.
func HandleRouteFailure(d routeFailureDeps, rows staleModels, id, launcher, model string, persisted, fromRecovery bool, st ModelSession) (unmark bool) {
	if model == "" {
		return false
	}
	staleRecovery := st.Found() && (st.ModelFromRecovery() ||
		(st.Recovery() != nil && st.Recovery().To == model && !assistantrecovery.IsOriginal(st.Recovery(), model)))
	if !persisted && !fromRecovery && !staleRecovery {
		return false
	}
	NoteRouteUnavailable(d, id, launcher, model)
	if rows.ClearStaleModel(id, launcher, model) {
		d.Logf("assistant %s: cleared stale persisted model %q on %s after model-route failure", id, model, launcher)
	}
	return st.Found() && st.Recovery() != nil && st.Recovery().To == model && !assistantrecovery.IsOriginal(st.Recovery(), model) && !st.Recovery().ChainExhausted
}

// routeNoteDeps is what NoteRouteUnavailable needs.
type routeNoteDeps interface {
	ClaudeArg(launcher, model string) string
	RouteUnavailable(id, launcher, model, resolved string)
}

// NoteRouteUnavailable records the model and its resolved gateway arg as
// unavailable and drops an active hold targeting that failing model.
func NoteRouteUnavailable(d routeNoteDeps, id, launcher, model string) {
	if launcher == "" || model == "" {
		return
	}
	d.RouteUnavailable(id, launcher, model, d.ClaudeArg(launcher, model))
}

// failureVerdictDeps supplies the protected-conversation predicate and the
// tool-search memory side effect during failure classification.
type failureVerdictDeps interface {
	Protected(id string) bool
	NoteToolSearchRefused(launcher, model, endpoint string) bool
}

// RecoveryVerdict classifies the turn against the process that ran it.
// Explicit adapters never enter automatic model recovery.
func (o *Owner) RecoveryVerdict(d failureVerdictDeps, p *Process, result string, failed bool, kinds []string) (assistantrecovery.Verdict, bool, bool) {
	s := p.StartedWith()
	if proto.IsExternalLauncher(s.Launcher) {
		return assistantrecovery.Verdict{}, true, false
	}
	unavailable := failed && assistantrecovery.ModelRouteUnavailable(result) && o.Recoveries().Switched(p.ID(), nil)
	asked, ran, _ := p.TurnAsked()
	return FailureVerdict(d, p.ID(), s.Launcher, p.RunningModel(), s.Endpoint, result, failed, unavailable, ProtectedExecution(ran), ran.Strict, s.ToolSearchOff, s.Agent, asked.ReplyModel, asked.RepliedAt, kinds)
}

// FailureVerdict classifies a failed turn and performs the tool-search
// memory write. stop is true when the caller must not enter the recovery
// chain (scheduler deferral, protected owner, or no recovery applies).
func FailureVerdict(d failureVerdictDeps, id, launcher, model, endpoint, result string, failed, unavailable, executionProtected, strict, toolSearchForceOff bool, agent, replyModel string, repliedAt time.Time, kinds []string) (assistantrecovery.Verdict, bool, bool) {
	v := assistantrecovery.ClassifyFailure(failed, strict, executionProtected, unavailable, toolSearchForceOff,
		d.Protected(id), agent, result, replyModel, repliedAt, time.Now(), assistantrecovery.AnsweredRecently, kinds)
	if v.DeferScheduler() {
		return v, true, false
	}
	remembered := false
	if v.ToolSearch() && d.NoteToolSearchRefused(launcher, model, endpoint) {
		remembered = true
	}
	if v.ProtectedStop() || v.Stop() {
		return v, true, remembered
	}
	return v, false, remembered
}
