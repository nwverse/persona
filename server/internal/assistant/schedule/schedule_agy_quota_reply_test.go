package schedule

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	agyQuotaText    = "You have exhausted your quota on this model."
	agyQuotaWarning = "⚠ " + agyQuotaText
)

func agyQuotaNotice(id string) proto.Item {
	return proto.Item{ID: id, Role: "assistant", Kind: proto.KindText, Text: "API Error: " + agyQuotaText}
}

// agyQuotaRow is the conversation after its turn ended; failed is the row once the node knows the turn's error.
func agyQuotaRow(sid string, failed bool) proto.Session {
	s := proto.Session{MachineID: "mac", SessionID: sid, Assistant: true, Status: proto.StatusDone, State: proto.StateUnread}
	if failed {
		s.TurnError, s.TurnErrorCode = agyQuotaText, proto.TurnErrorRateLimited
	}
	return s
}

func (f *stateWatcherFixture) outcome() (ScheduleRun, Task) {
	f.component.sched.Mu.Lock()
	defer f.component.sched.Mu.Unlock()
	return f.component.sched.Runs[0], f.component.sched.Tasks[0]
}

// agyQuotaWatch watches a recurring run whose prompt is in the conversation, after any earlier turn, and still at work.
func agyQuotaWatch(t *testing.T, runCtx context.Context, fresh bool, earlier []proto.Item) (*stateWatcherFixture, []proto.Item) {
	t.Helper()
	task := Task{ID: "patrol", Title: "Patrol", Prompt: "Report only new issues", Repeat: RepeatInterval, EveryMinutes: 120,
		Enabled: true, FreshEachRun: fresh}
	f := newWatcherWithPhase(t, runCtx, task, assistantwire.ScheduleRunning)
	f.host.mu.Lock()
	f.host.lastTurn = true
	f.host.mu.Unlock()
	turn := append(slices.Clone(earlier), f.prompt)
	f.host.setItems(turn...)
	working := agyQuotaRow(f.sid, false)
	working.Status, working.State = proto.StatusWorking, proto.StateWorking
	f.base.SetSessions("mac", working)
	synctest.Wait()
	<-time.After(2 * f.component.TurnPoll())
	synctest.Wait()
	return f, turn
}

func agyEarlierTurn(reply string) []proto.Item {
	return []proto.Item{
		{ID: "u-earlier", Role: "user", Kind: proto.KindText, Text: "Earlier request"},
		{ID: "a-earlier", Role: "assistant", Kind: proto.KindText, Text: reply},
		{ID: "td-earlier", Role: "system", Kind: TurnDurationKind},
	}
}

// #53376: a recurring run whose only reply is the exhausted-quota error was stored as succeeded when the first ended
// snapshot still carried agy's raw warning line and the node had not reported the turn error yet.
func TestRecurringRunWithOnlyAgyQuotaErrorFails(t *testing.T) {
	for _, chat := range []struct {
		name    string
		earlier []proto.Item
	}{
		{name: "fresh conversation"},
		{name: "reused conversation", earlier: agyEarlierTurn("Earlier report: all healthy.")},
	} {
		for _, evidence := range []struct {
			name string
			late bool
		}{
			{name: "error present at once"},
			{name: "error after the first ended snapshot", late: true},
		} {
			t.Run(chat.name+"/"+evidence.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					runCtx, cancel := context.WithCancel(t.Context())
					defer func() { cancel(); synctest.Wait() }()
					f, turn := agyQuotaWatch(t, runCtx, chat.earlier == nil, chat.earlier)
					failed := append(slices.Clone(turn), agyQuotaNotice("a-error"), turnDurationItem())
					if evidence.late {
						f.host.setItems(append(slices.Clone(turn),
							proto.Item{ID: "a-warning", Role: "assistant", Kind: proto.KindText, Text: agyQuotaWarning}, turnDurationItem())...)
						f.base.SetSessions("mac", agyQuotaRow(f.sid, false))
					} else {
						f.host.setItems(failed...)
						f.base.SetSessions("mac", agyQuotaRow(f.sid, true))
					}
					for range 20 {
						<-time.After(f.component.TurnPoll())
						synctest.Wait()
						run, stored := f.outcome()
						if run.Phase == assistantwire.ScheduleSucceeded || stored.LastPhase == assistantwire.ScheduleSucceeded {
							t.Fatalf("a quota error became a success: run=%s task=%s", run.Phase, stored.LastPhase)
						}
					}
					f.host.setItems(failed...)
					f.base.SetSessions("mac", agyQuotaRow(f.sid, true))
					<-time.After(10 * f.component.TurnPoll())
					synctest.Wait()
					run, stored := f.outcome()
					if run.Phase != assistantwire.ScheduleFailed || run.Status != RunFailed || run.Error == "" {
						t.Fatalf("run = %s/%s %q, want failed with the quota error", run.Status, run.Phase, run.Error)
					}
					if stored.LastPhase != assistantwire.ScheduleFailed || stored.LastStatus != RunFailed || stored.LastError == "" {
						t.Fatalf("task summary = %s/%s %q, want failed with the quota error", stored.LastStatus, stored.LastPhase, stored.LastError)
					}
				})
			})
		}
	}
}

// A report about the error (#30005) and an error left by an earlier turn (#29440) are not this run's failure.
func TestRecurringRunWithAgyQuotaTextThatIsNotItsErrorSucceeds(t *testing.T) {
	for _, tc := range []struct {
		name    string
		earlier []proto.Item
		report  string
	}{
		{name: "report quotes the warning", report: "One job failed with:\n\n" + agyQuotaWarning + "\n\nIts rerun passed."},
		{name: "report opens with the sentence", report: agyQuotaText + " That is what one job said; its rerun passed."},
		{name: "report opens with the warning line", report: agyQuotaWarning + "\n\nThat is what one job said; its rerun passed."},
		{name: "earlier turn ended in the warning", earlier: agyEarlierTurn(agyQuotaWarning), report: "No new issues."},
		{name: "earlier turn ended in the error", earlier: agyEarlierTurn("API Error: " + agyQuotaText), report: "No new issues."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runCtx, cancel := context.WithCancel(t.Context())
				defer func() { cancel(); synctest.Wait() }()
				f, turn := agyQuotaWatch(t, runCtx, tc.earlier == nil, tc.earlier)
				f.host.setItems(append(slices.Clone(turn),
					proto.Item{ID: "a-report", Role: "assistant", Kind: proto.KindText, Text: tc.report}, turnDurationItem())...)
				f.base.SetSessions("mac", agyQuotaRow(f.sid, false))
				<-time.After(20 * f.component.TurnPoll())
				synctest.Wait()
				run, stored := f.outcome()
				if run.Phase != assistantwire.ScheduleSucceeded || run.Status != RunOK {
					t.Fatalf("run = %s/%s %q, want succeeded", run.Status, run.Phase, run.Error)
				}
				if stored.LastPhase != assistantwire.ScheduleSucceeded || stored.LastStatus != RunOK {
					t.Fatalf("task summary = %s/%s %q, want succeeded", stored.LastStatus, stored.LastPhase, stored.LastError)
				}
			})
		})
	}
}

// The retry policy reads a code. The raw warning alone must give the one the node reports with the error, or a run
// failed before the node's report would skip the retry of a rate limit.
func TestAgyQuotaWarningTakesTheRateLimitPolicy(t *testing.T) {
	reported := agyQuotaRow("chat-quota", true)
	fromNode := isTransientTurnFailure(reported, models.SessionTurnErrorCode(reported), models.TurnErrorCode(reported.TurnError), reported.TurnError)
	fromText := isTransientTurnFailure(agyQuotaRow("chat-quota", false), "", models.TurnErrorCode(agyQuotaWarning), agyQuotaWarning)
	if !fromNode || !fromText {
		t.Fatalf("transient from the node's report = %v, from the warning alone = %v, want both", fromNode, fromText)
	}
}
