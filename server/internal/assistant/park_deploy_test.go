package assistant

import (
	"strings"
	"testing"
	"time"
)

func TestParkDeploymentWakesOnlyOnServingCommitEvidence(t *testing.T) {
	t.Setenv("PERSONA_DEPLOY_ANCESTRY_REPO", "")
	s, _, task := newSupervisedService(t)
	holdDigest(s)
	commit := strings.Repeat("a", 40)
	before, after := strings.Repeat("b", 40), strings.Repeat("c", 40)
	hub := &runningHub{commit: before}
	s.deploy.hubBuild = hub.build
	s.deploy.forge = &fakeForge{sha: commit, contains: map[string]bool{before: false, after: true}}
	args := externalPRParkArgs("")
	evidence := args["evidence"].(map[string]any)
	delete(evidence, "pr_event")
	deployment := map[string]any{"environment": "local_hub", "repository": "nwverse/persona", "commit": commit[:8]}
	evidence["deploy_contains"] = deployment
	if _, err := reviewErr(s, task.ID, args); err == nil {
		t.Fatal("a short commit ID was accepted")
	}
	deployment["commit"] = commit
	if _, err := reviewErr(s, task.ID, args); err != nil {
		t.Fatal(err)
	}
	s.sweepDeploys(time.Now())
	if got := todoNow(s, task.ID); got.Supervision.State != reviewParked || pendingReviewSignal(s, task.ID) {
		t.Fatalf("a serving build without the commit woke its wait: %s", got.Supervision.State)
	}
	hub.deploy(after)
	s.sweepDeploys(time.Now())
	got := todoNow(s, task.ID)
	if got.DoneAt != nil || got.Supervision.State != reviewPending || !pendingReviewSignal(s, task.ID) {
		t.Fatalf("the running build should request acceptance review: %s", got.Supervision.State)
	}
	if detail := got.Supervision.parkDeploymentDetail(); !strings.Contains(detail, commit) || !strings.Contains(detail, after) {
		t.Fatalf("the persisted receipt lost its commit evidence: %q", detail)
	}
}
