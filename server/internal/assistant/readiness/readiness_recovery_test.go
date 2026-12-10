package readiness

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/readiness"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestReadinessRecoveryRepeatedReadsDoNotRewriteEvidence(t *testing.T) {
	at := time.Now().Add(-time.Minute)
	_, s, st := readyMachine(t, proto.Session{SessionID: "m1", Assistant: true, Launcher: "claude",
		Status: proto.StatusDone, State: proto.StateIdle, LastText: "Recovered answer", UpdatedAt: at})
	seedReadinessFailure(t, s, at.Add(-time.Minute))
	getReadiness(t, s, "", "en")
	before := st.Puts()
	getReadiness(t, s, "", "en")
	getReadiness(t, s, "", "en")
	after := st.Puts()
	if before != after {
		t.Fatalf("unchanged readiness rewrote evidence: %d -> %d", before, after)
	}
	if got := s.readiness().RecordNow(context.Background()).Success.At; !got.Equal(at) {
		t.Fatalf("evidence timestamp changed: got %s, want %s", got, at)
	}
}

func TestReadinessRecoveryFailureWinsTimestampTie(t *testing.T) {
	at := time.Now().Add(-time.Minute)
	main := proto.Session{SessionID: "m1", Assistant: true, Launcher: "claude",
		Status: proto.StatusDone, State: proto.StateIdle, LastText: "Recovered answer", UpdatedAt: at}
	f, s, st := readyMachine(t, main)
	getReadiness(t, s, "", "en")
	seedReadinessFailure(t, s, at)
	main.Status, main.State = proto.StatusOffline, proto.StateOffline
	f.setSessions("server", main)
	r := getReadiness(t, newServiceOn(t, f, st), "", "en")
	if r.Ready || readinessStep(t, r, readiness.StepModel).Code != proto.TurnErrorAuthFailed {
		t.Fatalf("saved success hid a same-time failure: %+v", r)
	}
}
