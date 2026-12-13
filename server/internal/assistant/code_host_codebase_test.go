//go:build !assistant_shard || assistant_tools_prompts

package assistant

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/repository"
)

// codebaseConfig writes a manager.json naming one Codebase instance with a token file.
func codebaseConfig(t *testing.T, s *Service, instance, token string) {
	t.Helper()
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "codebase.token")
	if err := os.WriteFile(tokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.repositoryConfig = filepath.Join(dir, "manager.json")
	body := `{"codebase":{"instances":[{"instance_url":"` + instance + `","token_file":"` + tokenFile + `"}]}}`
	if err := os.WriteFile(s.repositoryConfig, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A configured Codebase-style host routes to the new reader; an unconfigured host stays unsupported.
func TestCodeHostRoutesConfiguredCodebase(t *testing.T) {
	s := withKnowledge(&Service{})
	s.deploy.forge = &fakeForge{}
	codebaseConfig(t, s, "https://codebase.example.test", "jwt")
	h, host := s.codeHostFor(context.Background(), "https://codebase.example.test/team/app/merge_requests/2773")
	if h == nil || host != "codebase.example.test" || h.Name() != "Codebase" {
		t.Fatalf("host = %v %q, want Codebase for codebase.example.test", h, host)
	}

	plain := withKnowledge(&Service{})
	plain.deploy.forge = &fakeForge{}
	h, _ = plain.codeHostFor(context.Background(), "https://codebase.example.test/team/app/merge_requests/2773")
	if h != nil {
		t.Fatalf("an unconfigured Codebase-style host must stay unsupported, got %s", h.Name())
	}
}

// The Service seam lets tests drive the Codebase reader; the production path uses the guarded checker.
func TestCodeHostUsesCodebaseReviewSeam(t *testing.T) {
	s := withKnowledge(&Service{})
	s.deploy.forge = &fakeForge{}
	codebaseConfig(t, s, "https://codebase.example.test", "jwt")
	var asked []string
	s.codebaseReview = func(_ context.Context, id repository.Identity, link repository.TaskLink, token string) (repository.ReviewStatus, error) {
		asked = append(asked, id.Path+"!"+link.Number+" "+token)
		return repository.ReviewStatus{State: repository.ReviewMerged, MergeCommit: "fedcba9876543210fedcba9876543210fedcba98"}, nil
	}
	h, _ := s.codeHostFor(context.Background(), "https://codebase.example.test/group/sub/project/merge_requests/2773")
	st, err := h.ReviewStatus(context.Background(), "https://codebase.example.test/group/sub/project/merge_requests/2773")
	if err != nil || st.State != repository.ReviewMerged {
		t.Fatalf("%+v %v", st, err)
	}
	if want := "group/sub/project!2773 jwt"; len(asked) != 1 || asked[0] != want {
		t.Fatalf("asked %q, want %q", asked, want)
	}
}
