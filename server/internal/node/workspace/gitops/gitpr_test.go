package gitops

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestGitPRSupervisionEvidenceCompleteness(t *testing.T) {
	for _, tc := range []struct {
		name           string
		reviews        any
		threads        string
		reviewsOK      bool
		threadsOK      bool
		lastReviewTime string
	}{
		{"missing reviews", nil, `{"nodes":[]}`, false, true, ""},
		{"empty complete reviews", []any{}, `{"nodes":[]}`, true, true, ""},
		{"dated review", []any{map[string]any{"submittedAt": "2026-11-01T10:00:00Z"}}, `{"nodes":[]}`, true, true, "2026-11-01T10:00:00Z"},
		{"undated review", []any{map[string]any{}}, `{"nodes":[]}`, false, true, ""},
		{"review page boundary", make([]any, 100), `{"nodes":[]}`, false, true, ""},
		{"missing threads", []any{}, `{}`, true, false, ""},
		{"null threads", []any{}, `{"nodes":null}`, true, false, ""},
		{"thread page boundary", []any{}, `{"nodes":[` + strings.TrimSuffix(strings.Repeat(`{"isResolved":true},`, 50), ",") + `]}`, true, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTestPullFixture(t)
			view, err := json.Marshal(map[string]any{
				"number": 42, "url": "https://github.com/acme/web/pull/42", "state": "OPEN",
				"headRefOid": "0123456789abcdef0123456789abcdef01234567", "reviews": tc.reviews,
				"statusCheckRollup": []any{map[string]any{"name": "test", "status": "COMPLETED", "conclusion": "SUCCESS"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			fakePRGh(t, f.deps, "", string(view), `{"data":{"repository":{"pullRequest":{"reviewThreads":`+tc.threads+`}}}}`)
			pr, _, err := f.svc.GitPR(context.Background(), f.local)
			if err != nil {
				t.Fatal(err)
			}
			if pr == nil || pr.ReviewsComplete != tc.reviewsOK || pr.ThreadsComplete != tc.threadsOK {
				t.Fatalf("review completeness = %v, threads = %v", pr.ReviewsComplete, pr.ThreadsComplete)
			}
			last := ""
			if pr.LastReviewAt != nil {
				last = pr.LastReviewAt.UTC().Format("2006-01-02T15:04:05Z07:00")
			}
			if last != tc.lastReviewTime {
				t.Fatalf("last review = %q; want %q", last, tc.lastReviewTime)
			}
		})
	}
}

// The branch's pull request: its checks in one word and each, its open review threads only.
func TestGitPRView(t *testing.T) {
	f := newTestPullFixture(t)
	fakePRGh(t, f.deps, "")
	runTestGit(t, f.local, "switch", "-q", "-c", "fix/login")
	pr, _, err := f.svc.GitPR(context.Background(), f.local)
	if err != nil {
		t.Fatal(err)
	}
	if pr == nil || pr.Number != 42 || pr.HeadOID != "0123456789abcdef0123456789abcdef01234567" || pr.Review != "CHANGES_REQUESTED" || pr.AutoMerge {
		t.Fatalf("pr %+v", pr)
	}
	if pr.ChecksState != "failing" || !pr.ChecksComplete || len(pr.Checks) != 4 || pr.Checks[0].State != "fail" || pr.Checks[1].State != "pass" ||
		pr.Checks[2].Name != "deploy/preview" || pr.Checks[2].State != "pending" || pr.Checks[2].URL == "" || pr.Checks[3].State != "pending" {
		t.Fatalf("checks %s %+v", pr.ChecksState, pr.Checks)
	}
	if len(pr.Threads) != 1 || pr.Threads[0].Path != "src/login.ts" || pr.Threads[0].Line != 12 ||
		pr.Threads[0].Comments[0].Body != "Handle the empty password." {
		t.Fatalf("threads %+v", pr.Threads)
	}
	runTestGit(t, f.local, "switch", "-q", "-c", "lonely")
	if pr, branch, err := f.svc.GitPR(context.Background(), f.local); err != nil || pr != nil || branch != "lonely" {
		t.Fatalf("no pr: %v %+v %q", err, pr, branch)
	}
}

// gh not signed in, or not there, is said as such.
func TestGitPRWithoutGh(t *testing.T) {
	f := newTestPullFixture(t)
	fakePRGh(t, f.deps, "out")
	if _, _, err := f.svc.GitPR(context.Background(), f.local); err == nil {
		t.Fatal("no error")
	} else if code, _ := gitCodeOf(t, err); code != proto.CodeNotSignedIn {
		t.Fatalf("code %s: %v", code, err)
	}
	f.deps.lookGH = func() (string, error) { return "", os.ErrNotExist }
	if _, _, err := f.svc.GitPR(context.Background(), f.local); err == nil {
		t.Fatal("no error")
	} else if code, _ := gitCodeOf(t, err); code != proto.CodeNoGh {
		t.Fatalf("code %s", code)
	}
}

// A pull request is made for a pushed branch only; merging passes the method, auto or turning auto off, and never
// deletes the branch.
func TestGitPRCreateAndMerge(t *testing.T) {
	f := newTestPullFixture(t)
	calls := fakePRGh(t, f.deps, "")
	ctx := context.Background()
	runTestGit(t, f.local, "switch", "-q", "-c", "fix/login")
	f.commit(t, f.local, "app.txt", "fixed\n")
	if _, _, err := f.svc.GitPRCreate(ctx, f.local, "Fix login", "Body", "main", false); err == nil {
		t.Fatal("made a pull request for an unpushed branch")
	} else if code, _ := gitCodeOf(t, err); code != gitCodeNotPushed {
		t.Fatalf("code %s", code)
	}
	runTestGit(t, f.local, "push", "-q", "-u", "origin", "fix/login")
	if _, _, err := f.svc.GitPRCreate(ctx, f.local, "Fix login", "Body", "main", true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.GitPRMerge(ctx, f.local, 42, "squash", true, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.GitPRMerge(ctx, f.local, 42, "", false, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.GitPRMerge(ctx, f.local, 42, "octopus", false, false); err == nil {
		t.Fatal("merged with an unknown method")
	}
	var made []string
	for _, c := range calls() {
		if strings.HasPrefix(c, "pr create") || strings.HasPrefix(c, "pr merge") {
			made = append(made, c)
		}
	}
	want := []string{"pr create --head fix/login --title Fix login --body Body --base main --draft", "pr merge 42 --squash --auto",
		"pr merge 42 --disable-auto"}
	if strings.Join(made, "|") != strings.Join(want, "|") {
		t.Fatalf("gh calls\n%s\nwant\n%s", strings.Join(made, "\n"), strings.Join(want, "\n"))
	}
}

func TestGitPRCheckCompleteness(t *testing.T) {
	for _, tc := range []struct {
		name     string
		count    int
		bad      map[string]any
		head     bool
		complete bool
	}{
		{"99 checks", 99, nil, true, true},
		{"100 checks", 100, nil, true, false},
		{"missing check status", 0, map[string]any{"name": "test", "conclusion": "SUCCESS"}, true, false},
		{"missing status context", 0, map[string]any{"state": "SUCCESS"}, true, false},
		{"missing context state", 0, map[string]any{"context": "ci"}, true, false},
		{"missing head", 0, nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checks := make([]map[string]any, 0, tc.count+1)
			for i := 0; i < tc.count; i++ {
				checks = append(checks, map[string]any{"name": fmt.Sprintf("job-%d", i), "status": "COMPLETED", "conclusion": "SUCCESS"})
			}
			if tc.bad != nil {
				checks = append(checks, tc.bad)
			}
			head := ""
			if tc.head {
				head = "0123456789abcdef0123456789abcdef01234567"
			}
			raw, err := json.Marshal(map[string]any{"number": 42, "url": "https://github.com/example/repo/pull/42", "headRefOid": head, "statusCheckRollup": checks})
			if err != nil {
				t.Fatal(err)
			}
			f := newTestPullFixture(t)
			fakePRGh(t, f.deps, "", string(raw))
			pr, _, err := f.svc.GitPR(context.Background(), f.local)
			if err != nil {
				t.Fatal(err)
			}
			if pr == nil || pr.ChecksComplete != tc.complete || pr.HeadOID != head {
				t.Fatalf("pr %+v", pr)
			}
		})
	}
}
