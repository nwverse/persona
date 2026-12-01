package assistant

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
)

var reportedDeploymentCommit = lazyre.New(`\b[0-9a-fA-F]{40}\b`)
var reportedDeploymentRepository = lazyre.New(`\b[a-z0-9_.-]+/[a-z0-9_.-]+\b`)

// Only the already-supported local Persona deployment can be inferred. Other
// environments/repositories and ambiguous commits remain actionable reports.
func reportedDeploymentWait(text string) *parkDeployment {
	lower := strings.ToLower(text)
	if !reportedWaitIntent(text) || !strings.Contains(lower, "nwverse/persona") ||
		!containsAny(lower, []string{"local_hub", "local hub", "local deployment", "本机部署"}) || // i18n-ignore: literal Agent input.
		!containsAny(lower, []string{"contain", "包含"}) { // i18n-ignore: literal Agent input.
		return nil
	}
	// i18n-ignore: literal Agent own-work/negative-condition inputs.
	if closeoutOwnPRWork.MatchString(text) || containsAny(lower, []string{"i will deploy", "we will deploy", "i need to deploy", "we need to deploy", "等我", "待我", "由我", "我来", "not contain", "不包含", "remote_hub", "remote hub", "not local", "远端", "非本机", "approval", "permission", "owner decision", "user decision", "用户批准", "用户决定", "用户拍板"}) {
		return nil
	}
	if closeoutSource.MatchString(text) {
		return nil
	}
	repositories := reportedDeploymentRepository.FindAllString(lower, -1)
	if len(repositories) != 1 || repositories[0] != "nwverse/persona" {
		return nil
	}
	commits := reportedDeploymentCommit.FindAllString(lower, -1)
	if len(commits) != 1 {
		return nil
	}
	d := &parkDeployment{Environment: "local_hub", Repository: "nwverse/persona", Commit: commits[0]}
	if !d.valid() {
		return nil
	}
	return d
}

func runtimeDeploymentWait(w *assistantwire.TaskWaitState) *parkDeployment {
	if w == nil || w.WaitingOn != assistantwire.WaitExternal {
		return nil
	}
	d := reportedDeploymentWait(w.Reason)
	if d == nil || !strings.EqualFold(w.Target.Ref, d.Commit) {
		return nil
	}
	return d
}
