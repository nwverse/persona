package rolepipeline

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Exercise the manager's locale boundary, including source text and protocol fields.
func TestStagePromptLanguages(t *testing.T) {
	for _, locale := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		t.Run(string(locale), func(t *testing.T) {
			p := testPipeline(t, 2)
			head := strings.Repeat("a", 40)
			p.StageHeads = []string{"", head, ""}
			p.Current = 2
			message := func() string {
				return StageMessage(p, p.Current, string(locale), "Review the retry", "Keep the identifier RetryV2.")
			}
			review := message()
			reworkPipeline := testPipeline(t, 2)
			reworkPipeline.Current = 1
			reworkPipeline.State = assistantwire.RolePipelineStateRework
			reworkPipeline.ReworkRounds = 1
			reworkPipeline.Reworks = []assistantwire.RolePipelineRework{{
				FromStage: 2, ToStage: 1, Round: 1,
				Findings: []string{"Guard nil state", "Audit sibling branches"}, Head: head,
			}}
			rework := StageMessage(reworkPipeline, 1, string(locale), "Review the retry", "Keep the identifier RetryV2.")
			p.HotSwaps = []assistantwire.RolePipelineHotSwap{{StageIndex: 2, FromRole: "@peer", ToRole: "@review", Reason: "Independent check"}}
			swap := message()
			p.HotSwaps[0].HandoffSent = true
			p.Stages[2].PersonalAgent = &assistantwire.RolePersonalAgent{AccountID: "example"}
			p.PersonalTurn = &assistantwire.RolePersonalTurn{ID: "turn-1"}
			personal := message()
			seat := VerifySeatMessage(p, 2, "review", "@peer", head, string(locale))
			got := strings.Join([]string{review, rework, swap, personal, seat}, "\n\n") + "\n"
			path := filepath.Join("testdata", "prompts", "stage."+string(locale)+".golden")
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Fatalf("%s differs (UPDATE_GOLDEN=1 rewrites it):\n%s", path, got)
			}
		})
	}
}

func TestNewSessionStageMessageOmitsContinueInSession(t *testing.T) {
	p := testPipeline(t, 2)
	p.Current = 1
	reuse := StageMessage(p, 1, "en", "Implement retry", "Keep notes.")
	fresh := NewSessionStageMessage(p, 1, "en", "Implement retry", "Keep notes.")
	if !strings.Contains(reuse, "Continue in this session and workspace; do not open a new session.") {
		t.Fatalf("StageMessage missing reuse wording:\n%s", reuse)
	}
	if strings.Contains(fresh, "Continue in this session and workspace; do not open a new session.") {
		t.Fatalf("NewSessionStageMessage contains misleading continue wording:\n%s", fresh)
	}
	if !strings.Contains(fresh, "Work in this session and workspace; do not open another session.") {
		t.Fatalf("NewSessionStageMessage missing new-session wording:\n%s", fresh)
	}
}
