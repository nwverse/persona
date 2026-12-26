package rolepipeline

import (
	"cmp"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// errStageNotStarted says a stage's Agent was refused before anything started, for a reason that stays until somebody
// changes something: asking again gives the same answer.
var errStageNotStarted = errors.New("the stage did not start")

// notStartedKind is what err, a refusal to start a stage, is recorded as.
func notStartedKind(err error) string {
	var none *assistantwire.NoReadonlyAgentError
	var node *rpc.Error
	var launch *assistantwire.LaunchRefusalError
	switch {
	case errors.As(err, &none):
		return assistantwire.RolePipelineNoReadonlyAgent
	case errors.As(err, &node) && node.Code == "readonly_unsupported":
		return assistantwire.RolePipelineAgentNotReadonly
	case errors.As(err, &launch) && launch.Message != "":
		return assistantwire.RolePipelineLaunchRefused
	}
	return assistantwire.RolePipelineStartRefused
}

// notStartedReason is what the owner reads for kind, with reason put in where its words say why. The key is empty for a
// failure nobody worded for them, such as a time limit.
func notStartedReason(kind, why string) (key, reason string) {
	switch kind {
	case assistantwire.RolePipelineNoReadonlyAgent:
		return "assistant-role_pipeline.reason_no_readonly_agent", ""
	case assistantwire.RolePipelineAgentNotReadonly:
		return "assistant-role_pipeline.reason_agent_not_readonly", ""
	case assistantwire.RolePipelineLaunchRefused:
		return "assistant-role_pipeline.reason_launch_refused", strings.TrimRight(strings.TrimSpace(why), ".。")
	}
	return "", ""
}

// refusedStart is a refusal to start a stage as its caller gets it: said for the person who asked (localizeRecoveryError
// puts it in their language), cause for everything else.
type refusedStart struct{ said, cause error }

func (e refusedStart) Error() string   { return e.cause.Error() }
func (e refusedStart) Unwrap() []error { return []error{e.said, e.cause} }

// refuseStart is err, which kept p's current stage from starting, with words for the owner when there are any.
func refuseStart(p *assistantwire.RolePipeline, err error, lang string) error {
	key, reason := notStartedReason(notStartedKind(err), err.Error())
	if key == "" {
		return err
	}
	stage, role := stageName(p)
	args := i18n.Args{"stage": stage, "role": cmp.Or(role, i18n.T(i18n.Lang(lang), "assistant-role_pipeline.role_agent")), "reason": reason}
	return refusedStart{said: localizedErr(errStageNotStarted, lang, key, args), cause: err}
}
