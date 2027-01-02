package source

import (
	"encoding/json"
	"fmt"
	"testing"
)

// The rules an answer is held to.
func TestInboxGroupAnswerChecks(t *testing.T) {
	seen := map[string]groupEvent{"e1": {ID: "e1"}, "e0": {ID: "e0", Done: true}}
	fresh := []string{"m1", "m2"}
	ev := func(id, tier string) string {
		return fmt.Sprintf(`{"event":%q,"title":"示例","tier":%q}`, id, tier)
	}
	for name, c := range map[string]struct {
		answer string
		ok     bool
	}{
		"ok":             {`{"assign":[{"message":"m1","event":"e1"},{"message":"m2","event":"new:1"}],"events":[` + ev("e1", "fyi") + `,` + ev("new:1", "action") + `]}`, true},
		"continues done": {`{"assign":[{"message":"m1","event":"new:1"},{"message":"m2","event":"new:1"}],"events":[{"event":"new:1","title":"示例","tier":"fyi","continues":"e0"}]}`, true},
		"unassigned":     {`{"assign":[{"message":"m1","event":"e1"}],"events":[` + ev("e1", "fyi") + `]}`, false},
		"twice":          {`{"assign":[{"message":"m1","event":"e1"},{"message":"m1","event":"e1"},{"message":"m2","event":"e1"}],"events":[` + ev("e1", "fyi") + `]}`, false},
		"not new":        {`{"assign":[{"message":"m1","event":"e1"},{"message":"m9","event":"e1"}],"events":[` + ev("e1", "fyi") + `]}`, false},
		"unseen":         {`{"assign":[{"message":"m1","event":"e7"},{"message":"m2","event":"e7"}],"events":[` + ev("e7", "fyi") + `]}`, false},
		"done":           {`{"assign":[{"message":"m1","event":"e0"},{"message":"m2","event":"e0"}],"events":[` + ev("e0", "fyi") + `]}`, true},
		"bad tier":       {`{"assign":[{"message":"m1","event":"e1"},{"message":"m2","event":"e1"}],"events":[` + ev("e1", "urgent") + `]}`, false},
		"no title":       {`{"assign":[{"message":"m1","event":"e1"},{"message":"m2","event":"e1"}],"events":[{"event":"e1","tier":"fyi"}]}`, false},
		"undescribed":    {`{"assign":[{"message":"m1","event":"e1"},{"message":"m2","event":"new:1"}],"events":[` + ev("e1", "fyi") + `]}`, false},
		"continues open": {`{"assign":[{"message":"m1","event":"new:1"},{"message":"m2","event":"new:1"}],"events":[{"event":"new:1","title":"示例","tier":"fyi","continues":"e1"}]}`, false},
		"bad new name":   {`{"assign":[{"message":"m1","event":"new:x"},{"message":"m2","event":"new:x"}],"events":[` + ev("new:x", "fyi") + `]}`, false},
	} {
		var a groupAnswer
		if err := json.Unmarshal([]byte(c.answer), &a); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := CheckGroupAnswer(a, fresh, seen); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A valid answer can exceed the prompt's suggested number of new events.
	var a groupAnswer
	_ = json.Unmarshal([]byte(`{"assign":[{"message":"m1","event":"new:1"},{"message":"m2","event":"new:2"},{"message":"m3","event":"new:3"},
		{"message":"m4","event":"new:4"}],"events":[`+ev("new:1", "fyi")+`,`+ev("new:2", "fyi")+`,`+ev("new:3", "fyi")+`,`+ev("new:4", "fyi")+`]}`), &a)
	plan, err := CheckGroupAnswer(a, []string{"m1", "m2", "m3", "m4"}, seen)
	if err != nil || len(plan.Events()) != 4 {
		t.Errorf("four new events: plan %+v, err %v", plan, err)
	}
}

// A done event is a valid assignment target. The optional reopen flag is retained in the plan; omitted means reopen.
func TestInboxGroupAnswerReopen(t *testing.T) {
	seen := map[string]groupEvent{"e0": {ID: "e0", Done: true}}
	for _, tc := range []struct {
		name, field string
		want        *bool
	}{
		{name: "omitted"},
		{name: "true", field: `,"reopen":true`, want: func() *bool { v := true; return &v }()},
		{name: "false", field: `,"reopen":false`, want: func() *bool { v := false; return &v }()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := `{"assign":[{"message":"m1","event":"e0"}],"events":[{"event":"e0","title":"示例","tier":"fyi"` + tc.field + `}]}`
			var out groupAnswer
			if err := json.Unmarshal([]byte(answer), &out); err != nil {
				t.Fatal(err)
			}
			plan, err := CheckGroupAnswer(out, []string{"m1"}, seen)
			if err != nil || len(plan.Events()) != 1 {
				t.Fatalf("plan %+v, err %v", plan, err)
			}
			got := plan.Events()[0].Reopens()
			if (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
				t.Fatalf("reopen %v, want %v", got, tc.want)
			}
		})
	}
}
