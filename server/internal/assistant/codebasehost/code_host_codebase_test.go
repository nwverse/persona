package codebasehost_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/codebasehost"
	"github.com/nwverse/persona/server/internal/assistant/repository"
)

// writeManager writes body as a manager.json of its own and returns its path.
func writeManager(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "manager.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func codebaseManager(t *testing.T, instance, tokenFile string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"codebase": map[string]any{"instances": []map[string]string{
		{"instance_url": instance, "token_file": tokenFile}}}})
	if err != nil {
		t.Fatal(err)
	}
	return writeManager(t, string(raw))
}

// recordingReview is a ReviewFunc that answers a fixed state and records what it was asked.
type recordingReview struct {
	state string
	asked []string
}

func (r *recordingReview) read(_ context.Context, id repository.Identity, link repository.TaskLink, token string) (repository.ReviewStatus, error) {
	r.asked = append(r.asked, id.InstanceURL+" "+id.Path+"!"+link.Number+" "+token)
	return repository.ReviewStatus{State: r.state}, nil
}

// For selects only https instances the manager.json names, host case-insensitively; there is no public default host.
func TestForSelectsConfiguredHost(t *testing.T) {
	path := writeManager(t, `{"codebase":{"instances":[{"instance_url":"https://Codebase.Example.Test/","token_file":"t"},`+
		`{"instance_url":"http://plain.example.test","token_file":"t"}]}}`)
	for host, want := range map[string]bool{
		"codebase.example.test": true,
		"plain.example.test":    false, // http is not accepted
		"codebase.example.org":  false, // no hard-coded default host
		"github.com":            false,
	} {
		h, ok := codebasehost.For(host, path, nil)
		if ok != want || ok && h.Name() != "Codebase" {
			t.Fatalf("For(%q) = %v, %v; want ok=%v", host, h, ok, want)
		}
	}
	if _, ok := codebasehost.For("codebase.example.test", writeManager(t, "{"), nil); ok {
		t.Fatal("an unreadable manager.json named an instance")
	}
	if _, ok := codebasehost.For("codebase.example.test", "", nil); ok {
		t.Fatal("no manager.json must not name an instance")
	}
}

// The three delivery states and a multi-level namespace URL reach the review function with the parsed identity.
func TestReviewStatusStatesAndNamespace(t *testing.T) {
	const base = "https://codebase.example.test"
	home := t.TempDir()
	t.Setenv("HOME", home)
	tokenFile := filepath.Join(home, "codebase.token")
	if err := os.WriteFile(tokenFile, []byte("raw-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := codebaseManager(t, base+"/", "~/codebase.token")
	for _, tc := range []struct {
		name  string
		state string
		url   string
		want  string
	}{
		{name: "merged multi-level namespace", state: repository.ReviewMerged,
			url: base + "/group/sub/project/merge_requests/2773", want: base + " group/sub/project!2773 raw-token"},
		{name: "open", state: repository.ReviewOpen,
			url: base + "/a/b/c/merge_requests/2800", want: base + " a/b/c!2800 raw-token"},
		{name: "closed", state: repository.ReviewClosed,
			url: base + "/team/app/merge_requests/2753", want: base + " team/app!2753 raw-token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &recordingReview{state: tc.state}
			h, ok := codebasehost.For("codebase.example.test", path, func() codebasehost.ReviewFunc { return r.read })
			if !ok {
				t.Fatal("instance not selected")
			}
			st, err := h.ReviewStatus(context.Background(), tc.url)
			if err != nil || st.State != tc.state {
				t.Fatalf("%+v %v", st, err)
			}
			if len(r.asked) != 1 || r.asked[0] != tc.want {
				t.Fatalf("asked %q, want %q", r.asked, tc.want)
			}
		})
	}
}

// A token_file may hold the Codebase CLI config.json with a userJwt field; the JWT is extracted, never the raw file.
func TestTokenFileAcceptsCLIConfig(t *testing.T) {
	dir := t.TempDir()
	cliConfig := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cliConfig, []byte(`{"userJwt":"jwt-from-cli","repoIdCache":{"x/y":"1"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	path := codebaseManager(t, "https://codebase.example.test", cliConfig)
	r := &recordingReview{state: repository.ReviewMerged}
	h, ok := codebasehost.For("codebase.example.test", path, func() codebasehost.ReviewFunc { return r.read })
	if !ok {
		t.Fatal("instance not selected")
	}
	if _, err := h.ReviewStatus(context.Background(), "https://codebase.example.test/a/b/merge_requests/1"); err != nil {
		t.Fatal(err)
	}
	if want := "jwt-from-cli"; len(r.asked) != 1 || !strings.Contains(r.asked[0], want) {
		t.Fatalf("asked %q without %q", r.asked, want)
	}
}

// Without a token the read fails with a clear, classifiable credential reason instead of an unauthenticated request.
func TestMissingTokenIsAnExplicitUnverifiedReason(t *testing.T) {
	t.Setenv("CODEBASE_CLI_USER_JWT", "")
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.token")
	path := codebaseManager(t, "https://codebase.example.test", missing)
	r := &recordingReview{state: repository.ReviewMerged}
	h, ok := codebasehost.For("codebase.example.test", path, func() codebasehost.ReviewFunc { return r.read })
	if !ok {
		t.Fatal("instance not selected")
	}
	_, err := h.ReviewStatus(context.Background(), "https://codebase.example.test/a/b/merge_requests/1")
	if !errors.Is(err, repository.ErrCredentialsMissing) {
		t.Fatalf("err = %v, want ErrCredentialsMissing", err)
	}
	if !strings.Contains(err.Error(), "token_file cannot be read") {
		t.Fatalf("error should say the token file is unreadable: %v", err)
	}
	if len(r.asked) != 0 {
		t.Fatalf("review must not be called without a token: %q", r.asked)
	}

	// Configured with no token_file and no environment token: the same sentinel with guidance.
	noTokenPath := writeManager(t, `{"codebase":{"instances":[{"instance_url":"https://codebase.example.test"}]}}`)
	h2, _ := codebasehost.For("codebase.example.test", noTokenPath, nil)
	_, err = h2.ReviewStatus(context.Background(), "https://codebase.example.test/a/b/merge_requests/1")
	if !errors.Is(err, repository.ErrCredentialsMissing) || !strings.Contains(err.Error(), "CODEBASE_CLI_USER_JWT") {
		t.Fatalf("err = %v, want credential-missing guidance", err)
	}
}

// CODEBASE_CLI_USER_JWT is the fallback when an instance names no token_file.
func TestEnvironmentTokenFallback(t *testing.T) {
	t.Setenv("CODEBASE_CLI_USER_JWT", "env-jwt")
	path := writeManager(t, `{"codebase":{"instances":[{"instance_url":"https://codebase.example.test"}]}}`)
	r := &recordingReview{state: repository.ReviewOpen}
	h, _ := codebasehost.For("codebase.example.test", path, func() codebasehost.ReviewFunc { return r.read })
	if _, err := h.ReviewStatus(context.Background(), "https://codebase.example.test/a/b/merge_requests/1"); err != nil {
		t.Fatal(err)
	}
	if len(r.asked) != 1 || !strings.Contains(r.asked[0], "env-jwt") {
		t.Fatalf("asked %q without env token", r.asked)
	}
}

// Non-PR links and an address on another instance are refused before the reader.
func TestReviewStatusRefuses(t *testing.T) {
	path := codebaseManager(t, "https://codebase.example.test", filepath.Join(t.TempDir(), "t"))
	h, _ := codebasehost.For("codebase.example.test", path, nil)
	ctx := context.Background()
	if _, err := h.ReviewStatus(ctx, "https://codebase.example.test/a/b/issues/1"); !errors.Is(err, repository.ErrNotReviewRequest) {
		t.Fatalf("issue link: %v", err)
	}
	if _, err := h.ReviewStatus(ctx, "https://other.example.test/a/b/merge_requests/1"); err == nil ||
		!strings.Contains(err.Error(), "not on the instance") {
		t.Fatalf("other instance: %v", err)
	}
}
