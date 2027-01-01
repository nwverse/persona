package fleetinventory

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestStopsPastTurnEndAreChangesOfTheRow(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	row := func(status string, rev int64, fix ...func(*proto.Session)) *proto.Session {
		s := &proto.Session{SessionID: "s", Status: status, Rev: rev, UpdatedAt: now, Assistant: true}
		for _, f := range fix {
			f(s)
		}
		return s
	}
	failed := func(s *proto.Session) { s.TurnError = "agy acp exited (SIGTERM)" }
	restarted := func(s *proto.Session) { s.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopRestart} }
	said := func(kind string) func(*proto.Session) { return func(s *proto.Session) { s.TurnErrorKind = kind } }
	blamed := func(s *proto.Session) { s.FailureReason = "runtime_failed" }
	later := func(s *proto.Session) { s.UpdatedAt = now.Add(time.Second) }
	deleted := func(s *proto.Session) { s.SetDeleted(true) }
	nobody := func(*proto.Session) bool { return false }
	type listing struct {
		name        string
		was, is     *proto.Session // was nil: listed for the first time
		reconnected bool
		isAssistant func(*proto.Session) bool
		want        bool
	}
	listings := []listing{
		{name: "working to interrupted", was: row(proto.StatusWorking, 1), is: row(proto.StatusInterrupted, 2), want: true},
		{name: "interrupted, a later revision", was: row(proto.StatusInterrupted, 1), is: row(proto.StatusInterrupted, 2), want: true},
		{name: "offline to idle", was: row(proto.StatusOffline, 1), is: row(proto.StatusIdle, 1), want: true},
		{name: "interrupted to done", was: row(proto.StatusInterrupted, 1), is: row(proto.StatusDone, 1), want: true},
		{name: "unknown to idle", was: row(proto.StatusUnknown, 1), is: row(proto.StatusIdle, 1), want: true},
		{name: "idle on a new connection", was: row(proto.StatusIdle, 1), is: row(proto.StatusIdle, 1), reconnected: true, want: true},
		{name: "idle, a later revision", was: row(proto.StatusIdle, 1), is: row(proto.StatusIdle, 2), want: true},
		{name: "first listed with an error", is: row(proto.StatusIdle, 1, failed), want: true},
		{name: "first listed with only a kind of error", is: row(proto.StatusIdle, 1, said(proto.TurnErrorStopped)), want: true},
		{name: "first listed after a restart", is: row(proto.StatusIdle, 1, restarted), want: true},
		{name: "first listed idle", is: row(proto.StatusIdle, 1)},
		{name: "working to idle has its own path", was: row(proto.StatusWorking, 1), is: row(proto.StatusIdle, 2)},
		{name: "working to idle on a new connection too", was: row(proto.StatusWorking, 1), is: row(proto.StatusIdle, 2), reconnected: true},
		{name: "still working", was: row(proto.StatusWorking, 1), is: row(proto.StatusWorking, 2)},
		{name: "blocked to idle", was: row(proto.StatusBlocked, 1), is: row(proto.StatusIdle, 2)},
		{name: "starting", was: row(proto.StatusOffline, 1), is: row(proto.StatusIdle, 1, func(s *proto.Session) { s.Starting = true })},
		{name: "deleted", was: row(proto.StatusOffline, 1), is: row(proto.StatusIdle, 1, deleted)},
		{name: "not an assistant's", was: row(proto.StatusOffline, 1), is: row(proto.StatusIdle, 1, func(s *proto.Session) { s.Assistant = false })},
		{name: "an assistant's by its directory", was: row(proto.StatusOffline, 1), is: row(proto.StatusIdle, 1, func(s *proto.Session) { s.Assistant = false }),
			isAssistant: func(*proto.Session) bool { return true }, want: true},
	}
	// A node can learn how a turn stopped after it listed the stop, and then nothing else of the row changes.
	for _, status := range []string{proto.StatusInterrupted, proto.StatusIdle, proto.StatusDone} {
		listings = append(listings,
			listing{name: status + ", updated later", was: row(status, 1), is: row(status, 1, later), want: true},
			listing{name: status + ", a late error", was: row(status, 1), is: row(status, 1, failed), want: true},
			listing{name: status + ", a late error and kind", was: row(status, 1), is: row(status, 1, failed, said(proto.TurnErrorStopped)), want: true},
			listing{name: status + ", a late kind alone", was: row(status, 1), is: row(status, 1, said(proto.TurnErrorStopped)), want: true},
			listing{name: status + ", the same error of another kind", was: row(status, 1, failed, said(proto.TurnErrorTransient)),
				is: row(status, 1, failed, said(proto.TurnErrorStopped)), want: true},
			listing{name: status + ", a late stop cause", was: row(status, 1), is: row(status, 1, restarted), want: true},
			listing{name: status + ", no longer a failure", was: row(status, 1, blamed), is: row(status, 1), want: true},
			listing{name: status + ", the same evidence", was: row(status, 1, failed, said(proto.TurnErrorStopped), restarted),
				is: row(status, 1, failed, said(proto.TurnErrorStopped), restarted)},
		)
	}
	for _, tc := range listings {
		t.Run(tc.name, func(t *testing.T) {
			var l SessionList
			observe := func(s *proto.Session, reconnected bool) (Observation, []proto.Session) {
				rows := []proto.Session{*s}
				return Observe("mac", rows, now, nil, l.Previous("mac"), reconnected), rows
			}
			if tc.was != nil {
				first, _ := observe(tc.was, false)
				l.KeepObserved(first)
			}
			isAssistant := tc.isAssistant
			if isAssistant == nil {
				isAssistant = nobody
			}
			o, rows := observe(tc.is, tc.reconnected)
			got := o.StopsPastTurnEnd(rows, isAssistant)
			if (len(got) == 1) != tc.want || tc.want && !got[0].Assistant {
				t.Fatalf("stops = %+v, want one: %v", got, tc.want)
			}
			l.KeepObserved(o)
			if again, rows := observe(tc.is, false); len(again.StopsPastTurnEnd(rows, isAssistant)) != 0 {
				t.Error("the row listed again as it was is a stop again")
			}
		})
	}
}

func TestAdvancedRows(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name             string
		was              PriorTurn
		is               proto.Session
		resting, working bool
	}{
		{name: "rests with a later revision", was: PriorTurn{status: proto.StatusDone, rev: 1}, is: proto.Session{Status: proto.StatusIdle, Rev: 2}, resting: true},
		{name: "rests with other text", was: PriorTurn{status: proto.StatusIdle}, is: proto.Session{Status: proto.StatusIdle, LastText: "b"}, resting: true},
		{name: "rests unchanged", was: PriorTurn{status: proto.StatusIdle, rev: 1}, is: proto.Session{Status: proto.StatusIdle, Rev: 1}},
		{name: "stops", was: PriorTurn{status: proto.StatusWorking, rev: 1}, is: proto.Session{Status: proto.StatusIdle, Rev: 2}},
		{name: "starts", was: PriorTurn{status: proto.StatusDone, rev: 1}, is: proto.Session{Status: proto.StatusWorking, Rev: 2}, working: true},
		{name: "works on", was: PriorTurn{status: proto.StatusWorking, rev: 1}, is: proto.Session{Status: proto.StatusWorking, Rev: 2}, working: true},
		{name: "works on after a gap", was: PriorTurn{status: proto.StatusUnknown, workingBeforeUnknown: true, rev: 1}, is: proto.Session{Status: proto.StatusWorking, Rev: 2}, working: true},
		{name: "back from offline", was: PriorTurn{status: proto.StatusOffline, rev: 1}, is: proto.Session{Status: proto.StatusWorking, Rev: 2}},
		{name: "works unchanged", was: PriorTurn{status: proto.StatusWorking, rev: 1}, is: proto.Session{Status: proto.StatusWorking, Rev: 1, UpdatedAt: now}},
		{name: "works on without revisions", was: PriorTurn{status: proto.StatusWorking}, is: proto.Session{Status: proto.StatusWorking, UpdatedAt: now}, working: true},
		{name: "woken", was: PriorTurn{status: proto.StatusWorking, rev: 1}, is: proto.Session{Status: proto.StatusWorking, Rev: 1, WokeByTask: true}, working: true},
	} {
		if r, w := tc.was.RestingRowAdvanced(&tc.is), tc.was.WorkingRowAdvanced(&tc.is); r != tc.resting || w != tc.working {
			t.Errorf("%s: resting %v, working %v; want %v, %v", tc.name, r, w, tc.resting, tc.working)
		}
	}
}
