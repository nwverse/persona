package readtools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestThreadScanStopsBeforePublishingDriftOrIncompleteData(t *testing.T) {
	for _, kind := range []string{"revision", "identity", "pull", "base", "viewer", "author", "subject", "numbering", "duplicate", "state",
		"missing_indicator", "missing_comment", "wrong_repo", "changed_count", "cursor", "page_limit", "no_end", "malformed_id", "negative_line", "unsafe_path"} {
		t.Run(kind, func(t *testing.T) {
			calls := 0
			read := func(_ context.Context, _ string, vars map[string]any, target any) error {
				calls++
				row := threadSample(calls, "src/main.go", false, false, "private-me")
				page := discussionPage([]map[string]any{row}, true, 2, "cursor")
				repo := page["repository"].(map[string]any)
				pull := repo["pullRequest"].(map[string]any)
				connection := pull["reviewThreads"].(map[string]any)
				info := connection["pageInfo"].(map[string]any)
				if calls == 2 {
					info["hasNextPage"] = false
					switch kind {
					case "revision":
						pull["headRefOid"] = strings.Repeat("a", 40)
					case "identity":
						repo["id"] = "other"
					case "pull":
						pull["number"] = 20
					case "base":
						pull["baseRefOid"] = strings.Repeat("e", 40)
					case "viewer":
						page["viewer"].(map[string]any)["id"] = "other"
					case "author":
						pull["author"] = nil
					case "subject":
						row["subjectType"] = "UNKNOWN"
					case "numbering":
						row["opening"].(map[string]any)["totalCount"] = 0
					case "duplicate":
						row["id"] = "thread-1"
					case "state":
						pull["state"] = "MERGED"
					case "missing_indicator":
						delete(row, "isOutdated")
					case "missing_comment":
						row["latest"] = nil
					case "wrong_repo":
						repo["nameWithOwner"] = "other/project"
					case "changed_count":
						connection["totalCount"] = 3
					case "cursor":
						info["hasNextPage"] = true
					case "page_limit":
						connection["totalCount"] = discussionPages*discussionPageSize + 1
					case "no_end":
						delete(info, "hasNextPage")
					case "malformed_id":
						endpointSample(row, "opening")["fullDatabaseId"] = "5e9"
					case "negative_line":
						row["line"] = -1
					case "unsafe_path":
						row["path"] = "other/../private"
					}
				}
				return feedDiscussion(target, page)
			}
			text, err := ReviewDiscussions(t.Context(), discussionRaw(t, nil), validTestRepo, read, cleanFixtureText)
			if err == nil || text != "" || calls != 2 {
				t.Fatal(kind, err, text, calls)
			}
		})
	}
}

func TestRepeatedScanNoticesReplyOrResolutionWithStableCount(t *testing.T) {
	for _, kind := range []string{"resolution", "outdated", "head", "reply", "path", "minimized"} {
		n := 0
		read := func(_ context.Context, _ string, vars map[string]any, target any) error {
			n++
			row := threadSample(1, "sample.go", false, false, "private-me")
			page := discussionPage([]map[string]any{row}, false, 1, "")
			if n == 2 {
				switch kind {
				case "resolution":
					row["isResolved"] = true
				case "outdated":
					row["isOutdated"] = true
				case "head":
					page["repository"].(map[string]any)["pullRequest"].(map[string]any)["headRefOid"] = strings.Repeat("a", 40)
				case "reply":
					endpointSample(row, "latest")["id"] = "replacement"
				case "path":
					row["path"] = "second.go"
				case "minimized":
					endpointSample(row, "opening")["isMinimized"] = true
				}
			}
			return feedDiscussion(target, page)
		}
		if got, err := ReviewDiscussions(t.Context(), discussionRaw(t, nil), validTestRepo, read, cleanFixtureText); got != "" || !errors.Is(err, errDiscussionStale) {
			t.Fatal(kind, err)
		}
	}
}

func TestThreadReportBoundsEscapedRowsAtAWholeComment(t *testing.T) {
	var rows []map[string]any
	for i := 1; i <= discussionDetailSize; i++ {
		rows = append(rows, threadSample(i, strings.Repeat("&", 950)+fmt.Sprint(i), false, false, ""))
	}
	read := func(_ context.Context, query string, vars map[string]any, target any) error {
		return feedDiscussion(target, discussionPage(rows, false, len(rows), ""))
	}
	first := threadResult(t, map[string]any{"section": "all"}, read)
	if first.Next == 0 || first.Next >= len(rows) || first.Next != len(first.Rows) || first.Matches != len(rows) {
		t.Fatal(first.Next)
	}
	for _, row := range first.Rows {
		if len(row.Path) < 950 || !strings.Contains(row.Path, "&&&&") {
			t.Fatal("partial path")
		}
	}
}

func TestNoThreadScanForInvalidScope(t *testing.T) {
	noCall := func(context.Context, string, map[string]any, any) error {
		t.Fatal("unexpected GraphQL request")
		return nil
	}
	for _, extra := range []string{
		`"repo":"another"`, `"Repo":"other"`, `"number":3`, `"section":"unknown"`, `"section":"summary","include_excerpts":true`,
		`"section":"files","include_excerpts":true`, `"path":"a/../b"`, `"path":"/a"`, `"path":""`, `"offset":1`,
		`"revision":"wrong"`, `"section":null`, `"path":"a\u202e.js"`, `"include_excerpts":1`, `"offset":-1`, `"extra":true`,
	} {
		raw := json.RawMessage(`{"repo":"example-org/example-repo","number":17,` + extra + "}")
		if got, err := ReviewDiscussions(t.Context(), raw, validTestRepo, noCall, cleanFixtureText); got != "" || !errors.Is(err, errDiscussionInput) {
			t.Fatal(extra, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ReviewDiscussions(ctx, discussionRaw(t, nil), validTestRepo, noCall, cleanFixtureText); err != context.Canceled {
		t.Fatal(err)
	}
}
