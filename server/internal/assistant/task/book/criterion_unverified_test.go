package book

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestUnverifiedPRArtifactNeverProjectsAsMergedProof(t *testing.T) {
	const prURL = "https://github.com/example/demo/pull/42"
	now := time.Now().UTC()
	proofAt := now.Add(-time.Minute)

	task := Todo{
		PRStatus: &stages.TodoPRStatus{
			URL:       prURL,
			State:     "merged",
			HeadOID:   strings.Repeat("a", 40),
			CheckedAt: now,
		},
		OtherPRs: []stages.TodoPRStatus{{
			URL:       prURL,
			State:     "merged",
			HeadOID:   strings.Repeat("a", 40),
			CheckedAt: now,
		}},
		CriterionObservations: []assistantwire.CriterionArtifact{{
			Kind:           assistantwire.CriterionArtifactKindPr,
			URL:            prURL,
			CurrentHeadOid: strings.Repeat("a", 40),
			ObservedState:  assistantwire.CriterionObservedStateMerged,
			ObservedAt:     now.Format(time.RFC3339Nano),
		}},
	}

	unverified := db.TodoCriterion{
		Criterion:  "PR reviewed",
		State:      "met",
		At:         &proofAt,
		EvidenceAt: &proofAt,
		By:         "supervisor:conv1",
		Artifacts: []assistantwire.CriterionArtifact{{
			Kind:              assistantwire.CriterionArtifactKindPr,
			URL:               prURL,
			VersionUnverified: true,
		}},
	}
	view := CriterionView(task, unverified)
	if len(view.Artifacts) != 1 {
		t.Fatalf("artifacts = %+v", view.Artifacts)
	}
	got := view.Artifacts[0]
	if !got.VersionUnverified {
		t.Fatalf("VersionUnverified cleared on view: %+v", got)
	}
	if got.ObservedState != assistantwire.CriterionObservedStateUnknown {
		t.Fatalf("unverified PR artifact projected ObservedState = %q, want unknown (never merged)", got.ObservedState)
	}

	// Control: a valid head_oid that disagrees with an open observed PR head still becomes stale.
	openTask := Todo{
		PRStatus: &stages.TodoPRStatus{
			URL:       prURL,
			State:     "open",
			HeadOID:   strings.Repeat("b", 40),
			CheckedAt: now,
		},
	}
	pinned := db.TodoCriterion{
		Criterion:  "PR reviewed",
		State:      "met",
		At:         &proofAt,
		EvidenceAt: &proofAt,
		By:         "supervisor:conv1",
		Artifacts: []assistantwire.CriterionArtifact{{
			Kind:    assistantwire.CriterionArtifactKindPr,
			URL:     prURL,
			HeadOid: strings.Repeat("a", 40),
		}},
	}
	staleView := CriterionView(openTask, pinned)
	if !staleView.Artifacts[0].Stale || staleView.State != "pending" {
		t.Fatalf("mismatched valid head_oid should remain stale: %+v", staleView)
	}
}
