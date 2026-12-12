package askround_test

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/proto"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestOralOutsideRequiresOptInMainOwnerWordsAndExactOption(t *testing.T) {
	options := []assistantwire.TodoDecisionOption{{ID: "approve", Label: "Approve"}, {ID: "hold", Label: "Hold"}}
	for _, tc := range []struct {
		name, option, said      string
		enabled, main, accepted bool
		storeErr                error
		want                    bool
	}{
		{name: "default rejection", option: "Approve", said: "Please approve", main: true},
		{name: "non main rejection", option: "Approve", said: "Please approve", enabled: true},
		{name: "missing owner words", option: "Approve", said: "  ", enabled: true, main: true},
		{name: "mismatched option", option: "Publish", said: "Please publish", enabled: true, main: true},
		{name: "label", option: "Approve", said: "Please approve", enabled: true, main: true, accepted: true, want: true},
		{name: "stable id", option: "approve", said: "Please approve", enabled: true, main: true, accepted: true, want: true},
		{name: "already answered", option: "Approve", said: "Please approve", enabled: true, main: true},
		{name: "persistence failure", option: "Approve", said: "Please approve", enabled: true, main: true, storeErr: errors.New("store unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			result, err := askround.OralOutside(context.Background(), "todo_od_trip", "main", tc.option, tc.said, options, tc.enabled, tc.main, func(ctx context.Context, a assistantwire.OutsideDecisionAnswer) (bool, error) {
				calls++
				if !askround.IsOral(ctx) || a.AnsweredBy != assistantwire.OutsideAnswerOralOwnerMain || a.Option != "Approve" || a.OptionID != "approve" || a.Text != "" || a.Response != "" || a.OralQuote != tc.said {
					t.Fatalf("lost oral provenance or exact option: %+v", a)
				}
				return tc.accepted, tc.storeErr
			})
			if (err == nil) != tc.want || tc.want && result == "" || !tc.want && result != "" {
				t.Fatalf("result=%q err=%v", result, err)
			}
			if (!tc.enabled || !tc.main || tc.said == "  " || tc.option == "Publish") && calls != 0 {
				t.Fatal("refused input reached persistence")
			}
			if askround.IsOral(context.Background()) {
				t.Fatal("oral provenance leaked")
			}
		})
	}
}

// A recommend is kept when it names one of the question's options, with or without a deadline; reversible as the
// asker said it.
func TestAskRecommendAndReversible(t *testing.T) {
	opts := []proto.QuestionOption{{Label: "A"}, {Label: "B"}}
	var a askround.DeadlineArgs
	_ = json.Unmarshal([]byte(`{"reversible":false,"questions":[{"recommend":" B "},{"recommend":"C"},{}]}`), &a)
	if got := []string{askround.Recommend(a, 0, opts), askround.Recommend(a, 1, opts), askround.Recommend(a, 2, opts), askround.Recommend(a, 3, opts)}; strings.Join(got, ",") != "B,,," {
		t.Fatalf("recommends %q", got)
	}
	var ix proto.Interaction
	askround.KeepDecision(&ix, a, askround.Deadline{})
	if ix.Deadline != nil || ix.Reversible == nil || *ix.Reversible {
		t.Fatalf("no deadline, reversible false: %+v %+v", ix.Deadline, ix.Reversible)
	}
	ix = proto.Interaction{}
	askround.KeepDecision(&ix, askround.DeadlineArgs{}, askround.Deadline{})
	if ix.Deadline != nil || ix.Reversible != nil {
		t.Fatalf("nothing said: %+v %+v", ix.Deadline, ix.Reversible)
	}
}
