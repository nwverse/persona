package taskapp

import (
	"fmt"
	"strings"
)

// NotMergedError refuses acceptance under delivery_gate=merged while pr is not merged yet.
func NotMergedError(taskID, pr string) error {
	return fmt.Errorf("task %s is not accepted: %s is not merged yet, and this task's delivery gate "+
		"keeps PR/Issue tasks open until the PR is merged and linked issues are closed. Keep it open: park it with "+
		"waiting_on external_event (evidence.kind=external_event, url=%s, pr_event=terminal) or waiting_on someone_else "+
		"(evidence.kind=merge_review) until merge, send what is missing to its agent (rework / agent_send), or cancel it "+
		"if the work is dropped. If nothing could be delivered at all, accept it with outcome cannot", taskID, pr, pr)
}

// IssueOpenError refuses acceptance while a linked issue is still open.
func IssueOpenError(taskID, issueURL, state string) error {
	st := strings.TrimSpace(state)
	if st == "" {
		st = "open"
	}
	return fmt.Errorf("task %s is not accepted: linked issue %s is still %s, and the delivery gate keeps PR/Issue "+
		"tasks open until linked issues are closed. Keep it open: park it with waiting_on external_event or someone_else "+
		"until the PR merges and closes the issue (or close the issue once verified), send what is missing to its agent "+
		"(rework / agent_send), or cancel it if the work is dropped. If nothing could be delivered at all, accept it with "+
		"outcome cannot. If the work is delivered and only the issue was left open (a follow-up PR merged without closing "+
		"it, or it is broader than this task), ask its maintainer to close it, or set that issue link's role to reference "+
		"with todo_repository_links_set and accept again: a reference issue is not checked", taskID, issueURL, st)
}

// NotLiveError refuses acceptance while pr is held at a deploy state.
func NotLiveError(taskID, pr, state string, cause error) error {
	why := map[string]string{
		"unmerged": "the PR is not merged",
		"out":      "the PR is merged but the running hub does not contain it yet",
		"not_in":   "the running hub's deployed commits do not name the PR",
		"unknown":  "whether the PR is merged and live could not be checked",
	}[state]
	if cause != nil {
		why += " (" + cause.Error() + ")"
	}
	return fmt.Errorf("task %s is not accepted: %s is not live: %s. This task's delivery gate requires a live result. "+
		"Keep it open: send what is missing to its agent (rework, or agent_send to merge and "+
		"deploy), park it with waiting_on external_event until the merge or deploy, or cancel it if the work is dropped. "+
		"If nothing could be delivered at all, accept it with outcome cannot", taskID, pr, why)
}
