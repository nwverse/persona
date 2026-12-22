package memorydream

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

// Only a lesson of a known kind with text is kept, each text once, at most three; one that would carry a credential is
// dropped rather than stored.
func TestTidyLessons(t *testing.T) {
	var r LessonReply
	if err := json.Unmarshal([]byte(`{"lessons":[
		{"kind":"improvement","text":"  Run the focused test\nfirst. ","same_as":" lesson-a "},
		{"kind":"improvement","text":"run the focused test first"},
		{"kind":"rule","text":"Not a kind."},
		{"kind":"missing_context","text":"Use API_KEY=sk-abcdefghijklmnopqrstuvwx for staging."},
		{"kind":"wasted_step","text":""},
		{"kind":"wasted_step","text":"Skip the full rebuild."},
		{"kind":"repeated_mistake","text":"Check the landscape layout."},
		{"kind":"missing_context","text":"A fourth lesson."}]}`), &r); err != nil {
		t.Fatal(err)
	}
	got := r.Found("", time.Time{}, nil)
	if len(got) != 3 || got[0] != kb.NewFoundLesson("improvement", "Run the focused test first.", "lesson-a") ||
		got[1].Text() != "Skip the full rebuild." || got[2].Text() != "Check the landscape layout." {
		t.Fatalf("tidy = %+v", got)
	}
}

func TestReflectRejectsUnverifiedLessonEvidence(t *testing.T) {
	procedure := reflectTestProcedure()
	now := time.Now()
	r := LessonReply{lessons: []lessonAnswer{{
		Kind: kb.LessonImprovement, Text: "Use the focused check.",
		Procedure: &procedure, Criterion: "The check passes", Evidence: "The check passed",
	}}}
	verified := assistantwire.ReviewCheck{Met: true, Criterion: "The check passes", Evidence: "The check passed"}
	plan := func(reply LessonReply, at time.Time, checks []assistantwire.ReviewCheck) []kb.ProjectMemoryRecord {
		return kb.PlanLessons(kb.ProjectLessons{}, "todo-case", "completion", now, reply.Found("todo-case", at, checks))
	}
	if got := plan(r, now, []assistantwire.ReviewCheck{verified}); len(got) != 1 || got[0].SOP == nil {
		t.Fatalf("verified evidence did not yield a case: %+v", got)
	}
	for _, tc := range []struct {
		name   string
		at     time.Time
		checks []assistantwire.ReviewCheck
	}{
		{"missing review", time.Time{}, nil},
		{"fabricated evidence", now, []assistantwire.ReviewCheck{{Met: true, Criterion: verified.Criterion, Evidence: "Different evidence"}}},
		{"failed check", now, []assistantwire.ReviewCheck{{Met: false, Criterion: verified.Criterion, Evidence: verified.Evidence}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := plan(r, tc.at, tc.checks); len(got) != 1 || got[0].SOP != nil {
				t.Fatalf("unverified model output gained a case: %+v", got)
			}
		})
	}
}
