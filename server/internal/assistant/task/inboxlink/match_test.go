package inboxlink

import "testing"

func TestLinksAndNumbersNameOneTask(t *testing.T) {
	const pr, issue = "https://github.com/acme/app/pull/7", "https://github.com/acme/app/issues/8"
	links := map[string][]string{pr: {"a"}, issue: {"a", "b"}, "https://example.org/x": {"c"}}
	for _, c := range []struct {
		name             string
		urls             []string
		kind             string
		want             Match
		found, ambiguous bool
	}{
		{"nothing", []string{"https://example.org/y"}, "link", Match{}, false, false},
		{"a link takes its address's kind", []string{pr}, "link", Match{"a", pr, "pull_request"}, true, false},
		{"another link stays one", []string{"https://example.org/x"}, "link", Match{"c", "https://example.org/x", "link"}, true, false},
		{"two tasks", []string{pr, issue}, "link", Match{}, false, true},
	} {
		if m, found, ambiguous := ByLink(c.urls, links, c.kind); m != c.want || found != c.found || ambiguous != c.ambiguous {
			t.Errorf("%s: %+v %v %v", c.name, m, found, ambiguous)
		}
	}
	table := map[string][]string{"acme/app#7": {"a"}, "acme/app#8": {"a"}, "acme/app#0": {"z"}}
	// The issue address of number 7 stays as it came, though the table is of PRs.
	asIssue := "https://github.com/acme/app/issues/7"
	if m, found, _ := ByNumber(Numbers(nil, []string{asIssue}, []string{"acme/app#7"}), table, "pull_request"); !found || m != (Match{"a", asIssue, "issue"}) {
		t.Errorf("known address: %+v %v", m, found)
	}
	if m, found, _ := ByNumber(Numbers(nil, nil, []string{"acme/app#0", "acme/app#7"}), table, "pull_request"); !found || m != (Match{"a", pr, "pull_request"}) {
		t.Errorf("bare number: %+v %v", m, found)
	}
}
