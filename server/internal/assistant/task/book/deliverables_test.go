package book

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestTaskDeliverablesPreferCurrentCriterionAndLatestChecks(t *testing.T) {
	a := assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindFile, MachineID: "box", Path: "/tmp/report.html"}
	image := assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindImage, MachineID: "box", Path: "/tmp/preview.png"}
	old := assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindURL, URL: "https://example.com/obsolete"}
	task := Todo{Supervision: &Supervision{Criteria: []db.TodoCriterion{{Criterion: "Report", Artifacts: []assistantwire.CriterionArtifact{a}}}, Reviews: []TaskReview{{Checks: []ReviewCheck{{Artifacts: []assistantwire.CriterionArtifact{old}}}}, {Checks: []ReviewCheck{{Artifacts: []assistantwire.CriterionArtifact{a, image}}}}}}}
	got := task.RegisteredDeliverables()
	if len(got) != 2 || got[0].Path != a.Path || got[1].Path != image.Path {
		t.Fatalf("products = %+v", got)
	}
}
