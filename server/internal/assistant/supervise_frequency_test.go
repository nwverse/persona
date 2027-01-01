//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/proto"
)

func chooseFrequency(t *testing.T, s *Service, choice string) {
	t.Helper()
	code, view := putAssistant(t, s, `{"supervision_frequency":"`+choice+`"}`)
	failSupervisionIf(t, code != http.StatusOK || view["supervision_frequency"] != choice, "PUT %s: %d %v", choice, code, view["supervision_frequency"])
}

func TestSupervisionFrequencySetting(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	shows := func(when, frequency string, minutes int) {
		t.Helper()
		v := s.settings(t.Context())
		if got, m := supervisionFrequencyOf(v), supervisionIntervalMinutesOf(v); got != frequency || m != minutes {
			t.Fatalf("%s: %s and %d minutes, want %s and %d", when, got, m, frequency, minutes)
		}
	}
	shows("untouched", "immediate", 0)
	for _, body := range []string{
		`{"supervision_interval_minutes":-1}`, `{"supervision_interval_minutes":1441}`, `{"supervision_interval_minutes":2.5}`,
		`{"supervision_frequency":"custom"}`, `{"supervision_frequency":"hourly"}`, `{"supervision_frequency":"every_10","supervision_interval_minutes":10}`,
	} {
		code, _ := putAssistant(t, s, body)
		failSupervisionIf(t, code != http.StatusBadRequest, "%s was taken: %d", body, code)
	}
	put := func(body string) map[string]any {
		t.Helper()
		code, view := putAssistant(t, s, body)
		failSupervisionIf(t, code != http.StatusOK, "PUT %s: %d %v", body, code, view)
		return view
	}
	put(`{"supervision_digest_enabled":true}`)
	shows("the older digest", "custom", 0)
	view := put(`{"supervision_frequency":"every_30"}`)
	shows("a choice", "every_30", 30)
	failSupervisionIf(t, view["supervision_frequency"] != "every_30" || view["supervision_interval_minutes"] != 30.0, "the view does not show the choice")
	failSupervisionIf(t, s.settings(t.Context()).supervisionDigestOn(), "the older digest is still on beside the choice")
	put(`{"notes":"unrelated"}`)
	shows("another edit", "every_30", 30)
	put(`{"supervision_interval_minutes":45}`)
	shows("minutes of its own", "custom", 45)
	put(`{"supervision_batch_minutes":20,"supervision_frequency":"immediate"}`)
	shows("back to the default", "immediate", 0)
}

// With an interval, the interval alone spaces the rounds; without one, nothing of the policy changed.
func TestSupervisionIntervalReplacesTheDigestTiming(t *testing.T) {
	on, batch, interval := true, 15, 30
	v := Settings{SupervisionDigestEnabled: &on, SupervisionBatchMinutes: &batch}
	before := supervisionDigestPolicyOf(v)
	failSupervisionIf(t, before.Interval != 0 || before.Batch != 15*time.Minute, "without an interval: %+v", before)
	v.SupervisionIntervalMinutes = &interval
	p := supervisionDigestPolicyOf(v)
	failSupervisionIf(t, p.Interval != 30*time.Minute || p.Batch != 0 || p.TodoInterval != 0 || p.DedupWindow != before.DedupWindow, "with an interval: %+v", p)
}

func TestFollowUpIntervalSpacesRounds(t *testing.T) {
	const interval = 30 * time.Minute
	s, _, todo := newSupervisedService(t)
	now := time.Now()
	gate := func(at time.Time, signals ...supervisequeue.Signal) []supervisequeue.Signal {
		groups := map[string][]supervisequeue.Signal{"lead": signals}
		s.gateDigestBatchesForPolicy(t.Context(), []string{"lead"}, groups, at, supervisionDigestPolicy{Interval: interval}, 10*time.Minute)
		return groups["lead"]
	}
	review := func(key string) supervisequeue.Signal {
		return supervisequeue.Signal{Todo: todo.ID, Kind: supervisequeue.SigReview, Key: key, At: now}
	}
	failSupervisionIf(t, len(gate(now, review("first"))) != 1, "the first round waited")
	s.supervisionRoundStarted("lead", now)
	failSupervisionIf(t, len(gate(now.Add(29*time.Minute), review("second"))) != 0, "a round went 29 minutes after the last")
	held := s.supervise.pending[review("second").ID()]
	failSupervisionIf(t, held.BatchTo != "lead" || !held.BatchUntil.Equal(now.Add(interval)), "it waits until %v, want %v", held.BatchUntil, now.Add(interval))

	// A round that left the queue late moves the next one with it.
	s.supervisionRoundStarted("lead", now.Add(20*time.Minute))
	failSupervisionIf(t, len(gate(now.Add(31*time.Minute), review("second"))) != 0, "a round went 11 minutes after the last reached the conversation")
	failSupervisionIf(t, len(gate(now.Add(50*time.Minute), review("second"))) != 1, "the round still waits when the interval has passed")

	// What cannot wait takes along what does.
	s.supervisionRoundStarted("lead", now.Add(50*time.Minute))
	failSupervisionIf(t, len(gate(now.Add(51*time.Minute), review("third"))) != 0, "the third round did not wait")
	question := supervisequeue.Signal{Todo: todo.ID, Kind: supervisequeue.SigNeedsYou, Key: "question", At: now}
	failSupervisionIf(t, len(gate(now.Add(52*time.Minute), question)) != 2, "the question did not go with what waited")
}

func TestUrgentWorkDoesNotWaitForTheInterval(t *testing.T) {
	s, _, todo := newSupervisedService(t)
	now := time.Now()
	s.supervisionRoundStarted("lead", now)
	goes := func() bool {
		groups := map[string][]supervisequeue.Signal{"lead": {{Todo: todo.ID, Kind: supervisequeue.SigReview, Key: "done", At: now}}}
		s.gateDigestBatchesForPolicy(t.Context(), []string{"lead"}, groups, now, supervisionDigestPolicy{Interval: 30 * time.Minute}, 0)
		return len(groups["lead"]) == 1
	}
	edit := func(priority string, due time.Time) {
		s.todos.mu.Lock()
		defer s.todos.mu.Unlock()
		s.todos.todos[todo.ID].Priority, s.todos.todos[todo.ID].DueAt = priority, &due
	}
	failSupervisionIf(t, goes(), "an ordinary review did not wait")
	edit("normal", now.Add(2*time.Hour))
	failSupervisionIf(t, goes(), "a deadline after the next round did not wait")
	edit("normal", now.Add(20*time.Minute))
	failSupervisionIf(t, !goes(), "a deadline before the next round waited")
	edit("high", now.Add(2*time.Hour))
	failSupervisionIf(t, !goes(), "high-priority work waited")
}

// A round that waits in the queue when the interval has not passed stays there, goes at once with what cannot wait or
// when the owner asks for following up as it happens, and goes once.
func TestQueuedRoundWaitsForTheInterval(t *testing.T) {
	for name, tc := range map[string]struct {
		release func(*testing.T, *Service, string)
		tells   []string
	}{
		"a question": {func(t *testing.T, s *Service, todo string) {
			g := supervisequeue.Signal{Todo: todo, Kind: supervisequeue.SigReport, Report: supervisequeue.UpReportQuestion, Key: "question", Detail: "Which one?", At: time.Now()}
			keepPending(s, g)
			failSupervisionIf(t, !s.deliverDigest(t.Context(), s.settings(t.Context()), "conv1", []supervisequeue.Signal{g}, "", time.Now(), time.Time{}), "the question was not taken")
		}, []string{supervisequeue.SigStalled, supervisequeue.SigReport}},
		"another choice": {func(t *testing.T, s *Service, _ string) {
			chooseFrequency(t, s, "immediate")
		}, []string{supervisequeue.SigStalled}},
	} {
		t.Run(name, func(t *testing.T) {
			s, f, todo := newSupervisedService(t)
			chooseFrequency(t, s, "every_30")
			working := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking}
			f.setSessions("server", working)
			s.supervisionRoundStarted("conv1", time.Now())
			g := supervisequeue.Signal{Todo: todo.ID, Kind: supervisequeue.SigStalled, Key: "slow", Detail: "Nothing moved", Minutes: 50, At: time.Now()}
			s.queueRelay("conv1", digestRelayMsg([]supervisequeue.Signal{g}, time.Now()))
			before := len(f.noticesTo("conv1"))
			drainQueuedDigest(t, s, f)
			failSupervisionIf(t, len(f.noticesTo("conv1")) != before || s.relays.QueueCount("conv1") != 1, "the round did not wait")
			tc.release(t, s, todo.ID)
			waitFor(t, "the round", func() bool { return len(f.noticesTo("conv1")) == before+1 && s.relays.QueueCount("conv1") == 0 })
			notice := f.noticesTo("conv1")[before]
			failSupervisionIf(t, slices.ContainsFunc(tc.tells, func(kind string) bool { return !strings.Contains(notice, "signal="+kind) }), "the round lacks one of %v:\n%s", tc.tells, notice)
		})
	}
}

func TestAnotherChoiceAppliesToGatheredSignals(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	shortSupervise(t, s)
	chooseFrequency(t, s, "every_60")
	s.supervisionRoundStarted("conv1", time.Now())
	g := supervisequeue.Signal{Todo: todo.ID, Kind: supervisequeue.SigStalled, Key: "slow", Detail: "Nothing moved", Minutes: 50}
	before := len(assistantSendsTo(f, "conv1"))
	s.queueSignal(g)
	waitFor(t, "the signal to wait for its round", func() bool {
		s.supervise.mu.Lock()
		defer s.supervise.mu.Unlock()
		return s.supervise.pending[g.ID()].BatchUntil.After(time.Now().Add(50 * time.Minute))
	})
	chooseFrequency(t, s, "immediate")
	waitFor(t, "the round", func() bool { return len(assistantSendsTo(f, "conv1")) == before+1 })
	s.supervise.mu.Lock()
	defer s.supervise.mu.Unlock()
	failSupervisionIf(t, len(s.supervise.pending) != 0, "%d signals still wait", len(s.supervise.pending))
}
