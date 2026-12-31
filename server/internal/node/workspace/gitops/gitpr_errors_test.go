package gitops

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

// These exercise git.pr through its real Git and gh parsing.
func TestGitPRPermanentSourceErrors(t *testing.T) {
	f := newTestPullFixture(t)
	missing := filepath.Join(f.home, "missing")
	notRepo := filepath.Join(f.home, "not-repo")
	if err := os.Mkdir(notRepo, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, dir string }{{"missing directory", missing}, {"not repository", notRepo}} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := f.svc.GitPR(context.Background(), tc.dir)
			if err == nil {
				t.Fatal("expected error")
			}
			if code, _ := gitCodeOf(t, err); code != GitCodeNotRepo {
				t.Fatalf("code %s: %v", code, err)
			}
		})
	}
	t.Run("not GitHub", func(t *testing.T) {
		script := "#!/bin/sh\nprintf '%s\\n' 'none of the git remotes are GitHub hosts' >&2\nexit 1\n"
		gh := fakeexe.WriteMode(t, filepath.Join(t.TempDir(), "gh"), script, 0o700)
		f.deps.lookGH = func() (string, error) { return gh, nil }
		_, _, err := f.svc.GitPR(context.Background(), f.local)
		if err == nil {
			t.Fatal("expected error")
		}
		if code, _ := gitCodeOf(t, err); code != GitCodeNotGitHub {
			t.Fatalf("code %s: %v", code, err)
		}
	})
	t.Run("detached head", func(t *testing.T) {
		runTestGit(t, f.local, "checkout", "--detach")
		_, _, err := f.svc.GitPR(context.Background(), f.local)
		if err == nil {
			t.Fatal("expected error")
		}
		if code, _ := gitCodeOf(t, err); code != GitCodeDetached {
			t.Fatalf("code %s: %v", code, err)
		}
	})
}
