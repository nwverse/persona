package repository

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// CodebaseReview reads the GitLab-shaped v4 route with the X-Code-User-JWT header, maps opened/locked/closed/merged,
// keeps the head SHA, and rejects an answer that names another merge request.
func TestCodebaseReview(t *testing.T) {
	const mr = "https://codebase.example.test/group/sub/project/merge_requests/17"
	const headSHA = "0123456789abcdef0123456789abcdef01234567"
	id, link, err := ParseTaskLink(mr)
	if err != nil || id.Provider != Generic {
		t.Fatalf("%+v %v", id, err)
	}
	if id.Path != "group/sub/project" {
		t.Fatalf("multi-level namespace path = %q", id.Path)
	}
	answer := func(state, extra string) string {
		return `{"iid":17,"state":"` + state + `","web_url":"` + mr + `","sha":"` + headSHA + `"` + extra + `}`
	}
	terminalAt := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	for _, tc := range []struct {
		name, body, token, want, code string
		status                        int
		terminalAt                    time.Time
		draft, draftKnown             bool
	}{
		{name: "open", body: answer("opened", ""), want: ReviewOpen},
		{name: "open draft flag", body: answer("opened", `,"draft":true`), want: ReviewOpen, draft: true, draftKnown: true},
		{name: "work in progress", body: answer("opened", `,"work_in_progress":true`), want: ReviewOpen, draft: true, draftKnown: true},
		{name: "locked is open", body: answer("locked", ""), want: ReviewOpen},
		{name: "closed", body: answer("closed", `,"closed_at":"2026-01-02T03:04:05Z"`), want: ReviewClosed, terminalAt: terminalAt},
		{name: "merged", body: answer("merged", `,"merge_commit_sha":"fedcba9876543210fedcba9876543210fedcba98","merged_at":"2026-01-02T03:04:05Z"`),
			want: ReviewMerged, token: "jwt-token", terminalAt: terminalAt},
		{name: "merged by squash", body: answer("merged", `,"merge_commit_sha":null,"squash_commit_sha":"abcdef0123456789abcdef0123456789abcdef01"`), want: ReviewMerged},
		{name: "unknown state", body: answer("draft", ""), code: "inconclusive"},
		{name: "another merge request", body: `{"iid":18,"state":"merged","web_url":"https://codebase.example.test/group/sub/project/merge_requests/18"}`, code: "inconclusive"},
		{name: "another project", body: `{"iid":17,"state":"merged","web_url":"https://codebase.example.test/group/other/merge_requests/17"}`, code: "inconclusive"},
		{name: "hidden or missing", status: 404, body: `{"message":"not found"}`, code: "unavailable"},
		{name: "bad token", status: 401, body: `{"message":"unauthorized"}`, token: "stale", code: "authentication"},
		{name: "rate limited", status: 429, body: `{}`, code: "rate_limited"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Checker{transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if wantURL := "https://codebase.example.test/api/v4/projects/group%2Fsub%2Fproject/merge_requests/17"; req.URL.String() != wantURL {
					t.Errorf("asked %s, want %s", req.URL, wantURL)
				}
				if got := req.Header.Get("X-Code-User-JWT"); got != tc.token {
					t.Errorf("X-Code-User-JWT = %q, want %q", got, tc.token)
				}
				if got := req.Header.Get("Private-Token"); got != "" {
					t.Errorf("Private-Token = %q, want empty", got)
				}
				status := tc.status
				if status == 0 {
					status = 200
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
					Body: io.NopCloser(strings.NewReader(tc.body)), Request: req}, nil
			})}
			got, err := c.CodebaseReview(context.Background(), id, link, tc.token)
			var ce *CheckError
			switch {
			case tc.code != "":
				if !errors.As(err, &ce) || ce.Code != tc.code {
					t.Fatalf("%+v %v, want %s", got, err, tc.code)
				}
			case err != nil || got.State != tc.want || got.Draft != tc.draft || got.DraftKnown != tc.draftKnown || got.HeadSHA != headSHA:
				t.Fatalf("%+v %v, want state %s draft %v/%v head %s", got, err, tc.want, tc.draft, tc.draftKnown, headSHA)
			case tc.want == ReviewMerged && got.MergeCommit == "":
				t.Fatalf("merged without its commit: %+v", got)
			case !got.TerminalAt.Equal(tc.terminalAt):
				t.Fatalf("terminal time %v, want %v", got.TerminalAt, tc.terminalAt)
			}
		})
	}
}

// Only a generic pull_request link is read; a gitlab-provider link or an issue is refused before the transport.
func TestCodebaseReviewRefusesOtherLinks(t *testing.T) {
	c := Checker{transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("asked")
		return nil, nil
	})}
	ctx := context.Background()
	// A /-/merge_requests link parses as the gitlab provider, which CodebaseReview does not claim.
	id, link, err := ParseTaskLink("https://codebase.example.test/group/project/-/merge_requests/17")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CodebaseReview(ctx, id, link, ""); err == nil {
		t.Fatal("a gitlab-provider link must not be read by CodebaseReview")
	}
	// An issue link is not a pull request even on the generic provider.
	id, link, err = ParseTaskLink("https://codebase.example.test/group/project/issues/17")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CodebaseReview(ctx, id, link, ""); err == nil {
		t.Fatal("an issue link must not be read as a merge request")
	}
}
