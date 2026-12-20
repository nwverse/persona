package decisionbrief

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSubstantiveBrief(t *testing.T) {
	for _, bad := range []string{"", "   ", "---", "?!", "N/A", "None", "TBD", "placeholder"} {
		if err := Check("none", bad, "Ship"); err == nil || !strings.Contains(err.Error(), "new_context") {
			t.Errorf("context %q: %v", bad, err)
		}
		if err := Check("none", "Tests passed", bad); err == nil || !strings.Contains(err.Error(), "recommend") {
			t.Errorf("recommendation %q: %v", bad, err)
		}
	}
	for _, prior := range []string{"none", "Not previously discussed", "Wait until Friday"} {
		if err := Check(prior, "Tests passed", "Ship"); err != nil {
			t.Error(err)
		}
	}
	for _, prior := range []string{"-", "N/A", "tests PASSED!"} {
		if err := Check(prior, "Tests passed", "Ship"); err == nil {
			t.Errorf("accepted %q", prior)
		}
	}
	for _, action := range []string{"personal_unlock", "login", "second_factor", "experience_check", "spending"} {
		if err := CheckAskUser([]byte("{}"), "", action); err != nil {
			t.Error(err)
		}
	}
	if err := CheckAskUser([]byte("{}"), "internal", ""); err != nil {
		t.Error(err)
	}
}

const ask = `{"prior_decision":"none","new_context":"Tests passed","questions":[{"question":"Ship now?","recommend":"Ship","options":[{"label":"Ship"},{"label":"Wait"}]}]}`

func TestContentAcrossTools(t *testing.T) {
	for _, bad := range []string{"Ship NOW!", "none", "..."} {
		raw := strings.Replace(ask, "Tests passed", bad, 1)
		if err := CheckAskUser([]byte(raw), "owner", ""); err == nil || !strings.Contains(err.Error(), "new_context") {
			t.Errorf("%s: %v", raw, err)
		}
		if missing := (Policy{}).Review("none", bad, "Ship", "Ship now?", "", nil); len(missing) == 0 {
			t.Error(bad)
		}
	}
	if missing := (Policy{}).Review("none", "Tests passed", "Ship", "Ship now?", "-", nil); len(missing) == 0 {
		t.Fatal("placeholder reason")
	}
	if missing := (Policy{}).Review("none", "Tests passed", "Ship", "Ship now?", "", nil); len(missing) != 0 {
		t.Fatal(missing)
	}
}

func TestSharedAdmission(t *testing.T) {
	ix := proto.Interaction{ToolName: "ask_user", TodoID: "task", ToolInput: json.RawMessage(ask)}
	first := AskIntent(ix)
	options := []assistantwire.TodoDecisionOption{{Label: "Wait"}, {Label: "Ship"}}
	review := ReviewIntent("task", "SHIP now!", "tests PASSED.", options)
	if first != review || first.Key() == "" {
		t.Fatal("different fingerprints")
	}
	changed := ReviewIntent("task", "Ship now", "Tests failed", options)
	now := time.Unix(100, 0)
	var b Book
	b.Restore("pending", first)
	if err := b.Reserve("second", changed, now); err == nil {
		t.Fatal("replaced pending")
	}
	b.End("pending", false, now)
	if err := b.Reserve("second", review, now); err == nil {
		t.Fatal("repeated answer")
	}
	if err := b.Reserve("new", changed, now); err != nil {
		t.Fatal(err)
	}
	b.End("new", true, now)
	if err := b.Reserve("again", changed, now); err != nil {
		t.Fatal(err)
	}
	if err := b.Reserve("other", ReviewIntent("other", "Ship now", "Tests passed", options), now); err != nil {
		t.Fatal(err)
	}
	b.End("again", false, now)
	if err := b.Reserve("later", changed, now.Add(cooldown)); err != nil {
		t.Fatal(err)
	}
}

func TestReviewHistory(t *testing.T) {
	now := time.Unix(10000, 0)
	i := ReviewIntent("task", "Ship?", "Tests passed", nil)
	for _, tc := range []struct {
		key              string
		closed           time.Time
		withdrawn, block bool
	}{
		{"", time.Time{}, false, false},
		{i.Key(), time.Time{}, false, true},
		{i.Key(), now, false, true},
		{i.Key(), now.Add(-cooldown), false, false},
		{i.Key(), now, true, false},
		{ReviewIntent("task", "Ship?", "Tests failed", nil).Key(), now, false, false},
	} {
		err := i.History(1, true, now, func(int) (string, time.Time, time.Time, bool) {
			return tc.key, now.Add(-time.Hour), tc.closed, tc.withdrawn
		})
		if (err != nil) != tc.block {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}
