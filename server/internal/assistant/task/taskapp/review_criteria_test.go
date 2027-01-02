package taskapp

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestResolveReviewChecksRejectsInvalidSelectors(t *testing.T) {
	criteria := []string{"Check preview screen", "Check preview logs", "Record the deployed build", "Leave a note...", "Leave a note for the owner"}
	check := func(criterion string, evidence string) assistantwire.ReviewCheck {
		return assistantwire.ReviewCheck{Criterion: criterion, Met: true, Evidence: evidence}
	}
	indexed := check("", "indexed proof")
	indexed.Index = new(2)
	for _, tc := range []struct {
		name, want string
		checks     []assistantwire.ReviewCheck
	}{
		{name: "zero", checks: []assistantwire.ReviewCheck{{Index: new(0)}}, want: "index 0 is out of range"},
		{name: "out of range", checks: []assistantwire.ReviewCheck{{Index: new(6)}}, want: "index 6 is out of range"},
		{name: "ambiguous prefix", checks: []assistantwire.ReviewCheck{check("Check preview…", "proof")}, want: "prefix \"Check preview\" is ambiguous"},
		{name: "unknown prefix", checks: []assistantwire.ReviewCheck{check("Restart…", "proof")}, want: "matches no current done_when"},
		{name: "empty prefix", checks: []assistantwire.ReviewCheck{check("...", "proof")}, want: "prefix is empty"},
		{name: "duplicate index", checks: []assistantwire.ReviewCheck{indexed, indexed}, want: "duplicate checks"},
		{name: "index conflicts with exact text", checks: []assistantwire.ReviewCheck{check(criteria[1], "proof"), indexed}, want: "duplicate checks"},
		{name: "prefix conflicts with index", checks: []assistantwire.ReviewCheck{indexed, check("Check preview lo...", "proof")}, want: "duplicate checks"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ResolveReviewChecks(criteria, tc.checks); err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "nothing was written") {
				t.Fatalf("review error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestResolveReviewChecksReportsEveryIndependentSelectorError(t *testing.T) {
	criteria := []string{"Check preview screen", "Check preview logs", "Record the deployed build"}
	index := func(n int) assistantwire.ReviewCheck {
		return assistantwire.ReviewCheck{Index: &n, Met: true, Evidence: "proof"}
	}
	prefix := func(text string) assistantwire.ReviewCheck {
		return assistantwire.ReviewCheck{Criterion: text, Met: true, Evidence: "proof"}
	}
	t.Run("two bad indices in one refusal", func(t *testing.T) {
		checks := []assistantwire.ReviewCheck{index(6), index(0)}
		got, err := ResolveReviewChecks(criteria, checks)
		if got || err == nil {
			t.Fatalf("want refusal, got resolved=%v err=%v", got, err)
		}
		for _, want := range []string{
			"review checks: 2 problems",
			"(1) check 1 index 6 is out of range for 3 current done_when entries",
			"(2) check 2 index 0 is out of range for 3 current done_when entries",
			"use a done_when index from 1 to 3", "nothing was written",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("refusal %q lacks %q", err, want)
			}
		}
		if checks[0].Index == nil || checks[0].Criterion != "" || checks[1].Index == nil || checks[1].Criterion != "" {
			t.Fatalf("invalid batch mutated the checks slice: %+v", checks)
		}
	})
	t.Run("mixed independent prefix and index errors", func(t *testing.T) {
		checks := []assistantwire.ReviewCheck{
			index(9),
			prefix("Check preview…"),
			prefix("Restart…"),
			prefix("..."),
		}
		_, err := ResolveReviewChecks(criteria, checks)
		if err == nil {
			t.Fatal("want a refusal")
		}
		for _, want := range []string{
			"4 problems",
			"(1) check 1 index 9 is out of range",
			"(2) check 2 criterion prefix \"Check preview\" is ambiguous; use its done_when index",
			"(3) check 3 criterion prefix \"Restart\" matches no current done_when entry",
			"(4) check 4 criterion prefix is empty",
			"nothing was written",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("refusal %q lacks %q", err, want)
			}
		}
	})
	t.Run("single error keeps the historical message", func(t *testing.T) {
		_, err := ResolveReviewChecks(criteria, []assistantwire.ReviewCheck{index(6)})
		want := "check 1 index 6 is out of range for 3 current done_when entries; nothing was written"
		if err == nil || err.Error() != want {
			t.Fatalf("err = %v, want %q", err, want)
		}
	})
	t.Run("corrected batch resolves", func(t *testing.T) {
		checks := []assistantwire.ReviewCheck{index(1), prefix("Check preview lo…")}
		resolved, err := ResolveReviewChecks(criteria, checks)
		if err != nil || !resolved {
			t.Fatalf("corrected batch: resolved=%v err=%v", resolved, err)
		}
		if checks[0].Index != nil || checks[0].Criterion != criteria[0] {
			t.Fatalf("index selector not replaced: %+v", checks[0])
		}
		if checks[1].Criterion != criteria[1] || checks[1].Index != nil {
			t.Fatalf("prefix selector not replaced: %+v", checks[1])
		}
	})
}

func TestCriteriaReturnedScopeUsesNormalizedMatching(t *testing.T) {
	for _, text := range []string{"  Check preview  ", "Check\tpreview", "Check   preview", "Check\npreview"} {
		t.Run(text, func(t *testing.T) {
			doneWhen := []string{"Check preview", "Keep screenshot"}
			criteria := []db.TodoCriterion{
				{Criterion: "Check preview", State: "not_met", Evidence: "old proof", ReturnPending: true, ReturnReason: "Fix this item"},
				{Criterion: "Keep screenshot", State: "met", Evidence: "keep this proof"},
			}
			at := time.Now().UTC()
			criteria = ApplyReviewChecks(doneWhen, criteria, []assistantwire.ReviewCheck{{Criterion: text, Met: true, Evidence: "rechecked proof"}, {Criterion: "  Keep   screenshot ", Met: false, Evidence: "must not overwrite"}}, at, "supervisor:main")
			if criteria[0].State != "met" || criteria[0].Evidence != "rechecked proof" || !criteria[0].ReturnPending || criteria[0].ReturnReason != "Fix this item" {
				t.Fatalf("returned recheck silently dropped or scope cleared: %+v", criteria[0])
			}
			if criteria[1].State != "met" || criteria[1].Evidence != "keep this proof" {
				t.Fatalf("recheck changed an unrelated criterion: %+v", criteria[1])
			}
		})
	}
}

func TestReviewCriteriaWithModelLedPolicy(t *testing.T) {
	doneWhen := []string{"unit tests pass", "docs updated"}
	if err := CompleteReviewCriteriaError(doneWhen, nil); err == nil {
		t.Fatal("guided should refuse missing done_when checks")
	}
	if err := ModelLedReviewCriteriaError(doneWhen, "Verified test output and diff.", nil); err != nil {
		t.Fatalf("model_led should accept non-empty note: %v", err)
	}
	if err := ModelLedReviewCriteriaError(doneWhen, "", []assistantwire.ReviewCheck{{Criterion: "summary", Met: true, Evidence: "go test passed"}}); err != nil {
		t.Fatalf("model_led should accept check with evidence: %v", err)
	}
	if err := ModelLedReviewCriteriaError(doneWhen, "   ", nil); err == nil {
		t.Fatal("model_led must still refuse empty note and empty checks")
	}
}

// One refusal names every problem, so a single corrected review can pass (#36515).
func TestCompleteReviewCriteriaNamesEveryProblemAtOnce(t *testing.T) {
	doneWhen := []string{"Build", "Test", "Docs"}
	err := CompleteReviewCriteriaError(doneWhen, []assistantwire.ReviewCheck{
		{Criterion: "Build", Evidence: "red"}, {Criterion: "Old", Met: true, Evidence: "x"},
	})
	if err == nil {
		t.Fatal("want a refusal")
	}
	for _, want := range []string{"4 problems", `(1) current done_when "Build" is not met`, `(2) check 2 names unknown current done_when "Old"`,
		`(3) current done_when "Test" has no check`, `(4) current done_when "Docs" has no check`, "nothing was written"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q lacks %q", err, want)
		}
	}
	single := CompleteReviewCriteriaError(doneWhen[:1], nil)
	if want := `accepted: current done_when "Build" has no check; supply exactly one met check with non-empty evidence for every criterion; nothing was written`; single == nil || single.Error() != want {
		t.Fatalf("single problem = %v, want the unchanged %q", single, want)
	}
}

func TestCompleteReviewCriteriaRejectsInvalidChecks(t *testing.T) {
	doneWhen := []string{"Build", "Test"}
	valid := []assistantwire.ReviewCheck{{Criterion: doneWhen[0], Met: true, Evidence: "build proof"}, {Criterion: doneWhen[1], Met: true, Evidence: "test proof"}}
	for _, tc := range []struct {
		name   string
		checks []assistantwire.ReviewCheck
		want   string
	}{
		{name: "no checks", want: "has no check"},
		{name: "missing current criterion", checks: valid[:1], want: "has no check"},
		{name: "duplicate check", checks: []assistantwire.ReviewCheck{valid[0], valid[0], valid[1]}, want: "duplicate"},
		{name: "unknown criterion", checks: append(append([]assistantwire.ReviewCheck{}, valid...), assistantwire.ReviewCheck{Criterion: "old criterion", Met: true, Evidence: "old"}), want: "unknown current done_when"},
		{name: "blank criterion", checks: append(append([]assistantwire.ReviewCheck{}, valid...), assistantwire.ReviewCheck{Criterion: " ", Met: true, Evidence: "blank"}), want: "unknown current done_when"},
		{name: "unmet current criterion", checks: []assistantwire.ReviewCheck{valid[0], {Criterion: doneWhen[1], Evidence: "still missing"}}, want: "not met"},
		{name: "blank evidence", checks: []assistantwire.ReviewCheck{valid[0], {Criterion: doneWhen[1], Met: true, Evidence: " \n\t"}}, want: "non-empty evidence"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := CompleteReviewCriteriaError(doneWhen, tc.checks); err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "nothing was written") {
				t.Fatalf("complete review error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestAllCriteriaEvidenced(t *testing.T) {
	if AllCriteriaEvidenced(nil) {
		t.Fatal("no criteria must not count as all evidenced")
	}
	if AllCriteriaEvidenced([]db.TodoCriterion{{State: "met"}, {State: "met"}}) != true {
		t.Fatal("all met -> true")
	}
	if AllCriteriaEvidenced([]db.TodoCriterion{{State: "met"}, {State: "not_met"}}) {
		t.Fatal("one not_met -> false")
	}
	if AllCriteriaEvidenced([]db.TodoCriterion{{State: "pending"}}) {
		t.Fatal("pending -> false")
	}
	if !AllCriteriaEvidenced([]db.TodoCriterion{{State: "met", Artifacts: []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindPr, URL: "https://github.com/o/r/pull/1", VersionUnverified: true}}}}) {
		t.Fatal("a met criterion must not reopen a finished task because its PR version is unverified")
	}
}
