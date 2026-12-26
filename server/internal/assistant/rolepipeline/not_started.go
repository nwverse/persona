package rolepipeline

import (
	"cmp"
	"errors"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// errStageNotStarted says a read-only stage was refused before anything started, because no Agent it may run on can be
// held to that. Its words say whether asking again can help.
var errStageNotStarted = errors.New("the stage did not start")

// notStartedKind is what err, a refusal to start a stage, is recorded as, and whether it is that the Agent chosen for the
// stage cannot be held to read-only.
func notStartedKind(err error) (kind string, notReadonly bool) {
	var none *assistantwire.NoReadonlyAgentError
	if errors.As(err, &none) {
		return assistantwire.RolePipelineNoReadonlyAgent, false
	}
	var cut *assistantwire.ReadonlySearchCutError // trying again may find another Agent
	var node *rpc.Error
	return assistantwire.RolePipelineStartRefused, !errors.As(err, &cut) && errors.As(err, &node) && node.Code == "readonly_unsupported"
}

// notStartedReason is the i18n key of what the owner reads for that; empty for a refusal nobody worded for them.
func notStartedReason(kind string, notReadonly bool) string {
	switch {
	case kind == assistantwire.RolePipelineNoReadonlyAgent:
		return "assistant-role_pipeline.reason_no_readonly_agent"
	case notReadonly:
		return "assistant-role_pipeline.reason_agent_not_readonly"
	}
	return ""
}

// refusedStart is a refusal to start a stage as its caller gets it: said for the person who asked (localizeRecoveryError
// puts it in their language), cause for everything else.
type refusedStart struct{ said, cause error }

func (e refusedStart) Error() string   { return e.cause.Error() }
func (e refusedStart) Unwrap() []error { return []error{e.said, e.cause} }

// refuseStart is err, which kept p's current stage from starting, with words for the owner when there are any.
func refuseStart(p *assistantwire.RolePipeline, err error, lang string) error {
	key := notStartedReason(notStartedKind(err))
	if key == "" {
		return err
	}
	stage, role := stageName(p)
	args := i18n.Args{"stage": stage, "role": cmp.Or(role, i18n.T(i18n.Lang(lang), "assistant-role_pipeline.role_agent"))}
	return refusedStart{said: localizedErr(errStageNotStarted, lang, key, args), cause: err}
}
