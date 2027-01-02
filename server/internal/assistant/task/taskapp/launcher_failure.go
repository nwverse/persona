package taskapp

import (
	"errors"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// LauncherSpecificFailure: err is a failed start that another launcher on the same computer may not have: the
// terminal could not run the launcher (launcher_missing), the computer does not have the one the plan named, its health
// record kept it off a fixed computer, it takes no plan mode where the start needs one, or its error reads as its key,
// its model route or its subscription's limit. A computer that is offline or a link that dropped is not the launcher's,
// nor is Claude Code missing (every Claude Code launcher needs it), nor the request's own refusal.
func LauncherSpecificFailure(err error) bool {
	if err == nil || TransientStartErr(err) || models.StartRefused(err) || models.StartStalled(err) {
		return false
	}
	var re *rpc.Error
	if errors.As(err, &re) && re.Code == proto.CodeLauncherMissing {
		return true
	}
	var m *i18n.Message
	if errors.As(err, &m) && (m.Key == "assistant-tasks.fixed_launcher_unhealthy" || m.Key == "assistant-tasks.launcher_not_on_machine" || m.Key == "assistant-tasks.plan_mode_required") {
		return true
	}
	kind := models.CodedLauncherErrorKind(err)
	codedKind := kind != ""
	if kind == "" {
		kind = models.ClassifyLauncherError(err.Error())
	}
	switch kind {
	case models.ErrKindAuth, models.ErrKindModelRoute, models.ErrKindUsageLimit:
		return true
	case models.ErrKindTimeout:
		// A node-coded timeout for one launcher's registration (agy_start_timeout, #24107) means that launcher or
		// its runtime failed on this computer and another launcher may work; the code names the class. A timeout
		// guessed from generic wait words stays on the transient/unknown retry paths and does not suggest a switch.
		if codedKind {
			return true
		}
	}
	return false
}

// modelRouteFailure: err is a start its launcher refused for the model it was given (errKindModelRoute).
func modelRouteFailure(err error) bool {
	kind := models.CodedLauncherErrorKind(err)
	if kind == "" {
		kind = models.ClassifyLauncherError(err.Error())
	}
	return kind == models.ErrKindModelRoute
}

// LaunchersToTry is what a start that failed with err can use instead, at most limit: alternatives, and first the
// launcher that ran when only its model did not ("Unknown model ID"). It can start with its own default model.
func LaunchersToTry(err error, alternatives []string, ran func() string, limit int) []string {
	if !modelRouteFailure(err) {
		return alternatives
	}
	if failed := ran(); failed != "" && !slices.Contains(alternatives, failed) {
		alternatives = append([]string{failed}, alternatives...)
		alternatives = alternatives[:min(len(alternatives), limit)]
	}
	return alternatives
}

// LaunchersNodeNamed are the launchers, at most limit, a computer that could not hold a read-only start named instead:
// only the node can inspect the permission flags on local shell launchers.
func LaunchersNodeNamed(readonly bool, code, launchers string, limit int) []string {
	if !readonly || code != "readonly_unsupported" || launchers == "" {
		return nil
	}
	names := strings.Split(launchers, ",")
	return names[:min(len(names), limit)]
}
