package frontlane

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/modapi"
)

func TestAnswer(t *testing.T) {
	for name, tc := range map[string]struct {
		replies []string // what the model says, call by call; "" is an error
		want    string
		reads   []modapi.OwnerMessageRead
		calls   int
	}{
		"from what is at hand":    {[]string{`{"answer":" Two left. "}`}, "Two left.", nil, 1},
		"after a look":            {[]string{`{"search":"flight"}`, `{"answer":"At nine."}`}, "At nine.", []modapi.OwnerMessageRead{modapi.OwnerMessageNotes}, 2},
		"one look at most":        {[]string{`{"search":"flight"}`, `{"search":"airport"}`, `{"answer":"no"}`}, "", []modapi.OwnerMessageRead{modapi.OwnerMessageNotes}, 2},
		"an answer needs no look": {[]string{`{"answer":"Two.","search":"more"}`}, "Two.", nil, 1},
		"it does not know":        {[]string{`{"answer":"","search":""}`}, "", nil, 1},
		"the model fails":         {[]string{""}, "", nil, 1},
		"it fails after a look":   {[]string{`{"search":"flight"}`, ""}, "", []modapi.OwnerMessageRead{modapi.OwnerMessageNotes}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			var reads []modapi.OwnerMessageRead
			var inputs []string
			m := modapi.OwnerMessage{Text: "How many?", Doing: "Sorting the inbox", Leads: []modapi.OwnerMessageLead{{ID: "lead-1", Title: "Website"}},
				Earlier: []modapi.OwnerMessageAnswered{{Said: "Which one?", Answer: "The blue one."}},
				Read: func(_ context.Context, what modapi.OwnerMessageRead, query string) string {
					reads = append(reads, what)
					return "<" + string(what) + query + ">" + strings.Repeat("x", 2*readMost)
				},
				Ask: func(_ context.Context, _, input string, out any) error {
					inputs = append(inputs, input)
					r := tc.replies[len(inputs)-1]
					if r == "" {
						return errors.New("no model")
					}
					return json.Unmarshal([]byte(r), out)
				}}
			if got := Answer(t.Context(), m); got != tc.want {
				t.Errorf("answer = %q, want %q", got, tc.want)
			}
			base := []modapi.OwnerMessageRead{modapi.OwnerMessageNow, modapi.OwnerMessageTodos, modapi.OwnerMessageFollowups}
			if !slices.Equal(reads, append(base, tc.reads...)) || len(inputs) != tc.calls {
				t.Errorf("read %v in %d calls", reads, len(inputs))
			}
			for i, in := range inputs {
				for _, part := range []string{"How many?", "Sorting the inbox", "Website", "The blue one.", "<todos>", "<followups>"} {
					if !strings.Contains(in, part) {
						t.Errorf("call %d does not have %q", i, part)
					}
				}
				if strings.Contains(in, "<notesflight>") != (i == 1) || strings.Contains(in, "lead-1") || len(in) > 5*readMost {
					t.Errorf("call %d has the wrong material", i)
				}
			}
		})
	}
}
