package acceptgap

import "testing"

func TestReviewCoveredRequiresCarrierCorrespondence(t *testing.T) {
	findings := "P1 auth token refresh race in auth.go"
	criteria := []string{"Unit tests pass"}
	if !ReviewCovered("Fix auth token refresh race", "todo_follow", "Follow up auth token refresh race", "", criteria, findings, "") {
		t.Fatal("matching follow-up and scope did not cover the review findings")
	}
	if ReviewCovered("Documentation polish", "todo_follow", "Update README documentation", "Polish examples", criteria, findings, "") {
		t.Fatal("unrelated follow-up must not cover the review findings")
	}
	if !ReviewCovered("", "todo_cover", "Carry auth token refresh race fix", "", criteria, findings, "") {
		t.Fatal("matching covered-by carrier text did not cover the review findings")
	}
	if ReviewCovered("", "todo_cover", "Update README documentation", "", criteria, findings, "") {
		t.Fatal("unrelated covered-by carrier must not cover the review findings")
	}
	if ReviewCovered("", "", "Follow up auth token refresh race", "", criteria, findings, "") {
		t.Fatal("empty carrier id must fail closed")
	}
	if ReviewCovered("Fix auth token refresh race", "todo_follow", "Follow up auth token refresh race", "", criteria, "", "") {
		t.Fatal("empty review text must fail closed")
	}
	if !ReviewCovered("Investigate review timeout", "todo_follow", "Review timeout follow-up", "", criteria, "", "Review timeout") {
		t.Fatal("failure text fallback did not cover a matching follow-up")
	}
	multi := "P1 auth token refresh race in auth.go\nP2 database migration rollback drill"
	if ReviewCovered("Fix auth token refresh race", "todo_follow", "Follow up auth token refresh race", "", criteria, multi, "") {
		t.Fatal("covering only one of several review findings must fail closed")
	}
	// A deferred scope that names the finding is not enough when the linked task itself carries unrelated work.
	if ReviewCovered("Fix auth token refresh race", "todo_follow", "Update README documentation", "Documentation polish", criteria, findings, "") {
		t.Fatal("scope matching the finding must not cover an unrelated carrier task")
	}
	if ReviewCovered("Investigate review timeout", "todo_follow", "Update README documentation", "", criteria, "", "Review timeout") {
		t.Fatal("scope matching the failure text must not cover an unrelated carrier task")
	}
	if ReviewCovered("Documentation polish", "todo_follow", "Follow up auth token refresh race", "", criteria, findings, "") {
		t.Fatal("matching carrier must not cover an unrelated deferred scope")
	}
	if !ReviewCovered("Fix auth token refresh race", "todo_follow", "Post-merge follow-up", "Complete auth token refresh race fix", criteria, findings, "") {
		t.Fatal("matching scope and carrier notes did not cover the review findings")
	}
	if !ReviewCovered("Fix auth token refresh race", "todo_follow", "Post-merge follow-up", "", []string{"Complete auth token refresh race fix"}, findings, "") {
		t.Fatal("matching scope and carrier done_when did not cover the review findings")
	}
	// Same shared words but a different work item: both scope and carrier must bind to the finding itself.
	sameWords := "Add integration tests for task acceptance"
	differentWork := "Add integration tests for task cancellation"
	if ReviewCovered(differentWork, "todo_follow", differentWork, "", criteria, sameWords, "") {
		t.Fatal("same shared words with a different work item must not cover the review finding")
	}
	if !ReviewCovered(sameWords, "todo_follow", sameWords, "", criteria, sameWords, "") {
		t.Fatal("exact work item must still cover the review finding")
	}
	// A carrier that drops the distinguishing finding word fails even when the scope matches.
	if ReviewCovered(sameWords, "todo_follow", differentWork, "", criteria, sameWords, "") {
		t.Fatal("carrier naming a different work item must not cover the review finding")
	}
}
