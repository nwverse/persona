package prompts

import (
	"strings"
	"testing"
)

func TestRenderRoleStageNewSessionVsReuse(t *testing.T) {
	const continueSentence = "Continue in this session and workspace; do not open a new session."
	const newSessionSentence = "Work in this session and workspace; do not open another session."

	base := RoleStagePrompt{
		Language: "English",
		Index:    2,
		Total:    3,
		Role:     "@dev",
		Kind:     "implement",
		Title:    "Fix widget retry",
		Prompt:   "Implement the fix.",
		Commit:   true,
	}

	reuse := RenderRoleStage(base)
	if !strings.Contains(reuse, continueSentence) {
		t.Fatalf("reuse session prompt missing continue wording:\n%s", reuse)
	}
	if strings.Contains(reuse, newSessionSentence) {
		t.Fatalf("reuse session prompt unexpectedly got new-session wording:\n%s", reuse)
	}

	fresh := base
	fresh.NewSession = true
	gotFresh := RenderRoleStage(fresh)
	if strings.Contains(gotFresh, continueSentence) {
		t.Fatalf("new session prompt must not contain misleading continue wording:\n%s", gotFresh)
	}
	if !strings.Contains(gotFresh, newSessionSentence) {
		t.Fatalf("new session prompt missing new-session wording:\n%s", gotFresh)
	}
}
