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

// notStartedKind is what err, a refusal to start a stage, is recorded as.
func notStartedKind(err error) string {
	var none *assistantwire.NoReadonlyAgentError
	var cut *assistantwire.ReadonlySearchCutError
	var node *rpc.Error
	switch {
	case errors.As(err, &none):
		return assistantwire.RolePipelineNoReadonlyAgent
	case errors.As(err, &cut):
		return assistantwire.RolePipelineStartRefused // trying again may find another Agent
	case errors.As(err, &node) && node.Code == "readonly_unsupported":
		return assistantwire.RolePipelineAgentNotReadonly
	}
	return assistantwire.RolePipelineStartRefused
}

// notStartedReason is the i18n key of what the owner reads for kind; empty for a refusal nobody worded for them.
func notStartedReason(kind string) string {
	switch kind {
	case assistantwire.RolePipelineNoReadonlyAgent:
		return "assistant-role_pipeline.reason_no_readonly_agent"
	case assistantwire.RolePipelineAgentNotReadonly:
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
