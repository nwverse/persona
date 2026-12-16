package larkxdm

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

type refPromptHost struct{ dir string }

func (refPromptHost) Store() Store                                   { return nil }
func (refPromptHost) MachineID(context.Context) string               { return "m" }
func (h refPromptHost) KnowledgeDir() string                         { return h.dir }
func (refPromptHost) MemoryContents(context.Context, []string) (map[string]string, error) {
	return nil, nil
}
func (refPromptHost) Owner(context.Context) string                  { return "owner" }
func (refPromptHost) Locale(context.Context) string                 { return "zh-Hans" }
func (refPromptHost) Lang(context.Context) i18n.Lang                { return i18n.Lang("zh-Hans") }
func (refPromptHost) Logf(string, ...any)                           {}
func (refPromptHost) NewSessionID() string                           { return "s" }
func (refPromptHost) StartGuest(context.Context, string, string, string, string) error {
	return nil
}
func (refPromptHost) StartResearchGuest(context.Context, string, string, string, string, []string, string) error {
	return nil
}
func (refPromptHost) SendOnce(context.Context, string, string, string, string) error { return nil }
func (refPromptHost) KnowsSession(context.Context, string, string, string) bool       { return false }
func (refPromptHost) Audit(context.Context, string, string, assistantwire.LarkxDMGuestTurn, string) {
}
func (refPromptHost) SendAnswer(context.Context, string, string, string) error { return nil }
func (refPromptHost) RaiseDecision(context.Context, assistantwire.OutsideDecisionRequest) (string, error) {
	return "", nil
}
func (refPromptHost) WithdrawDecision(context.Context, string) error { return nil }
func (refPromptHost) ReviewModel(context.Context, string, string, string) (string, string, error) {
	return "", "", nil
}

// TestLoadReferenceCarriesSelectedSlugsIntoPrompt pins the full wiring that #32646 broke: a slug parsed from
// guest_dm_project_summaries must be read from the knowledge directory and rendered as a project source in the
// first guest prompt. It is the deterministic counterpart of the receive.go turn-carriage test.
func TestLoadReferenceCarriesSelectedSlugsIntoPrompt(t *testing.T) {
	root := t.TempDir()
	slug := "the-next-space-metric-refactor"
	dir := filepath.Join(root, "projects", slug)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const marker = "SELECTED_PROJECT_SUMMARY_MARKER_7f3a"
	if err := os.WriteFile(filepath.Join(dir, "summary.md"), []byte("# Summary\n\n"+marker+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	s := &Service{host: refPromptHost{dir: root}}
	bundle, err := s.loadReference(context.Background(), assistantwire.LarkxDMGuestTurn{
		ProjectSlugs: []string{slug},
	})
	if err != nil {
		t.Fatalf("loadReference: %v", err)
	}
	if len(bundle.projects) != 1 || bundle.projects[0].ID != "projects/"+slug {
		t.Fatalf("projects = %+v", bundle.projects)
	}
	if !strings.Contains(bundle.projects[0].Text, marker) {
		t.Fatalf("project text missing marker: %q", bundle.projects[0].Text)
	}

	rendered := prompts.RenderLarkxDMGuestTurn(prompts.LarkxDMGuestTurn{
		Language: "zh-Hans", Owner: "owner", Max: 3000,
		RequestID: "req-1", Question: "progress?",
		Projects: bundle.projects, OwnerNote: "boundary",
	})
	if !strings.Contains(rendered, "--- projects/"+slug+" ---") {
		t.Fatalf("rendered prompt missing project source header:\n%s", rendered)
	}
	if !strings.Contains(rendered, marker) {
		t.Fatalf("rendered prompt missing selected summary text:\n%s", rendered)
	}
}
