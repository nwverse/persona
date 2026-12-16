package model_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/bgjob/model"
)

func TestSupervisedJobsKeys(t *testing.T) {
	for _, tc := range []struct{ kind, target, key, source, tool, want string }{
		{"builtin", "kb_history", "", "archive", "", "builtin|kb_history||archive|"},
		{"extension_rpc", "example", "import", "", "", "extension_rpc|example|import||"},
		{"extension_read_tool", "example", "", "", "batch_status", "extension_read_tool|example|||batch_status"},
	} {
		k := model.DedupKey(model.ParseProbe(tc.kind, tc.target), model.ParseSelector(tc.key, tc.source, tc.tool))
		if k.Wire() != tc.want {
			t.Fatal(k)
		}
	}
	if model.ParseSelector("x|y", "", "") == model.ParseSelector("x", "y|", "") {
		t.Fatal("separator collision")
	}
}

func TestSupervisedJobsDecisions(t *testing.T) {
	for _, tc := range []struct {
		state, old, want string
		age, until       int64
		resume, moved    bool
	}{
		{"running", "healthy", "stalled", 900, 0, false, false},
		{"running", "stalled", "stalled", 0, 0, false, false},
		{"running", "stalled", "healthy", 901, 0, false, true},
		{"running", "waiting_confirmation", "healthy", 9000, 0, false, false},
		{"resting", "healthy", "healthy", 9000, 3600, true, false},
		{"resting", "healthy", "healthy", 9000, -900, true, false},
		{"resting", "healthy", "resting_overdue", 9000, -901, true, false},
		{"resting", "healthy", "stalled", 0, 0, false, false},
		{"resting", "healthy", "stalled", 0, 86401, true, false},
		{"unknown", "healthy", "healthy", 86400, 0, false, false},
	} {
		a := model.Decide(model.ParseObservation(tc.state, tc.old, tc.resume, tc.moved), model.ParseWindow(tc.age, tc.until, 900, 86400))
		if a.Wire() != tc.want {
			t.Fatalf("%+v: %v", tc, a)
		}
	}
	for _, state := range []string{"waiting_confirmation", "paused", "failed", "probe_error", "completed"} {
		if a := model.Decide(model.ParseObservation(state, "healthy", false, false), model.ParseWindow(0, 0, 900, 86400)); a.Wire() != state {
			t.Fatal(a)
		}
	}
	if model.ParseProgress(false, true, true).Advanced() || !model.ParseProgress(false, true, false).Advanced() {
		t.Fatal("heartbeat policy")
	}
	if model.ParseRoute("main", "other", "main", false).Escalates() {
		t.Fatal("main escalated to itself")
	}
	if route := model.ParseRoute("lead", "space", "main", true); !route.Hidden() || model.EscalationTarget(route).Wire() != "space" {
		t.Fatal("skipped parent")
	}
	for n, delay := range []int64{1800, 7200, 21600, 43200, 43200} {
		if model.ParseReminder(n+1, delay-1).Due() || !model.ParseReminder(n+1, delay).Due() {
			t.Fatal(n)
		}
	}
	for _, s := range []string{"password=example", "Bearer example", "api-key: example", "https://user:pass@example.com", "token=example"} {
		if model.ParseText(s).Wire() != "[redacted]" {
			t.Fatal("credential in text")
		}
	}
	s := model.ParseText(strings.Repeat("界", 100)).Wire()
	if len(s) != 255 || !utf8.ValidString(s) {
		t.Fatal(len(s))
	}
}
