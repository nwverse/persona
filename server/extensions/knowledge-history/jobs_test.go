package kbhistory

import (
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func TestSupervisedJobsHistoryBlocks(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		block, state, want string
		stop               bool
	}{
		{"not_approved", "resting", "waiting_confirmation", false}, {"widened", "idle", "waiting_confirmation", false},
		{"no_plan", "idle", "unknown", false}, {"needs_search_index", "error", "unknown", false},
		{"plan_unreadable", "", "failed", false}, {"selection_unavailable", "", "failed", false},
		{"done", "idle", "completed", false}, {"deferred", "", "resting", false}, {"error", "running", "failed", false},
		{"", "quiet", "resting", false}, {"", "retry_wait", "resting", false}, {"", "resting", "resting", false},
		{"", "paused", "resting", false}, {"", "stopped", "paused", false}, {"", "running", "paused", true},
		{"", "running", "running", false}, {"", "idle", "unknown", false}, {"", "error", "failed", false},
	} {
		j := jobSnapshot(c.block, sourceStatus{State: c.state, Until: now.Add(time.Hour)}, c.stop, now, now)
		if string(j.State) != c.want || c.want == "resting" && j.ResumeAt == nil {
			t.Errorf("%+v: %+v", c, j)
		}
	}
}

func TestSupervisedJobsPlanChangedBeforeRun(t *testing.T) {
	ht := newHistoryTest(t, &fakeHistory{chats: []history.HistoryChat{{ID: "g", Kind: "group"}}})
	ht.plan(true, nil)
	changeStatus(ht.data, testSource, func(st *sourceStatus) { st.State = "resting"; st.Until = time.Now().Add(time.Hour) })
	ht.selection(func(s *testSelection) { r := s.Messages.Rules["group"]; r.On = true; s.Messages.Rules["group"] = r })
	check := func(reason string) {
		jobs := ht.driver.JobSnapshots(t.Context())
		if len(jobs) != 1 || jobs[0].State != "waiting_confirmation" || jobs[0].ReasonCode != reason {
			t.Fatalf("%s: %+v", reason, jobs)
		}
	}
	check("widened")
	ht.run()
	if readStatus(ht.data)[testSource].State != "resting" {
		t.Fatal("preflight changed status")
	}
	check("not_approved")
}
