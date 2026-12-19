package compactbeforeinput

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// An Assistant conversation's soft window is due at its turns' ends; before an input only close to the hard limit,
// and below the soft window never (#35565).
func TestAgyWarmDueMovesOffTheSendPath(t *testing.T) {
	const soft, window = 400_000, 1_000_000
	ended := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	now := ended.Add(15 * time.Second)
	for _, tc := range []struct {
		name                string
		tokens, window      int
		atTurnEnd, preInput bool
	}{
		{"close to the hard limit", 850_000, window, true, true},
		{"over the soft window", 849_999, window, true, false},
		{"just at the soft window", soft, window, true, false},
		{"below the soft window", soft - 1, window, false, false},
		{"unknown window", 900_000, 0, true, false},
	} {
		if got := AgyWarmDue(soft, tc.tokens, tc.window, ended, now, true); got != tc.atTurnEnd {
			t.Errorf("%s: due at the turn's end = %t, want %t", tc.name, got, tc.atTurnEnd)
		}
		if got := AgyWarmDue(soft, tc.tokens, tc.window, ended, now, false); got != tc.preInput {
			t.Errorf("%s: due before an input = %t, want %t", tc.name, got, tc.preInput)
		}
	}
	if AgyWarmDue(0, 900_000, window, ended, now, true) || AgyWarmDue(0, 900_000, window, ended, now, false) {
		t.Error("a zero soft window (the setting off) was due")
	}
	for at, want := range map[time.Time]bool{
		ended.Add(AgyWarmMaxAge): true, ended.Add(AgyWarmMaxAge + time.Second): false, ended.Add(-time.Second): false,
	} {
		if got := AgyWarmDue(soft, soft, window, ended, at, true); got != want {
			t.Errorf("due %s after the turn's end = %t, want %t", at.Sub(ended), got, want)
		}
	}
	if AgyWarmDue(soft, soft, window, time.Time{}, now, true) {
		t.Error("a row with no last activity was due at a turn's end")
	}
}

func TestAgyRetryDelayDoublesUpToItsCap(t *testing.T) {
	for failures, want := range map[int]time.Duration{
		0: 5 * time.Minute, 1: 5 * time.Minute, 2: 10 * time.Minute, 3: 20 * time.Minute, 100: agyIdleRetryCooldownMax,
	} {
		if got := AgyRetryDelay(failures); got != want {
			t.Errorf("back-off after %d failures = %s, want %s", failures, got, want)
		}
	}
}

func TestAgyUnreadable(t *testing.T) {
	for err, want := range map[error]bool{
		&rpc.Error{Code: "not_found", Message: "gone"}:                                              true,
		&rpc.Error{Code: "failed", Data: []byte(`{"reason":"session_unreadable"}`)}:                 true,
		&rpc.Error{Code: "failed", Data: []byte(`{"reason":"` + proto.NotFoundNoTranscript + `"}`)}: true,
		&rpc.Error{Code: "failed", Message: "Failed to read session 14291"}:                         true,
		fmt.Errorf("resume: %w", errors.New("Antigravity session is closed")):                       true,
		&rpc.Error{Code: "failed", Message: "Antigravity conversation operation timed out"}:         false,
		errors.New("quota exceeded"):                                                                false,
		nil:                                                                                         false,
	} {
		if got := AgyUnreadable(err); got != want {
			t.Errorf("AgyUnreadable(%v) = %t, want %t", err, got, want)
		}
	}
}

func TestAgyRowSafeIdleAndSkippedInputs(t *testing.T) {
	idle := proto.Session{SessionID: "agy-1", Status: proto.StatusDone}
	if !AgyRowSafeIdle(idle) {
		t.Fatal("a settled row was not safe to compact")
	}
	for name, row := range map[string]proto.Session{
		"working":     {SessionID: "agy-1", Status: proto.StatusWorking},
		"queued":      {SessionID: "agy-1", Status: proto.StatusDone, Queued: []string{"next"}},
		"question":    {SessionID: "agy-1", Status: proto.StatusIdle, PendingInteractions: 1},
		"sub-agent":   {SessionID: "agy-1", Status: proto.StatusDone, IsSubagent: true},
		"no identity": {Status: proto.StatusDone},
	} {
		if AgyRowSafeIdle(row) {
			t.Errorf("a %s row was safe to compact", name)
		}
	}
	for text, want := range map[string]bool{
		"": true, "  ": true, "/compact": true, "/COMPACT now": true, "/clear": true, "/reset": true, "hello": false,
	} {
		if got := AgySkipsPreInput(text, 0); got != want {
			t.Errorf("AgySkipsPreInput(%q) = %t, want %t", text, got, want)
		}
	}
	if AgySkipsPreInput("", 1) {
		t.Error("a photo alone skipped the check before an input")
	}
}
