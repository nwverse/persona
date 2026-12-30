package readtools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func cleanFixtureText(s string) string { return s }

const discussionRepo = "example-org/example-repo"

func commentSample(n int, login string) map[string]any {
	var author any
	if login != "" {
		author = map[string]any{"login": login}
	}
	stamp := time.Date(2028, 3, 1, 0, n, 0, 0, time.UTC).Format(time.RFC3339)
	return map[string]any{"id": fmt.Sprintf("note-%d", n), "fullDatabaseId": fmt.Sprint(int64(5000000000) + int64(n)),
		"author": author, "createdAt": stamp, "updatedAt": stamp, "isMinimized": false}
}

func threadSample(n int, path string, resolved, outdated bool, reply string) map[string]any {
	opener := commentSample(2*n, "private-reviewer")
	last := opener
	count := 1
	if reply != "" {
		count = 2
		last = commentSample(2*n+1, reply)
	}
	ends := func(node map[string]any) map[string]any {
		return map[string]any{"totalCount": count, "nodes": []any{node}}
	}
	return map[string]any{
		"id": fmt.Sprintf("thread-%d", n), "path": path, "isResolved": resolved, "isOutdated": outdated,
		"subjectType": "LINE", "diffSide": "RIGHT", "line": n + 1, "originalLine": n, "opening": ends(opener), "latest": ends(last),
	}
}

func discussionPage(rows []map[string]any, more bool, total int, cursor string) map[string]any {
	return map[string]any{
		"viewer": map[string]any{"id": "private-viewer-id", "login": "private-me"},
		"repository": map[string]any{"id": "repo-id", "nameWithOwner": discussionRepo,
			"pullRequest": map[string]any{
				"id": "pull-id", "number": 17, "state": "OPEN", "headRefOid": strings.Repeat("d", 40), "baseRefOid": strings.Repeat("c", 40),
				"author": map[string]any{"login": "private-author"},
				"reviewThreads": map[string]any{"totalCount": total, "nodes": rows,
					"pageInfo": map[string]any{"hasNextPage": more, "endCursor": cursor}},
			}},
	}
}

func discussionRaw(t *testing.T, fields map[string]any) json.RawMessage {
	t.Helper()
	in := map[string]any{"repo": discussionRepo, "number": 17}
	for key, value := range fields {
		in[key] = value
	}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func feedDiscussion(target any, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, target)
}

func TestThreadSummarySeparatesResolutionFromStaleLocationsAndReplies(t *testing.T) {
	rows := []map[string]any{
		threadSample(1, "private/path.go", false, false, ""),
		threadSample(2, "private/path.go", false, true, "private-author"),
		threadSample(3, "second.go", true, true, "private-me"),
		threadSample(4, "second.go", false, false, "private-me"),
	}
	rows[0]["subjectType"] = "FILE"
	delete(rows[0], "line")
	delete(rows[0], "originalLine")
	calls := 0
	read := func(_ context.Context, query string, vars map[string]any, target any) error {
		calls++
		if strings.Contains(query, "bodyText") || strings.Contains(query, "mutation") || vars["owner"] != "example-org" ||
			vars["name"] != "example-repo" || vars["number"] != 17 {
			t.Fatal(query, vars)
		}
		return feedDiscussion(target, discussionPage(rows, false, len(rows), ""))
	}
	text, err := ReviewDiscussions(t.Context(), discussionRaw(t, nil), validTestRepo, read, cleanFixtureText)
	if err != nil {
		t.Fatal(err)
	}
	var out discussionReport
	if json.Unmarshal([]byte(text), &out) != nil || calls != 2 || out.Totals.Threads != 4 || out.Totals.Unresolved != 3 ||
		out.Totals.CurrentOpen != 2 || out.Totals.OutdatedOpen != 1 || out.Totals.Resolved != 1 || out.Totals.FileLevel != 1 ||
		out.Totals.AuthorLast != 1 || out.Totals.ViewerLast != 2 || out.Totals.NoReplies != 1 || len(out.Rows) != 0 || len(out.Files) != 0 {
		t.Fatal(text, calls)
	}
	for _, secret := range []string{"private-", "private/", "second.go", "pull-id", "thread-", "note-", "500000000"} {
		if strings.Contains(text, secret) {
			t.Fatal("detail escaped into summary", secret)
		}
	}
}

func threadResult(t *testing.T, fields map[string]any, read ThreadQuery) discussionReport {
	t.Helper()
	text, err := ReviewDiscussions(t.Context(), discussionRaw(t, fields), validTestRepo, read, cleanFixtureText)
	if err != nil {
		t.Fatal(err)
	}
	var report discussionReport
	if len(text) > maxReviewAnswerBytes || json.Unmarshal([]byte(text), &report) != nil || strings.Contains(text, "private-me") ||
		strings.Contains(text, "private-author") || strings.Contains(text, "private-reviewer") {
		t.Fatal("unbounded or identifying result", text)
	}
	return report
}

func endpointSample(row map[string]any, alias string) map[string]any {
	return row[alias].(map[string]any)["nodes"].([]any)[0].(map[string]any)
}

func TestReviewThreadFilesAndReplyFiltersAreIndependent(t *testing.T) {
	rows := []map[string]any{
		threadSample(1, "a.go", false, true, "private-author"),
		threadSample(2, "b.go", false, false, ""),
		threadSample(3, "b.go", false, false, "private-me"),
		threadSample(4, "c.go", true, false, "private-me"),
		threadSample(5, "a.go", false, true, "other"),
	}
	endpointSample(rows[4], "latest")["author"] = nil
	read := func(_ context.Context, query string, vars map[string]any, out any) error {
		if query != discussionMetadataQuery {
			t.Fatal("unexpected excerpt request")
		}
		return feedDiscussion(out, discussionPage(rows, false, len(rows), ""))
	}
	files := threadResult(t, map[string]any{"section": "files"}, read)
	if len(files.Files) != 3 || files.Files[0].Path != "b.go" || files.Files[0].Counts.CurrentOpen != 2 ||
		files.Files[1].Path != "a.go" || files.Files[1].Counts.OutdatedOpen != 2 || files.Files[2].Counts.Resolved != 1 {
		t.Fatal(files)
	}
	for section, n := range map[string]int{"current": 2, "outdated": 2, "resolved": 1, "unresolved": 4, "all": 5,
		"author_last": 1, "other_last": 2, "my_last": 2, "unanswered": 1} {
		out := threadResult(t, map[string]any{"section": section}, read)
		if out.Matches != n || len(out.Rows) != n || out.Totals != files.Totals || out.Totals.UnknownLast != 1 {
			t.Fatal(section, out)
		}
	}
	filtered := threadResult(t, map[string]any{"path": "a.go", "section": "all"}, read)
	if filtered.Totals.Threads != 2 || !filtered.Filtered || filtered.Rows[0].Last.Role != "unknown" ||
		filtered.Rows[1].Last.Role != "pull_author" || !filtered.Rows[1].Outdated || filtered.Rows[1].Resolved ||
		filtered.Rows[1].Opening.Number != "5000000002" || !strings.HasSuffix(filtered.Rows[1].Link, "/pull/17#discussion_r5000000002") {
		t.Fatal(filtered)
	}
	if missing := threadResult(t, map[string]any{"path": "A.go", "section": "all"}, read); missing.Matches != 0 || missing.Totals.Threads != 0 {
		t.Fatal(missing)
	}
}

func TestOnlyVisibleEndpointsOnTheSelectedPageCanReturnExcerpts(t *testing.T) {
	rows := []map[string]any{
		threadSample(1, "inactive.go", true, false, "private-me"),
		threadSample(2, "current.go", false, false, "private-author"),
		threadSample(3, "current.go", false, false, ""),
	}
	endpointSample(rows[1], "opening")["isMinimized"] = true
	calls := 0
	read := func(_ context.Context, query string, vars map[string]any, target any) error {
		calls++
		page := discussionPage(rows, false, 3, "")
		if query == discussionMetadataQuery {
			return feedDiscussion(target, page)
		}
		if query != discussionExcerptQuery || !slices.Equal(vars["ids"].([]string), []string{"note-6", "note-5"}) {
			t.Fatal("requested hidden or unselected endpoint", query, vars)
		}
		opening, last := commentSample(6, "private-reviewer"), commentSample(5, "private-author")
		opening["bodyText"] = "One\n  two\u202ethree"
		last["bodyText"] = strings.Repeat("é", 241)
		return feedDiscussion(target, map[string]any{"viewer": page["viewer"], "nodes": []any{last, opening}})
	}
	out := threadResult(t, map[string]any{"section": "unresolved", "include_excerpts": true}, read)
	if calls != 3 || out.Rows[0].Opening.Excerpt != "One two three" || out.Rows[0].Last != nil ||
		!out.Rows[1].Opening.Minimized || out.Rows[1].Opening.Excerpt != "" ||
		out.Rows[1].Last.Excerpt != strings.Repeat("é", 240) || !out.Rows[1].Last.Clipped {
		t.Fatal(out)
	}
	for _, kind := range []string{"edited", "hidden", "unknown", "missing", "duplicated", "account"} {
		broken := func(_ context.Context, query string, vars map[string]any, target any) error {
			page := discussionPage(rows, false, 3, "")
			if query == discussionMetadataQuery {
				return feedDiscussion(target, page)
			}
			note := commentSample(6, "private-reviewer")
			last := commentSample(5, "private-author")
			note["bodyText"], last["bodyText"] = "sensitive one", "sensitive two"
			switch kind {
			case "edited":
				note["updatedAt"] = "2028-04-01T00:00:00Z"
			case "hidden":
				note["isMinimized"] = true
			case "unknown":
				note["id"] = "foreign-note"
			case "missing":
				delete(note, "bodyText")
			case "duplicated":
				note = last
			case "account":
				page["viewer"].(map[string]any)["id"] = "other-user"
			}
			return feedDiscussion(target, map[string]any{"viewer": page["viewer"], "nodes": []any{note, last}})
		}
		args := discussionRaw(t, map[string]any{"section": "current", "include_excerpts": true})
		if text, err := ReviewDiscussions(t.Context(), args, validTestRepo, broken, cleanFixtureText); !errors.Is(err, errDiscussionStale) || text != "" {
			t.Fatal(kind, text, err)
		}
	}
}

func TestThreadPaginationPinsEveryPageAndRejectsChangedScope(t *testing.T) {
	var rows []map[string]any
	for i := 1; i <= discussionDetailSize+3; i++ {
		rows = append(rows, threadSample(i, "one.go", false, false, "private-author"))
	}
	var cursors []any
	read := func(_ context.Context, query string, vars map[string]any, target any) error {
		cursors = append(cursors, vars["after"])
		if vars["after"] == nil {
			return feedDiscussion(target, discussionPage(rows[:4], true, len(rows), "next"))
		}
		if vars["after"] != "next" {
			t.Fatal(vars)
		}
		return feedDiscussion(target, discussionPage(rows[4:], false, len(rows), ""))
	}
	first := threadResult(t, map[string]any{"section": "current"}, read)
	if first.Next != discussionDetailSize || first.Matches != len(rows) || len(first.Rows) != discussionDetailSize ||
		!reflect.DeepEqual(cursors, []any{nil, "next", nil, "next"}) {
		t.Fatal(first, cursors)
	}
	next := map[string]any{"section": "current", "offset": first.Next, "revision": first.Revision}
	second := threadResult(t, next, read)
	if second.Next != 0 || len(second.Rows) != 3 || second.Revision != first.Revision || second.Totals != first.Totals ||
		second.Rows[0].Opening.Number == first.Rows[0].Opening.Number {
		t.Fatal(second)
	}
	for _, changed := range []map[string]any{
		{"section": "all", "offset": first.Next, "revision": first.Revision},
		{"section": "current", "path": "one.go", "offset": first.Next, "revision": first.Revision},
		{"section": "current", "include_excerpts": true, "offset": first.Next, "revision": first.Revision},
	} {
		if got, err := ReviewDiscussions(t.Context(), discussionRaw(t, changed), validTestRepo, read, cleanFixtureText); got != "" || !errors.Is(err, errDiscussionStale) {
			t.Fatal(changed, err)
		}
	}
	// Edit one endpoint outside the next page without altering the count.
	endpointSample(rows[len(rows)-1], "latest")["updatedAt"] = "2028-04-01T00:00:00Z"
	if got, err := ReviewDiscussions(t.Context(), discussionRaw(t, next), validTestRepo, read, cleanFixtureText); got != "" || !errors.Is(err, errDiscussionStale) {
		t.Fatal(err)
	}
}
