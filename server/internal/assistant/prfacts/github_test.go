package prfacts_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/prfacts"
)

func httpGetter(srv *httptest.Server) prfacts.Getter {
	return func(ctx context.Context, path string, out any) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path, nil)
		if err != nil {
			return err
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("status %d", resp.StatusCode)
		}
		return json.NewDecoder(resp.Body).Decode(out)
	}
}

func TestReadGitHubPRStatusBlockersAndMergeTime(t *testing.T) {
	wantMerged := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	for _, tc := range []struct {
		name, pr, reviews, statuses, runs string
		wantTitle, wantHead, wantState    string
		wantDraft, wantConflicts          bool
		wantReview, wantChecks            string
		wantMergedAt                      *time.Time
	}{
		{
			name:    "ready with review, checks and conflicts",
			pr:      `{"state":"open","draft":false,"mergeable_state":"dirty","head":{"sha":"head"},"requested_reviewers":[{}]}`,
			reviews: `[]`, statuses: `{"state":"success","total_count":1}`,
			runs:     `{"total_count":2,"check_runs":[{"status":"completed","conclusion":"failure"},{"status":"in_progress"}]}`,
			wantHead: "head", wantState: "open", wantReview: "required", wantChecks: "failure", wantConflicts: true,
		},
		{
			name: "explicitly unmergeable", pr: `{"state":"open","mergeable":false,"head":{"sha":"head"}}`,
			reviews: `[]`, statuses: `{"total_count":0}`, runs: `{"check_runs":[]}`,
			wantHead: "head", wantState: "open", wantReview: "pending", wantChecks: "none", wantConflicts: true,
		},
		{
			name: "mergeability not computed", pr: `{"state":"open","mergeable":null,"mergeable_state":"unknown","head":{"sha":"head"}}`,
			reviews: `[]`, statuses: `{"total_count":0}`, runs: `{"check_runs":[]}`,
			wantHead: "head", wantState: "open", wantReview: "pending", wantChecks: "none",
		},
		{
			name: "blocked without conflicts", pr: `{"state":"open","mergeable":true,"mergeable_state":"blocked","head":{"sha":"head"}}`,
			reviews: `[]`, statuses: `{"total_count":0}`, runs: `{"check_runs":[]}`,
			wantHead: "head", wantState: "open", wantReview: "pending", wantChecks: "none",
		},
		{
			name:     "latest review per reviewer",
			pr:       `{"state":"open","head":{"sha":"head"}}`,
			reviews:  `[{"user":{"login":"reviewer"},"state":"CHANGES_REQUESTED"},{"user":{"login":"reviewer"},"state":"APPROVED"}]`,
			statuses: `{"state":"pending","total_count":0}`,
			runs:     `{"total_count":1,"check_runs":[{"status":"completed","conclusion":"neutral"}]}`,
			wantHead: "head", wantState: "open", wantReview: "approved", wantChecks: "success",
		},
		{
			name:     "draft with requested changes",
			pr:       `{"state":"open","draft":true,"head":{"sha":"head"}}`,
			reviews:  `[{"user":{"login":"reviewer"},"state":"CHANGES_REQUESTED"}]`,
			statuses: `{"state":"pending","total_count":1}`, runs: `{"check_runs":[]}`,
			wantHead: "head", wantState: "open", wantDraft: true, wantReview: "changes_requested", wantChecks: "pending",
		},
		{
			name: "merged needs no commit endpoints", pr: `{"state":"closed","merged":true,"title":"Improve search","merged_at":"2026-03-04T13:06:07+08:00"}`,
			wantTitle: "Improve search", wantState: "merged", wantReview: "pending", wantChecks: "none", wantMergedAt: &wantMerged,
		},
		{
			name: "closed without merge", pr: `{"state":"closed","merged":false,"closed_at":"2026-03-04T13:06:08+08:00"}`,
			wantState: "closed", wantReview: "pending", wantChecks: "none",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pullReads atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body string
				switch r.URL.RequestURI() {
				case "/repos/example/app/pulls/12":
					pullReads.Add(1)
					body = tc.pr
				case "/repos/example/app/pulls/12/reviews?per_page=100":
					body = tc.reviews
				case "/repos/example/app/commits/head/status":
					body = tc.statuses
				case "/repos/example/app/commits/head/check-runs?per_page=100&filter=latest":
					body = tc.runs
				default:
					t.Errorf("unexpected request: %s", r.URL)
					http.Error(w, "unexpected", http.StatusNotFound)
					return
				}
				_, _ = fmt.Fprint(w, body)
			}))
			defer srv.Close()
			got, _, err := prfacts.ReadGitHubPRStatus(context.Background(), httpGetter(srv), "example/app", 12, false)
			if err != nil {
				t.Fatalf("ReadGitHubPRStatus: %v", err)
			}
			if count := pullReads.Load(); count != 1 {
				t.Fatalf("read pull request %d times, want once", count)
			}
			if (got.CurrentHeadReviewed() != nil) != (tc.wantState == "open") {
				t.Fatalf("current-head review observation mismatch: %v", got.CurrentHeadReviewed())
			}
			if got.Title() != tc.wantTitle || got.HeadOID() != tc.wantHead || got.State() != tc.wantState ||
				got.Draft() != tc.wantDraft || got.Review() != tc.wantReview || got.Checks() != tc.wantChecks || got.Conflicts() != tc.wantConflicts {
				t.Fatalf("got status %+v, mismatch", got)
			}
			if (got.MergedAt() == nil) != (tc.wantMergedAt == nil) || (got.MergedAt() != nil && !got.MergedAt().Equal(*tc.wantMergedAt)) {
				t.Fatalf("merged_at = %v, want %v", got.MergedAt(), tc.wantMergedAt)
			}
		})
	}
}

func TestPRReviewWakeForgeEvidence(t *testing.T) {
	type reviewRow struct {
		State       string `json:"state"`
		CommitID    string `json:"commit_id,omitempty"`
		SubmittedAt string `json:"submitted_at,omitempty"`
		User        struct {
			Login string `json:"login,omitempty"`
		} `json:"user"`
	}
	makeReview := func(login, state, commit, at string) reviewRow {
		r := reviewRow{State: state, CommitID: commit, SubmittedAt: at}
		r.User.Login = login
		return r
	}
	marshalReviews := func(t *testing.T, rows []reviewRow) string {
		t.Helper()
		b, err := json.Marshal(rows)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	const (
		head = "abc123"
		t1   = "2026-11-17T01:02:03Z"
		t2   = "2026-11-17T02:03:04Z"
		t3   = "2026-11-17T03:04:05Z"
	)
	cases := []struct {
		name          string
		reviews       func(*testing.T) string
		secondPage    string
		wantPageError bool
		wantAt        string
		wantReview    string
	}{
		{
			name: "current head active request",
			reviews: func(t *testing.T) string {
				return marshalReviews(t, []reviewRow{makeReview("reviewer-a", "CHANGES_REQUESTED", head, t1)})
			},
			wantAt:     t1,
			wantReview: "changes_requested",
		},
		{
			name: "latest active request across reviewers",
			reviews: func(t *testing.T) string {
				return marshalReviews(t, []reviewRow{
					makeReview("reviewer-a", "CHANGES_REQUESTED", head, t1),
					makeReview("reviewer-b", "CHANGES_REQUESTED", head, t3),
					makeReview("reviewer-c", "CHANGES_REQUESTED", head, t2),
				})
			},
			wantAt:     t3,
			wantReview: "changes_requested",
		},
		{
			name: "later approval clears request",
			reviews: func(t *testing.T) string {
				return marshalReviews(t, []reviewRow{
					makeReview("reviewer-a", "CHANGES_REQUESTED", head, t1),
					makeReview("reviewer-a", "APPROVED", head, t2),
				})
			},
			wantReview: "approved",
		},
		{
			name: "later dismissal clears request",
			reviews: func(t *testing.T) string {
				return marshalReviews(t, []reviewRow{
					makeReview("reviewer-a", "CHANGES_REQUESTED", head, t1),
					makeReview("reviewer-a", "DISMISSED", head, t2),
				})
			},
			wantReview: "pending",
		},
		{
			name: "old head request has no wake time",
			reviews: func(t *testing.T) string {
				return marshalReviews(t, []reviewRow{makeReview("reviewer-a", "CHANGES_REQUESTED", "oldhead", t1)})
			},
			wantReview: "changes_requested",
		},
		{
			name: "missing commit has no wake time",
			reviews: func(t *testing.T) string {
				return marshalReviews(t, []reviewRow{makeReview("reviewer-a", "CHANGES_REQUESTED", "", t1)})
			},
			wantReview: "changes_requested",
		},
		{
			name: "missing submission time has no wake time",
			reviews: func(t *testing.T) string {
				return marshalReviews(t, []reviewRow{makeReview("reviewer-a", "CHANGES_REQUESTED", head, "")})
			},
			wantReview: "changes_requested",
		},
		{
			name: "missing login has no wake time",
			reviews: func(t *testing.T) string {
				return marshalReviews(t, []reviewRow{makeReview("", "CHANGES_REQUESTED", head, t1)})
			},
			wantReview: "changes_requested",
		},
		{
			name: "blank login has no wake time",
			reviews: func(t *testing.T) string {
				return marshalReviews(t, []reviewRow{makeReview("  \t", "CHANGES_REQUESTED", head, t1)})
			},
			wantReview: "changes_requested",
		},
		{
			name: "commented does not clear active request",
			reviews: func(t *testing.T) string {
				return marshalReviews(t, []reviewRow{
					makeReview("reviewer-a", "CHANGES_REQUESTED", head, t1),
					makeReview("reviewer-a", "COMMENTED", head, t2),
				})
			},
			wantAt:     t1,
			wantReview: "changes_requested",
		},
		{
			name: "later approval clears a request on the first page",
			reviews: func(t *testing.T) string {
				rows := make([]reviewRow, 100)
				for i := range rows {
					rows[i] = makeReview("reviewer-a", "COMMENTED", head, t1)
				}
				rows[0] = makeReview("reviewer-a", "CHANGES_REQUESTED", head, t1)
				return marshalReviews(t, rows)
			},
			secondPage: `[{"user":{"login":"reviewer-a"},"state":"APPROVED","commit_id":"abc123","submitted_at":"2026-11-17T03:04:05Z"}]`,
			wantReview: "approved",
		},
		{
			name: "incomplete list provides no verdict",
			reviews: func(t *testing.T) string {
				rows := make([]reviewRow, 100)
				rows[0] = makeReview("reviewer-a", "APPROVED", head, t1)
				return marshalReviews(t, rows)
			},
			wantPageError: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reviews := tc.reviews(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body string
				switch r.URL.RequestURI() {
				case "/repos/example/app/pulls/12":
					body = `{"state":"open","head":{"sha":"` + head + `"}}`
				case "/repos/example/app/pulls/12/reviews?per_page=100":
					body = reviews
				case "/repos/example/app/pulls/12/reviews?per_page=100&page=2":
					if tc.wantPageError {
						http.Error(w, "reviews unavailable", http.StatusServiceUnavailable)
						return
					}
					body = tc.secondPage
				case "/repos/example/app/commits/abc123/status":
					body = `{"state":"success","total_count":0}`
				case "/repos/example/app/commits/abc123/check-runs?per_page=100&filter=latest":
					body = `{"total_count":0,"check_runs":[]}`
				default:
					t.Errorf("unexpected request: %s", r.URL)
					http.Error(w, "unexpected", http.StatusNotFound)
					return
				}
				_, _ = fmt.Fprint(w, body)
			}))
			defer srv.Close()

			got, _, err := prfacts.ReadGitHubPRStatus(context.Background(), httpGetter(srv), "example/app", 12, false)
			if tc.wantPageError {
				if err == nil || got.Review() != "" || got.ChangesRequestedAt() != nil {
					t.Fatalf("incomplete reviews gave status %+v and error %v", got, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ReadGitHubPRStatus: %v", err)
			}
			if got.Review() != tc.wantReview {
				t.Errorf("review label = %q, want %q", got.Review(), tc.wantReview)
			}
			if tc.wantAt == "" {
				if got.ChangesRequestedAt() != nil {
					t.Errorf("changes_requested_at unexpectedly present: %v", got.ChangesRequestedAt())
				}
				return
			}
			if got.ChangesRequestedAt() == nil {
				t.Fatalf("changes_requested_at missing")
			}
			gotAt := got.ChangesRequestedAt().UTC().Format(time.RFC3339)
			if gotAt != tc.wantAt || strings.TrimSpace(gotAt) != gotAt {
				t.Errorf("changes_requested_at = %q, want %q", gotAt, tc.wantAt)
			}
		})
	}
}

func TestReadGitHubChecksJudgesEachCheckByNewestRun(t *testing.T) {
	const head = "99311779420c"
	cases := []struct {
		name            string
		pages           []string
		wantChecks      string
		wantFailingName string
		wantFailingID   int64
		wantFailingCnt  int
		wantDigest      string
	}{
		{
			name: "superseded cancelled run with newer green run (newer first)",
			pages: []string{`{"total_count":4,"check_runs":[` +
				`{"id":154762491437,"name":"Go archguard Delta Gate","status":"completed","conclusion":"success","started_at":"2026-12-17T23:30:03Z","completed_at":"2026-12-17T23:36:29Z","check_suite":{"id":135632156295}},` +
				`{"id":154762314751,"name":"Python Static Delta Guards","status":"completed","conclusion":"success","started_at":"2026-12-17T23:29:43Z","completed_at":"2026-12-17T23:30:00Z","check_suite":{"id":135632156295}},` +
				`{"id":154762314640,"name":"Go archguard Delta Gate","status":"completed","conclusion":"cancelled","started_at":"2026-12-17T23:29:41Z","completed_at":"2026-12-17T23:29:40Z","check_suite":{"id":135632146933}},` +
				`{"id":154762296376,"name":"Python Static Delta Guards","status":"completed","conclusion":"cancelled","started_at":"2026-12-17T23:29:39Z","completed_at":"2026-12-17T23:29:40Z","check_suite":{"id":135632146933}}` +
				`]}`},
			wantChecks: "success",
		},
		{
			name: "superseded cancelled run with newer green run (older first)",
			pages: []string{`{"total_count":2,"check_runs":[` +
				`{"id":154733094499,"name":"Go archguard Delta Gate","status":"completed","conclusion":"cancelled","started_at":"2026-12-17T22:39:45Z","completed_at":"2026-12-17T22:39:44Z","check_suite":{"id":135610374775}},` +
				`{"id":154733447326,"name":"Go archguard Delta Gate","status":"completed","conclusion":"success","started_at":"2026-12-17T22:40:27Z","completed_at":"2026-12-17T22:48:17Z","check_suite":{"id":135610381257}}` +
				`]}`},
			wantChecks: "success",
		},
		{
			name: "superseded cancelled run while newer run is queued without started_at",
			pages: []string{`{"total_count":2,"check_runs":[` +
				`{"id":200,"name":"Go archguard Delta Gate","status":"queued","check_suite":{"id":20}},` +
				`{"id":100,"name":"Go archguard Delta Gate","status":"completed","conclusion":"cancelled","started_at":"2026-12-17T22:39:45Z","completed_at":"2026-12-17T22:39:44Z","check_suite":{"id":10}}` +
				`]}`},
			wantChecks: "pending",
		},
		{
			name: "superseded cancelled run while newer run is queued with earlier timestamp than cancellation stamp",
			pages: []string{`{"total_count":2,"check_runs":[` +
				`{"id":200,"name":"Go archguard Delta Gate","status":"queued","started_at":"2026-12-17T22:39:44Z","check_suite":{"id":20}},` +
				`{"id":100,"name":"Go archguard Delta Gate","status":"completed","conclusion":"cancelled","started_at":"2026-12-17T22:39:45Z","completed_at":"2026-12-17T22:39:45Z","check_suite":{"id":10}}` +
				`]}`},
			wantChecks: "pending",
		},
		{
			name: "newest run failed after older cancelled run",
			pages: []string{`{"total_count":2,"check_runs":[` +
				`{"id":100,"name":"Go archguard Delta Gate","status":"completed","conclusion":"cancelled","started_at":"2026-12-17T22:39:45Z","check_suite":{"id":10}},` +
				`{"id":200,"name":"Go archguard Delta Gate","status":"completed","conclusion":"failure","started_at":"2026-12-17T22:40:27Z","check_suite":{"id":20},"html_url":"https://github.com/example/app/runs/200","output":{"title":"archguard failed"}}` +
				`]}`},
			wantChecks:      "failure",
			wantFailingName: "Go archguard Delta Gate",
			wantFailingID:   200,
			wantFailingCnt:  1,
			wantDigest:      "go archguard delta gate",
		},
		{
			name: "cancelled run with no newer run stays failure",
			pages: []string{`{"total_count":1,"check_runs":[` +
				`{"id":100,"name":"Go archguard Delta Gate","status":"completed","conclusion":"cancelled","started_at":"2026-12-17T22:39:45Z","check_suite":{"id":10}}` +
				`]}`},
			wantChecks:      "failure",
			wantFailingName: "Go archguard Delta Gate",
			wantFailingID:   100,
			wantFailingCnt:  1,
			wantDigest:      "go archguard delta gate",
		},
		{
			name: "mixed checks report only the genuinely failing check",
			pages: []string{`{"total_count":3,"check_runs":[` +
				`{"id":201,"name":"Go archguard Delta Gate","status":"completed","conclusion":"success","started_at":"2026-12-17T22:40:27Z","check_suite":{"id":20}},` +
				`{"id":101,"name":"Go archguard Delta Gate","status":"completed","conclusion":"cancelled","started_at":"2026-12-17T22:39:45Z","check_suite":{"id":10}},` +
				`{"id":202,"name":"Lint","status":"completed","conclusion":"failure","started_at":"2026-12-17T22:40:10Z","check_suite":{"id":20}}` +
				`]}`},
			wantChecks:      "failure",
			wantFailingName: "Lint",
			wantFailingID:   202,
			wantFailingCnt:  1,
			wantDigest:      "lint",
		},
		{
			name: "same check earlier success then newer cancelled stays failure",
			pages: []string{`{"total_count":2,"check_runs":[` +
				`{"id":100,"name":"Go Tests","status":"completed","conclusion":"success","started_at":"2026-12-17T22:39:00Z","completed_at":"2026-12-17T22:40:00Z","check_suite":{"id":10}},` +
				`{"id":200,"name":"Go Tests","status":"completed","conclusion":"cancelled","started_at":"2026-12-17T22:41:00Z","completed_at":"2026-12-17T22:41:00Z","check_suite":{"id":20}}` +
				`]}`},
			wantChecks:      "failure",
			wantFailingName: "Go Tests",
			wantFailingID:   200,
			wantFailingCnt:  1,
			wantDigest:      "go tests",
		},
		{
			name: "newer skipped run does not supersede older cancelled run",
			pages: []string{`{"total_count":2,"check_runs":[` +
				`{"id":100,"name":"Go Tests","status":"completed","conclusion":"cancelled","started_at":"2026-12-17T22:39:00Z","completed_at":"2026-12-17T22:39:00Z","check_suite":{"id":10}},` +
				`{"id":200,"name":"Go Tests","status":"completed","conclusion":"skipped","started_at":"2026-12-17T22:40:00Z","completed_at":"2026-12-17T22:39:59Z","check_suite":{"id":20}}` +
				`]}`},
			wantChecks:      "failure",
			wantFailingName: "Go Tests",
			wantFailingID:   100,
			wantFailingCnt:  1,
			wantDigest:      "go tests",
		},
		{
			name: "superseded cancelled run across pages is not truncated",
			pages: []string{
				`{"total_count":2,"check_runs":[{"id":100,"name":"Go Tests","status":"completed","conclusion":"cancelled","started_at":"2026-12-17T22:39:00Z","check_suite":{"id":10}}]}`,
				`{"total_count":2,"check_runs":[{"id":200,"name":"Go Tests","status":"completed","conclusion":"success","started_at":"2026-12-17T22:40:00Z","check_suite":{"id":20}}]}`,
			},
			wantChecks: "success",
		},
		{
			name: "different github apps with same check name stay distinct",
			pages: []string{`{"total_count":2,"check_runs":[` +
				`{"id":100,"name":"build","status":"completed","conclusion":"failure","started_at":"2026-12-17T22:39:00Z","app":{"id":1,"slug":"app-a"}},` +
				`{"id":200,"name":"build","status":"completed","conclusion":"success","started_at":"2026-12-17T22:40:00Z","app":{"id":2,"slug":"app-b"}}` +
				`]}`},
			wantChecks:      "failure",
			wantFailingName: "build",
			wantFailingID:   100,
			wantFailingCnt:  1,
			wantDigest:      "build",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.RequestURI() {
				case "/repos/example/app/pulls/12":
					_, _ = fmt.Fprintf(w, `{"state":"open","head":{"sha":%q}}`, head)
				case "/repos/example/app/pulls/12/reviews?per_page=100":
					_, _ = fmt.Fprint(w, `[]`)
				case "/repos/example/app/commits/" + head + "/status":
					_, _ = fmt.Fprint(w, `{"state":"success","total_count":0}`)
				case "/repos/example/app/commits/" + head + "/check-runs?per_page=100&filter=latest":
					_, _ = fmt.Fprint(w, tc.pages[0])
				case "/repos/example/app/commits/" + head + "/check-runs?per_page=100&filter=latest&page=2":
					if len(tc.pages) > 1 {
						_, _ = fmt.Fprint(w, tc.pages[1])
						return
					}
					http.Error(w, "unexpected page 2", http.StatusNotFound)
				default:
					http.Error(w, "unexpected: "+r.URL.RequestURI(), http.StatusNotFound)
				}
			}))
			defer srv.Close()

			got, _, err := prfacts.ReadGitHubPRStatus(context.Background(), httpGetter(srv), "example/app", 12, false)
			if err != nil {
				t.Fatalf("ReadGitHubPRStatus: %v", err)
			}
			if got.Checks() != tc.wantChecks {
				t.Fatalf("Checks() = %q, want %q (failing=%+v)", got.Checks(), tc.wantChecks, got.FailingCheck())
			}
			fc := got.FailingCheck()
			if fc.Name() != tc.wantFailingName || fc.ID() != tc.wantFailingID || fc.Count() != tc.wantFailingCnt || fc.Digest() != tc.wantDigest {
				t.Fatalf("FailingCheck() = %+v, want name=%q id=%d count=%d digest=%q",
					fc, tc.wantFailingName, tc.wantFailingID, tc.wantFailingCnt, tc.wantDigest)
			}
		})
	}
}

func readCheckRunsFixture(t *testing.T, status string, pages ...string) prfacts.GitHubPRStatus {
	t.Helper()
	const head = "c0ffee1234567890"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := "/repos/example/app/commits/" + head
		switch uri := r.URL.RequestURI(); {
		case uri == "/repos/example/app/pulls/12":
			_, _ = fmt.Fprintf(w, `{"state":"open","head":{"sha":%q}}`, head)
		case uri == "/repos/example/app/pulls/12/reviews?per_page=100":
			_, _ = fmt.Fprint(w, `[]`)
		case uri == base+"/status":
			_, _ = fmt.Fprint(w, status)
		case uri == base+"/check-runs?per_page=100&filter=latest":
			_, _ = fmt.Fprint(w, pages[0])
		case strings.HasPrefix(uri, base+"/check-runs?per_page=100&filter=latest&page="):
			var n int
			_, _ = fmt.Sscanf(strings.TrimPrefix(uri, base+"/check-runs?per_page=100&filter=latest&page="), "%d", &n)
			if n-1 < len(pages) {
				_, _ = fmt.Fprint(w, pages[n-1])
				return
			}
			_, _ = fmt.Fprint(w, `{"total_count":0,"check_runs":[]}`)
		default:
			http.Error(w, "unexpected: "+uri, http.StatusNotFound)
		}
	}))
	defer srv.Close()
	got, _, err := prfacts.ReadGitHubPRStatus(context.Background(), httpGetter(srv), "example/app", 12, false)
	if err != nil {
		t.Fatalf("ReadGitHubPRStatus: %v", err)
	}
	return got
}

func checkRunJSON(id int64, name, status, conclusion, started, completed string, suite, workflowRun int64) string {
	s := fmt.Sprintf(`{"id":%d,"name":%q,"status":%q,"app":{"id":15368,"slug":"github-actions"},"check_suite":{"id":%d},`+
		`"details_url":"https://github.com/example/app/actions/runs/%d/job/%d","html_url":"https://github.com/example/app/actions/runs/%d/job/%d"`,
		id, name, status, suite, workflowRun, id, workflowRun, id)
	if conclusion != "" {
		s += fmt.Sprintf(`,"conclusion":%q`, conclusion)
	}
	if started != "" {
		s += fmt.Sprintf(`,"started_at":%q`, started)
	}
	if completed != "" {
		s += fmt.Sprintf(`,"completed_at":%q`, completed)
	}
	return s + "}"
}

func checkRunsPageJSON(total int, runs ...string) string {
	return fmt.Sprintf(`{"total_count":%d,"check_runs":[%s]}`, total, strings.Join(runs, ","))
}

func TestReadGitHubChecksCrossWorkflowSameNameKeepsRealFailure(t *testing.T) {
	const noStatus = `{"state":"success","total_count":0}`
	for _, order := range []string{"failure first", "success first"} {
		t.Run(order, func(t *testing.T) {
			fail := checkRunJSON(101, "build", "completed", "failure", "2026-12-17T10:00:00Z", "2026-12-17T10:03:00Z", 10, 1000)
			pass := checkRunJSON(201, "build", "completed", "success", "2026-12-17T10:01:00Z", "2026-12-17T10:05:00Z", 20, 2000)
			runs := []string{fail, pass}
			if order == "success first" {
				runs = []string{pass, fail}
			}
			got := readCheckRunsFixture(t, noStatus, checkRunsPageJSON(2, runs...))
			if got.Checks() != "failure" || got.FailingCheck().Name() != "build" || got.FailingCheck().Digest() != "build" {
				t.Fatalf("Checks()=%q failing=%q digest=%q, want failure/build/build",
					got.Checks(), got.FailingCheck().Name(), got.FailingCheck().Digest())
			}
		})
	}
}

func TestReadGitHubChecksNewerSkippedRunDoesNotHideRealFailure(t *testing.T) {
	const noStatus = `{"state":"success","total_count":0}`
	fail := checkRunJSON(154843173420, "Lint", "completed", "failure", "2026-12-18T02:12:22Z", "2026-12-18T02:12:36Z", 135693207904, 50207393646)
	skip := checkRunJSON(154847986879, "Lint", "completed", "skipped", "2026-12-18T02:22:21Z", "2026-12-18T02:22:20Z", 135696876830, 50208835319)
	got := readCheckRunsFixture(t, noStatus, checkRunsPageJSON(2, skip, fail))
	if got.Checks() != "failure" || got.FailingCheck().Name() != "Lint" {
		t.Fatalf("Checks()=%q failing=%q, want failure/Lint", got.Checks(), got.FailingCheck().Name())
	}
}

func TestReadGitHubChecksMatrixSiblingsSameNameKeepRealFailure(t *testing.T) {
	const noStatus = `{"state":"success","total_count":0}`
	for _, tc := range []struct {
		name       string
		conclusion string
	}{
		{"failed sibling", "failure"},
		{"cancelled sibling in same suite", "cancelled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := checkRunJSON(101, "test (ubuntu)", "completed", tc.conclusion, "2026-12-17T10:00:00Z", "2026-12-17T10:02:00Z", 10, 1000)
			pass := checkRunJSON(102, "test (ubuntu)", "completed", "success", "2026-12-17T10:00:05Z", "2026-12-17T10:03:00Z", 10, 1000)
			got := readCheckRunsFixture(t, noStatus, checkRunsPageJSON(2, pass, bad))
			if got.Checks() != "failure" {
				t.Fatalf("Checks()=%q, want failure", got.Checks())
			}
		})
	}
}

func TestReadGitHubChecksVerdictIndependentOfListingOrder(t *testing.T) {
	const noStatus = `{"state":"success","total_count":0}`
	for _, tc := range []struct {
		name  string
		first string
		want  string
	}{
		{"failure plus cancelled before start plus success", "failure", "failure"},
		{"two superseded cancelled plus success", "cancelled", "success"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := checkRunJSON(50, "e2e", "completed", tc.first, "2026-12-17T10:00:25Z", "2026-12-17T10:00:40Z", 10, 1000)
			a := checkRunJSON(100, "e2e", "completed", "cancelled", "2026-12-17T10:00:30Z", "2026-12-17T10:00:30Z", 15, 1500)
			b := checkRunJSON(200, "e2e", "completed", "success", "2026-12-17T10:00:20Z", "2026-12-17T10:00:35Z", 20, 2000)
			perms := [][]string{{a, b, c}, {a, c, b}, {b, a, c}, {b, c, a}, {c, a, b}, {c, b, a}}
			for i, p := range perms {
				got := readCheckRunsFixture(t, noStatus, checkRunsPageJSON(3, p...))
				if got.Checks() != tc.want {
					t.Fatalf("permutation %d: Checks()=%q, want %q", i, got.Checks(), tc.want)
				}
			}
		})
	}
}

func TestReadGitHubChecksCommitStatusFailureBesideSameNamedCheckRun(t *testing.T) {
	status := `{"state":"failure","total_count":1,"statuses":[{"id":9,"context":"build","state":"failure","description":"ci/legacy failed"}]}`
	pass := checkRunJSON(201, "build", "completed", "success", "2026-12-17T10:01:00Z", "2026-12-17T10:05:00Z", 20, 2000)
	got := readCheckRunsFixture(t, status, checkRunsPageJSON(1, pass))
	if got.Checks() != "failure" || got.FailingCheck().Digest() != "build" {
		t.Fatalf("Checks()=%q digest=%q, want failure/build", got.Checks(), got.FailingCheck().Digest())
	}
}
