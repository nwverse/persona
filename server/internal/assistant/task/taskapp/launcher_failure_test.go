package taskapp

import (
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestAnotherLauncherIsSuggestedWhenThisOneTakesNoPlan(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{i18n.Err("assistant-tasks.plan_mode_required", i18n.Args{"launcher": "omp"}), true},
		{i18n.Err("assistant-tasks.request_new_plan"), false},
		{&rpc.Error{Code: "bad_params", Message: "no"}, false},
		{nil, false},
	} {
		if got := LauncherSpecificFailure(tc.err); got != tc.want {
			t.Errorf("%v: %t, want %t", tc.err, got, tc.want)
		}
	}
}

func TestLaunchersToTryPutsTheOneThatRanFirst(t *testing.T) {
	ran := func() string { return "ran" }
	model := errors.New("Unknown model ID")
	if !modelRouteFailure(model) {
		t.Fatal("not a model failure")
	}
	for _, tc := range []struct {
		err          error
		others, want []string
	}{
		{model, []string{"a", "b", "c"}, []string{"ran", "a", "b"}},
		{model, []string{"ran", "b"}, []string{"ran", "b"}},
		{errors.New("no"), []string{"a"}, []string{"a"}},
	} {
		if got := LaunchersToTry(tc.err, tc.others, ran, 3); !slices.Equal(got, tc.want) {
			t.Errorf("%v: %v, want %v", tc.err, got, tc.want)
		}
	}
	if got := LaunchersNodeNamed(true, "readonly_unsupported", "a,b,c,d", 3); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("named %v", got)
	}
	if got := LaunchersNodeNamed(false, "readonly_unsupported", "a", 3); got != nil {
		t.Errorf("a writable start is offered %v", got)
	}
}
