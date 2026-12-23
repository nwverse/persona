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
}
