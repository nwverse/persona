package gitops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

func TestGitPROwnershipReadsNodeIdentityAndActualCheckout(t *testing.T) {
	f := newTestPullFixture(t)
	runTestGit(t, f.local, "switch", "-q", "-c", "fix/login")
	head := strings.TrimSpace(runTestGit(t, f.local, "rev-parse", "HEAD"))
	calls := fakePRGh(t, f.deps, "", fmt.Sprintf(`{"url":"https://github.com/acme/web/pull/42",
		"author":{"login":"contributor"},"headRefName":"fix/login","headRefOid":%q}`, head))
	out, err := f.svc.GitPROwnership(context.Background(), f.local, "")
	if err != nil {
		t.Fatal(err)
	}
	if out.Viewer != "contributor" || out.Branch != "fix/login" || out.HeadOID != head ||
		out.PR.Author != "contributor" || out.PR.Head != "fix/login" || out.PR.OID != head ||
		out.PR.URL != "https://github.com/acme/web/pull/42" {
		t.Fatalf("ownership did not come from node Git/GitHub reads: %+v", out)
	}
	if got := calls(); len(got) != 2 || !strings.Contains(got[0], "pr view fix/login") || got[1] != "api user --hostname github.com --jq .login" {
		t.Fatal("ownership read unrelated reviews or skipped identity verification", got)
	}
}

func TestGitPROwnershipFailsWithoutAuthoritativeNodeSources(t *testing.T) {
	for _, kind := range []string{"signed out", "detached"} {
		t.Run(kind, func(t *testing.T) {
			f := newTestPullFixture(t)
			auth := ""
			if kind == "signed out" {
				auth = "out"
			} else {
				runTestGit(t, f.local, "checkout", "--detach")
			}
			fakePRGh(t, f.deps, auth)
			if _, err := f.svc.GitPROwnership(context.Background(), f.local, ""); err == nil {
				t.Fatal("missing ownership sources were accepted")
			}
		})
	}
}

func TestGitPROwnershipForkURLAndTrackedBranch(t *testing.T) {
	for _, explicit := range []bool{true, false} {
		t.Run(fmt.Sprint(explicit), func(t *testing.T) {
			f := newTestPullFixture(t)
			runTestGit(t, f.local, "switch", "-q", "-c", "fix/login")
			runTestGit(t, f.local, "remote", "add", "fork", "https://github.com/contributor/web.git")
			runTestGit(t, f.local, "config", "branch.fix/login.remote", "fork")
			head := strings.TrimSpace(runTestGit(t, f.local, "rev-parse", "HEAD"))
			const address = "https://github.com/acme/web/pull/42"
			calls := fakePRGh(t, f.deps, "", fmt.Sprintf(`{"url":%q,"author":{"login":"contributor"},"headRefName":"fix/login","headRefOid":%q,"headRepository":{"name":"web"},"headRepositoryOwner":{"login":"contributor"}}`, address, head))
			requested := ""
			selector := "contributor:fix/login"
			if explicit {
				requested, selector = address, address
			}
			if _, err := f.svc.GitPROwnership(t.Context(), f.local, requested); err != nil {
				t.Fatal(err)
			}
			if got := calls(); len(got) != 2 || !strings.Contains(got[0], "pr view "+selector+" --json") {
				t.Fatal(got)
			}
		})
	}
}

func TestGitPROwnershipRejectsUnrelatedForkHeadRepository(t *testing.T) {
	f := newTestPullFixture(t)
	fakePRGh(t, f.deps, "", `{"url":"https://github.com/acme/web/pull/42","headRepository":{"name":"other"},"headRepositoryOwner":{"login":"stranger"}}`)
	if _, err := f.svc.GitPROwnership(t.Context(), f.local, "https://github.com/acme/web/pull/42"); err == nil || !strings.Contains(err.Error(), "head repository") {
		t.Fatal(err)
	}
}

func TestGitPRForkBranchLookupFallsBackToForkOwner(t *testing.T) {
	f := newTestPullFixture(t)
	runTestGit(t, f.local, "remote", "set-url", "origin", "https://github.com/acme/web.git")
	runTestGit(t, f.local, "remote", "add", "fork", "https://github.com/contributor/web.git")
	runTestGit(t, f.local, "config", "branch.fix/login.remote", "origin")
	calls := fakePRGh(t, f.deps, "")
	path, _ := f.deps.LookGH()
	path = fakeexe.Script(path) // gh.fake beside gh.exe on Windows
	script, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	script = []byte(strings.Replace(string(script), `if [ "$3" = lonely ];`, `if [ "$3" = acme:fix/login ]; then echo 'no pull requests found for branch' >&2; exit 1; fi
 if [ "$3" = lonely ];`, 1))
	if err := os.WriteFile(path, script, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ghBranchPR(t.Context(), f.local, "fix/login", "url"); err != nil {
		t.Fatal(err)
	}
	got := calls()
	if len(got) != 2 || !strings.Contains(got[0], "acme:fix/login") || !strings.Contains(got[1], "contributor:fix/login") {
		t.Fatal(got)
	}
}

func TestExplicitDeliveryURLDoesNotReadCheckout(t *testing.T) {
	for _, tc := range []struct {
		name, author, address, oid, auth string
		want                             bool
	}{
		{"fork from non repository", "contributor", "https://github.com/acme/web/pull/42", "abc", "", true},
		{"mixed case owner and repository", "contributor", "https://github.com/Acme/Web/pull/42", "abc", "", true},
		{"different author", "other", "https://github.com/acme/web/pull/42", "abc", "", false},
		{"different review", "contributor", "https://github.com/acme/web/pull/43", "abc", "", false},
		{"missing head", "contributor", "https://github.com/acme/web/pull/42", "", "", false},
		{"signed out", "contributor", "https://github.com/acme/web/pull/42", "abc", "out", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTestPullFixture(t)
			calls := fakePRGh(t, f.deps, tc.auth, fmt.Sprintf(`{"url":%q,"author":{"login":%q},"headRefName":"fix/login","headRefOid":%q,"headRepository":{"name":"web"},"headRepositoryOwner":{"login":"contributor"}}`, tc.address, tc.author, tc.oid))
			got, err := f.svc.GitPRURLIdentity(t.Context(), "https://github.com/acme/web/pull/42")
			if !tc.want {
				if err == nil {
					t.Fatalf("invalid ownership accepted: %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("explicit fork URL depends on checkout: %v", err)
			}
			if !got.URLVerified || got.Viewer != "contributor" {
				t.Fatalf("not an independent URL proof: %+v", got)
			}
			if c := calls(); len(c) != 2 || !strings.Contains(c[0], "pr view https://github.com/acme/web/pull/42 --json") {
				t.Fatal(c)
			}
		})
	}
}

func TestExplicitDeliveryURLUsesGitHubHostname(t *testing.T) {
	for _, address := range []string{
		"https://ghe.example.test/acme/web/pull/42",
		"http://ghe.example.test/acme/web/pull/42",
		"https://ghe.example.test:8443/acme/web/pull/42",
		"http://ghe.example.test:8080/acme/web/pull/42",
	} {
		t.Run(address, func(t *testing.T) {
			f := newTestPullFixture(t)
			calls := fakePRGh(t, f.deps, "", fmt.Sprintf(`{"url":%q,"author":{"login":"contributor"},"headRefName":"fix/login","headRefOid":"abc","headRepository":{"name":"web"},"headRepositoryOwner":{"login":"contributor"}}`, address))
			if _, err := f.svc.GitPRURLIdentity(t.Context(), address); err != nil {
				t.Fatal(err)
			}
			got := calls()
			// gh selects credentials/API configuration by hostname, as its PR
			// lookup does. Its --hostname validator rejects schemes and ports.
			if len(got) != 2 || !strings.Contains(got[0], "pr view "+address+" --json") ||
				got[1] != "api user --hostname ghe.example.test --jq .login" {
				t.Fatalf("PR URL or authenticated-host selection changed: %v", got)
			}
		})
	}
}

func TestGitPRRejectsInvalidInputsBeforeLookingUpPR(t *testing.T) {
	f := newTestPullFixture(t)
	calls := fakePRGh(t, f.deps, "")
	for _, tc := range []struct {
		name, address, code string
		ownership, urlOnly  bool
	}{
		{"invalid checkout candidate", "https://github.com/acme/web/issues/42", "git_invalid_pr_url", true, false},
		{"invalid explicit delivery", "https://github.com/acme/web/issues/42", "git_invalid_pr_url", true, true},
		{"no repository for ownership", "https://github.com/acme/web/pull/42", GitCodeNotRepo, true, false},
		{"no repository for branch lookup", "", GitCodeNotRepo, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var err error
			switch {
			case tc.ownership && tc.urlOnly:
				_, err = f.svc.GitPRURLIdentity(t.Context(), tc.address)
			case tc.ownership:
				_, err = f.svc.GitPROwnership(t.Context(), t.TempDir(), tc.address)
			default:
				_, _, err = f.svc.GitPR(t.Context(), t.TempDir())
			}
			var rpcErr *rpc.Error
			if !errors.As(err, &rpcErr) || rpcErr.Code != tc.code {
				t.Fatalf("got %v, want %s", err, tc.code)
			}
		})
	}
	if got := strings.Join(calls(), "\n"); got != "" {
		t.Fatal("invalid inputs reached the GitHub CLI", got)
	}
}
