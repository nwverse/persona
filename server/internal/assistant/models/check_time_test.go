package models

import (
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/proto"
)

// The probe of a failing launcher is a real request to a model and may take minutes. A check of a Start card waits for it
// only in its own time and names the computer. The probe goes on: whoever joined it gets its result, and so does the next check.
func TestACheckLeavesALauncherProbeRunning(t *testing.T) {
	s, f := launcherHealthHubL2(t)
	s.RecordHealth(t.Context(), "l4", "work", HealthResult{Err: "broken", Source: "check"})
	delete(f.checks, "l4/work") // it works again
	release, entered := make(chan struct{}), make(chan struct{})
	checkHooksOnL2(f).onCheck = func(*serviceHost) {
		close(entered)
		<-release
	}
	var q platform.Questions
	check := platform.WithQuestions(t.Context(), &q, 0, 0)
	if _, got, checked := s.RecheckLauncherNow(check, "l4", "work"); got || checked {
		t.Fatalf("got %t, checked %t without waiting", got, checked)
	}
	if silent := q.Unanswered(check); len(silent) != 1 || silent[0] != "l4" {
		t.Errorf("unanswered: %v", silent)
	}
	<-entered
	joined := make(chan bool, 1)
	go func() {
		res, got, checked := s.RecheckLauncherNow(t.Context(), "l4", "work")
		joined <- res.Ok && got && checked
	}()
	waitForT5(t, "a start to join the probe", func() bool {
		s.health.Mu.Lock()
		defer s.health.Mu.Unlock()
		rc := s.health.Recheck[HealthKey("l4", "work")]
		return rc != nil && rc.Waiters >= 1
	})
	close(release)
	if !<-joined {
		t.Error("the start that joined the probe did not get its result")
	}
	if h, ok := s.LauncherHealth(t.Context(), "l4", "work"); !ok || h.State != HealthOK {
		t.Errorf("the launcher is still %+v", h)
	}
}

// What a Start card is checked by has another name after each change of the profiles, the provider in use or a computer's
// launchers, and the same one while nothing changes.
func TestCardRevisionFollowsEveryChange(t *testing.T) {
	c, h := newRoleLaunchComponent(t)
	put := func(key string, value any) {
		if err := h.MemStore().PutSetting(t.Context(), key, value); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]string{}
	for _, step := range []struct {
		name   string
		change func()
	}{
		{"at first", func() {}},
		{"another candidate", func() {
			put(ModelProfilesKey, ModelProfiles{Profiles: []ModelProfile{{ID: "work", Tiers: map[string]ModelTier{"dev": {Launcher: "codex"}}}}})
		}},
		{"another profile in use", func() { put(ModelProfileStateKey, ModelProfileState{Active: "work"}) }},
		{"a provider", func() {
			put(LaunchersManagedKey, []StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{Name: "gate", BaseURL: "https://gateway.example", Model: "default"}}})
			c.onSettingWritten(LaunchersManagedKey)
		}},
		{"a computer's launchers", func() { c.InvalidateLauncherListCache("box") }},
		{"a provider's models", func() { <-time.After(time.Millisecond); c.invalidateGatewayModelRows("gate") }},
	} {
		step.change()
		revision := fmt.Sprint(c.CardRevision(t.Context()))
		if before, ok := seen[revision]; ok {
			t.Errorf("%s: the same as %s", step.name, before)
		}
		seen[revision] = step.name
		if again := fmt.Sprint(c.CardRevision(t.Context())); again != revision {
			t.Errorf("%s: it changes by itself", step.name)
		}
	}
}
