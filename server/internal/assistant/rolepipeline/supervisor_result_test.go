package rolepipeline

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const supervisorID = "conv_lead"

// supervisorHost keeps one pipeline behind a real compare-and-set and counts what a result sets off.
type supervisorHost struct {
	ManagerHost
	*testCASStore
	off         bool
	dispatched  int
	reviews     int
	dispatchErr error
}

func newSupervisorHost(p *assistantwire.RolePipeline) *supervisorHost {
	return &supervisorHost{testCASStore: newTestCASStore(p)}
}
func (h *supervisorHost) On(context.Context) bool { return !h.off }
func (h *supervisorHost) Load(context.Context, string) (*assistantwire.RolePipeline, error) {
	return h.load()
}
func (h *supervisorHost) Save(_ context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	return h.save(p, expected, now)
}
func (h *supervisorHost) Logf(string, ...any) {}
func (h *supervisorHost) Dispatch(context.Context, string, *assistantwire.RolePipeline) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dispatched++
	return h.dispatchErr
}
func (h *supervisorHost) MarkReviewState(context.Context, string, *assistantwire.RolePipeline, time.Time) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reviews++
	return nil
}
func (h *supervisorHost) Delivery(string) DeliveryHost { return nil }

func (h *supervisorHost) hand(in assistantwire.RolePipelineStageResult) (string, error) {
	return SupervisorResult(context.Background(), h, "t1", supervisorID, &in, time.Now())
}

func (h *supervisorHost) doc(t testing.TB) *assistantwire.RolePipeline {
	t.Helper()
	p, err := h.load()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

var devHead = strings.Repeat("b", 40)

// reviewNotStarted is a review that no Agent on the computer could start.
func reviewNotStarted(t *testing.T) *assistantwire.RolePipeline {
	t.Helper()
	p, now := testPipeline(t, 2), time.Now()
	for _, in := range []assistantwire.RolePipelineReceipt{
		{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "notes.md", Summary: "found it"},
		{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: devHead},
		{StageIndex: 2, Kind: assistantwire.RoleReceiptBlocked, Summary: "refused", NotStarted: assistantwire.RolePipelineNoReadonlyAgent},
	} {
		if _, err := Decide(p, in, now); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Second)
	}
	return p
}

func pass() assistantwire.RolePipelineStageResult {
	return assistantwire.RolePipelineStageResult{StageIndex: 2, Round: 1, Verdict: "pass", Reviewed: "read the diff, ran the unit tests", Head: devHead}
}

func TestSupervisorPassesAStageThatDidNotStart(t *testing.T) {
	h := newSupervisorHost(reviewNotStarted(t))
	note, err := h.hand(pass())
	if err != nil || !strings.Contains(note, "final stage passed") {
		t.Fatalf("%q, %v", note, err)
	}
	p := h.doc(t)
	last := p.Attempts[len(p.Attempts)-1]
	if p.State != assistantwire.RolePipelinePendingReview || !FinalPassed(p) || h.reviews != 1 || h.dispatched != 0 {
		t.Fatalf("state %s, reviews %d, dispatched %d", p.State, h.reviews, h.dispatched)
	}
	if last.Supervisor != supervisorID || last.Summary != "read the diff, ran the unit tests" || last.Head != devHead || last.Role != "@review" {
		t.Fatalf("the record does not say who reviewed what: %+v", last)
	}
	// The same call again, for example after a lost answer.
	if note, err := h.hand(pass()); err != nil || !strings.Contains(note, "recorded already") || h.reviews != 1 {
		t.Fatalf("repeated: %q, %v, reviews %d", note, err, h.reviews)
	}
	if got := len(h.doc(t).Attempts); got != len(p.Attempts) {
		t.Fatalf("recorded twice: %d attempts", got)
	}
}

func TestSupervisorSendsAStageBack(t *testing.T) {
	h := newSupervisorHost(reviewNotStarted(t))
	in := pass()
	in.Verdict, in.Findings = "changes", []string{"the retry loop still never resets"}
	if _, err := h.hand(in); err != nil {
		t.Fatal(err)
	}
	p := h.doc(t)
	if p.State != assistantwire.RolePipelineStateRework || p.Current != 1 || p.ReworkRounds != 1 || h.dispatched != 1 ||
		len(p.Reworks) != 1 || p.Reworks[0].Findings[0] != in.Findings[0] {
		t.Fatalf("%+v, dispatched %d", p, h.dispatched)
	}
	// The review comes round again: the first round's answer does not count for the second.
	if _, err := h.hand(pass()); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("a result of the earlier round: %v", err)
	}
}

func TestSupervisorTakesOverAStageHandedToIt(t *testing.T) {
	p := testPipeline(t, 2)
	p.StageSessions = []assistantwire.RolePipelineStageSession{{StageIndex: 0, MachineID: "box", SessionID: "s_look", At: time.Now()}}
	facts := TaskFacts{SupervisorSession: supervisorID, Lang: "en"}
	h := newSupervisorHost(p)
	in := assistantwire.RolePipelineStageResult{StageIndex: 0, Round: 1, Verdict: "pass", Reviewed: "traced it myself", ArtifactRef: "notes.md"}
	if _, err := h.hand(in); !errors.Is(err, ErrNotAllowed) || !strings.Contains(err.Error(), "only that Agent reports it") {
		t.Fatalf("an Agent has the stage: %v", err)
	}
	if held, _ := BlocksReview(h.doc(t)); !held {
		t.Fatal("a running stage does not hold back the review")
	}
	p = h.doc(t)
	if _, err := ApplyRecovery(p, assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionHandoffSupervisor}, facts, time.Now()); err != nil {
		t.Fatal(err)
	}
	if held, _ := BlocksReview(p); !held {
		t.Fatal("the supervisor was not told yet")
	}
	p.HandoffNotifiedAt = time.Now()
	if held, why := BlocksReview(p); held {
		t.Fatalf("the supervisor has it, and the task is still held back: %s", why)
	}
	if _, err := h.save(p, h.rev, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.hand(in); err != nil {
		t.Fatal(err)
	}
	p = h.doc(t)
	if p.Current != 1 || p.State != assistantwire.RolePipelineRunning || p.HandedOffToSupervisor || p.Supervisor != "" || h.dispatched != 1 {
		t.Fatalf("the pipeline did not go on by itself: %+v, dispatched %d", p, h.dispatched)
	}
	if held, _ := BlocksReview(p); !held {
		t.Fatal("the next stage does not hold back the review")
	}
	if _, err := Reporter(p, "box", "s_look"); err == nil {
		t.Fatal("the first stage's Agent may still report")
	}
}

func TestSupervisorAnswersAParallelStageAsAWhole(t *testing.T) {
	for _, verdict := range []string{"pass", "changes"} {
		t.Run(verdict, func(t *testing.T) {
			p := parallelPipeline(t, 2, "@review", "@qa")
			head := strings.Repeat("a", 40)
			if !SeatFailed(p, 1, "@review", "it could not start", time.Now()) {
				t.Fatal("the first seat did not fail")
			}
			if _, err := ApplyRecovery(p, assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionHandoffSupervisor},
				TaskFacts{SupervisorSession: supervisorID}, time.Now()); err != nil {
				t.Fatal(err)
			}
			h := newSupervisorHost(p)
			in := assistantwire.RolePipelineStageResult{StageIndex: 1, Round: 1, Verdict: verdict, Reviewed: "checked both", Head: head, Findings: []string{"a race"}}
			if _, err := h.hand(in); err != nil {
				t.Fatal(err)
			}
			p = h.doc(t)
			if verdict == "pass" && (p.State != assistantwire.RolePipelinePendingReview || !FinalPassed(p)) {
				t.Fatalf("%s, passed %v", p.State, FinalPassed(p))
			}
			if verdict == "changes" && (p.State != assistantwire.RolePipelineStateRework || p.Current != 0 || p.ReworkRounds != 1) {
				t.Fatalf("%s at %d, round %d", p.State, p.Current, p.ReworkRounds)
			}
			for i, a := range p.Attempts[len(p.Attempts)-2:] {
				if a.Supervisor != supervisorID || a.Role != p.Stages[1].ParallelRoles[i] {
					t.Fatalf("a seat's record: %+v", a)
				}
			}
		})
	}
}

// Every refusal says why and leaves the stored document as it was.
func TestSupervisorResultRefusals(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name string
		doc  func(*assistantwire.RolePipeline)
		in   func(*assistantwire.RolePipelineStageResult)
		want string
	}{
		{"another stage", nil, func(in *assistantwire.RolePipelineStageResult) { in.StageIndex = 1 }, "stage_index 2, round 1"},
		{"another round", nil, func(in *assistantwire.RolePipelineStageResult) { in.Round = 2 }, "stage_index 2, round 1"},
		{"another commit", nil, func(in *assistantwire.RolePipelineStageResult) { in.Head = strings.Repeat("c", 40) }, "exact produced commit " + devHead},
		{"no commit", nil, func(in *assistantwire.RolePipelineStageResult) { in.Head = "" }, "full commit head"},
		{"nothing looked at", nil, func(in *assistantwire.RolePipelineStageResult) { in.Reviewed = " " }, "what you looked at"},
		{"no verdict", nil, func(in *assistantwire.RolePipelineStageResult) { in.Verdict = "" }, "pass or changes"},
		{"changes without findings", nil, func(in *assistantwire.RolePipelineStageResult) { in.Verdict = "changes" }, "needs findings"},
		{"its Agent reported it blocked", func(p *assistantwire.RolePipeline) {
			p.Attempts[len(p.Attempts)-1].NotStarted = ""
			p.StageSessions = []assistantwire.RolePipelineStageSession{{StageIndex: 2, MachineID: "box", SessionID: "s_review", At: now.Add(time.Minute)}}
		}, nil, "only that Agent reports it"},
		{"an Agent is being started", func(p *assistantwire.RolePipeline) { p.Delivery = &assistantwire.RoleStageDelivery{Key: "k"} }, nil, "being started"},
		{"cancelled", func(p *assistantwire.RolePipeline) { p.State = assistantwire.RolePipelineCancelled }, nil, "no stage is waiting"},
		{"archived", func(p *assistantwire.RolePipeline) { p.ArchivedAt = now }, nil, "no stage is waiting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, in := reviewNotStarted(t), pass()
			if tc.doc != nil {
				tc.doc(p)
			}
			if tc.in != nil {
				tc.in(&in)
			}
			h := newSupervisorHost(p)
			before, _ := json.Marshal(h.doc(t))
			_, err := h.hand(in)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want %q in it", err, tc.want)
			}
			if after, _ := json.Marshal(h.doc(t)); string(after) != string(before) || h.dispatched+h.reviews != 0 {
				t.Fatalf("a refused result changed something:\n%s\n%s", before, after)
			}
		})
	}
	h := newSupervisorHost(reviewNotStarted(t))
	if _, err := SupervisorResult(t.Context(), h, "t1", supervisorID, nil, now); err == nil {
		t.Fatal("no result was taken for one")
	}
	h.off = true
	if _, err := h.hand(pass()); !errors.Is(err, ErrOff) {
		t.Fatalf("collaboration roles are off: %v", err)
	}
}

// Whatever kept the stage from starting is recorded as that, so that its supervisor can answer for it.
func TestAStageThatCouldNotStartSaysSo(t *testing.T) {
	last := func(p *assistantwire.RolePipeline) string { return p.Attempts[len(p.Attempts)-1].NotStarted }
	h := atReview(t)
	h.refusal = errors.New("the computer is offline")
	p, _ := h.snapshot()
	if err := HandoffStage(t.Context(), h, "t1", p, 2); err == nil {
		t.Fatal("the stage went on")
	}
	if p, _ = h.snapshot(); last(p) != assistantwire.RolePipelineStartRefused || !stageNotStarted(p) {
		t.Fatalf("no route to the computer: %+v", p.Attempts)
	}
	h = atReview(t)
	p, _ = h.snapshot()
	if err := PrepareDelivery(p, assistantwire.RolePipelineStageSession{StageIndex: 2, MachineID: "box", ReadOnly: true}, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	h.pipeline = p
	if err := FinishDelivery(t.Context(), h.Delivery("t1"), p.Delivery, "", "", errors.New("the computer refused"), time.Now()); err != nil {
		t.Fatal(err)
	}
	if p, _ = h.snapshot(); last(p) != assistantwire.RolePipelineStartRefused || !stageNotStarted(p) {
		t.Fatalf("the computer refused: %+v", p.Attempts)
	}
}

// A document from before the reason was kept: the stage was blocked and no Agent was ever bound to it in this round.
func TestStageNotStartedWithoutARecordedReason(t *testing.T) {
	p := reviewNotStarted(t)
	p.Attempts[len(p.Attempts)-1].NotStarted = ""
	if !stageNotStarted(p) {
		t.Fatal("never bound, and not told")
	}
	entered := p.Attempts[1].At
	p.StageSessions = []assistantwire.RolePipelineStageSession{{StageIndex: 2, MachineID: "box", SessionID: "s_old", At: entered.Add(-time.Hour)}}
	if !stageNotStarted(p) {
		t.Fatal("an Agent of an earlier round was taken for this one's")
	}
	p.StageSessions[0].At = entered
	if stageNotStarted(p) {
		t.Fatal("an Agent has the stage")
	}
}

func TestSupervisorIsToldWhenTheNextStageCannotStart(t *testing.T) {
	h := newSupervisorHost(reviewNotStarted(t))
	h.dispatchErr = errors.New("the computer is offline")
	in := pass()
	in.Verdict, in.Findings = "changes", []string{"x"}
	note, err := h.hand(in)
	if err != nil || !strings.Contains(note, "recorded") || !strings.Contains(note, "offline") {
		t.Fatalf("%q, %v", note, err)
	}
}

// Whatever the owner, the stage's Agent and the supervisor do in whichever order: a stage has at most one accepted result a
// round, the supervisor's counts only for a stage nobody had or that was handed to it, and a refusal changes nothing.
func TestSupervisorResultAmongOtherWriters(t *testing.T) {
	facts := TaskFacts{SupervisorSession: supervisorID, Lang: "en"}
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Unix(1_700_000_000, 0).UTC()
		p := testPipeline(t, 2)
		p.CreatedAt = now
		h := newSupervisorHost(p)
		put := func(p *assistantwire.RolePipeline) {
			if _, err := h.save(p, h.rev, now); err != nil {
				rt.Fatal(err)
			}
		}
		for range rapid.IntRange(1, 30).Draw(rt, "steps") {
			now = now.Add(time.Second)
			p := h.doc(t)
			active := p.State == assistantwire.RolePipelineRunning || p.State == assistantwire.RolePipelineStateRework
			switch rapid.SampledFrom([]string{"refused start", "bind", "agent", "blocked", "retry", "handoff", "supervisor", "supervisor"}).Draw(rt, "op") {
			case "refused start":
				if active && !p.HandedOffToSupervisor {
					if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: p.Current, Kind: assistantwire.RoleReceiptBlocked, Summary: "refused",
						NotStarted: assistantwire.RolePipelineStartRefused}, now); err == nil {
						put(p)
					}
				}
			case "bind":
				if active && !p.HandedOffToSupervisor && BindStageSession(p, assistantwire.RolePipelineStageSession{StageIndex: p.Current, MachineID: "box",
					SessionID: assistantwire.RolePipelineSessionID("s_" + p.Stages[p.Current].ID)}, now) {
					put(p)
				}
			case "agent", "blocked":
				if session, ok := StageSessionFor(p, p.Current); active && ok {
					if _, err := Reporter(p, "box", string(session.SessionID)); err == nil {
						in := rapidValidReceipt(rt, p)
						if _, err := Decide(p, in, now); err == nil {
							put(p)
						}
					}
				}
			case "retry", "handoff":
				action := assistantwire.RolePipelineRecoveryActionHandoffSupervisor
				if rapid.Bool().Draw(rt, "retry") {
					action = assistantwire.RolePipelineRecoveryActionRetryStage
				}
				if _, err := ApplyRecovery(p, assistantwire.RolePipelineRecoverRequest{Action: action}, facts, now); err == nil {
					put(p)
				}
			case "supervisor":
				in := assistantwire.RolePipelineStageResult{
					StageIndex: p.Current + rapid.SampledFrom([]int{0, 0, 0, 0, -1, 1}).Draw(rt, "stage off by"),
					Round:      p.ReworkRounds + 1 + rapid.SampledFrom([]int{0, 0, 0, 0, -1, 1}).Draw(rt, "round off by"),
					Verdict:    rapid.SampledFrom([]string{"pass", "pass", "changes", ""}).Draw(rt, "verdict"),
					Reviewed:   rapid.SampledFrom([]string{"read it", "read it", ""}).Draw(rt, "reviewed"),
					Head:       rapid.SampledFrom([]string{LastProducedHead(p), LastProducedHead(p), rapidFullHead(40, 'c'), ""}).Draw(rt, "head"),
					Findings:   []string{"fix this"}, ArtifactRef: "doc.md",
				}
				may := handoffClaimed(p) || stageNotStarted(p)
				repeated := supervisorRecorded(p, supervisorID, &in)
				before, _ := json.Marshal(p)
				_, err := SupervisorResult(t.Context(), h, "t1", supervisorID, &in, now)
				after := h.doc(t)
				raw, _ := json.Marshal(after)
				if (err != nil || repeated) && string(raw) != string(before) {
					rt.Fatalf("refused (%v) or repeated, and changed:\n%s\n%s", err, before, raw)
				}
				if err == nil && !repeated {
					if !may || in.StageIndex != p.Current || in.Round != p.ReworkRounds+1 {
						rt.Fatalf("took %+v for %s", in, before)
					}
					if last := after.Attempts[len(after.Attempts)-1]; last.Supervisor != supervisorID || last.Summary != in.Reviewed || !last.Accepted {
						rt.Fatalf("recorded as %+v", last)
					}
					if after.HandedOffToSupervisor {
						rt.Fatal("the pipeline is still the supervisor's")
					}
				}
			}
			accepted := map[[2]int]int{}
			for _, a := range h.doc(t).Attempts {
				if a.Accepted {
					accepted[[2]int{a.StageIndex, a.Round}]++
				}
			}
			for at, n := range accepted {
				if n > 1 {
					rt.Fatalf("stage %d has %d accepted results in round %d", at[0], n, at[1])
				}
			}
		}
	})
}

// The supervisor, twice, and the owner's retry at the same moment: one of them has the stage, and the others are told.
func TestSupervisorResultRacesTheOwnersRetry(t *testing.T) {
	for range 50 {
		h := newSupervisorHost(reviewNotStarted(t))
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() { _, _ = h.hand(pass()) })
		}
		wg.Go(func() {
			p, _ := h.load()
			if _, err := ApplyRecovery(p, assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionRetryStage}, TaskFacts{}, time.Now()); err == nil {
				_, _ = h.save(p, p.Revision, time.Now())
			}
		})
		wg.Wait()
		p := h.doc(t)
		passed := 0
		for _, a := range p.Attempts {
			if a.Accepted && a.StageIndex == 2 {
				passed++
			}
		}
		if retried := p.State == assistantwire.RolePipelineRunning; retried && passed != 0 || !retried && (passed != 1 || h.reviews != 1) {
			t.Fatalf("state %s, %d results, %d reviews", p.State, passed, h.reviews)
		}
	}
}
