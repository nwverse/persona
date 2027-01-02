package assistant

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestExitErrorRequiresTheSameTranscriptReply(t *testing.T) {
	for _, initialRev := range []int64{0, 100} {
		id := "33333333-2222-3333-4444-555555555555"
		owner := &Owner{}
		e := NewExitError("Assistant process exited unexpectedly", proto.TurnErrorTransient, initialRev, "old")
		if !owner.RememberExitError(id, nil, e) {
			t.Fatal("the exit error was not retained")
		}
		row := proto.Session{SessionID: id, Status: proto.StatusIdle, Rev: initialRev + 40, LastText: "new reply"}
		owner.DecorateExitError(&row)
		if row.TurnError != "" {
			t.Fatalf("initialRev=%d: newer reply did not clear exit error: %q", initialRev, row.TurnError)
		}
	}
}

func TestLateEarlierProcessDoesNotClearTheLaterExitError(t *testing.T) {
	owner := &Owner{}
	first := appServer("conv", "first")
	second := appServer("conv", "second")
	owner.Register(first.ID(), "", first)
	owner.Register(second.ID(), "", second)
	first.WaitedFor()
	second.WaitedFor()
	if !owner.RememberExitError("conv", second, NewExitError("why the second ended", "", 0, "")) {
		t.Fatal("the later exit error was not retained")
	}
	owner.ClearExitErrorByProcess(first)
	row := proto.Session{SessionID: "conv", Status: proto.StatusIdle}
	owner.DecorateExitError(&row)
	if row.TurnError != "why the second ended" {
		t.Fatalf("the earlier process cleared the later exit error: %q", row.TurnError)
	}
	owner.ClearExitErrorByProcess(second)
	row = proto.Session{SessionID: "conv", Status: proto.StatusIdle}
	owner.DecorateExitError(&row)
	if row.TurnError != "" {
		t.Fatalf("the current process's own turn did not clear the error: %q", row.TurnError)
	}
}

func TestLateFailureAfterBothProcessesExit(t *testing.T) {
	s := seatAt(nil, "reader")
	old, next := appServer("conv", "one"), appServer("conv", "two")
	s.Publish(old)
	s.Publish(next)
	old.WaitedFor()
	next.WaitedFor()
	s.DetachReaped(next)
	s.DetachReaped(old)
	if s.owner.Session("conv") != nil || !s.owner.RememberExitError("conv", next, NewExitError("next", "", 0, "")) {
		t.Fatal("current exit was not retained")
	}
	if s.owner.RememberExitError("conv", old, NewExitError("late", "", 0, "")) || !s.owner.ExitErrorCurrent("conv", "next") {
		t.Fatal("the late exit overwrote its successor after both processes exited")
	}
}
