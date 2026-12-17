package transcript

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestStreamCutoffBuildsConsecutiveUpstreamStreak(t *testing.T) {
	var m Meta
	for i, uuid := range []string{"e1", "e2"} {
		m.ClaudeTurnStarted(true) // a new wake clears the latest error and per-turn work, not the streak
		text := "API Error: Connection closed before the response finished"
		if i == 1 {
			text = "API Error: cut off mid-stream"
		}
		ParseLine(i+1, []byte(apiErrorLine(t, uuid, text, nil)), &m)
	}
	if m.UpstreamErrorStreak != 2 {
		t.Fatalf("UpstreamErrorStreak = %d, want 2", m.UpstreamErrorStreak)
	}
	if m.TurnErrorCode != proto.TurnErrorUpstreamUnavailable {
		t.Fatalf("TurnErrorCode = %q, want %q", m.TurnErrorCode, proto.TurnErrorUpstreamUnavailable)
	}
}

func TestThinkingOnlyLineDoesNotClearStreak(t *testing.T) {
	var m Meta
	m.ClaudeTurnStarted(true)
	ParseLine(1, []byte(apiErrorLine(t, "e1", "API Error: Connection closed", nil)), &m)
	m.ClaudeTurnStarted(true)
	ParseLine(2, []byte(thinkingLine), &m) // a cancelled stream may leave only thinking deltas
	ParseLine(3, []byte(apiErrorLine(t, "e2", "API Error: 502 upstream request failed", nil)), &m)
	if m.UpstreamErrorStreak != 2 || m.TurnErrorCode != proto.TurnErrorUpstreamUnavailable {
		t.Fatalf("thinking-only output reset the no-progress streak: streak=%d code=%q", m.UpstreamErrorStreak, m.TurnErrorCode)
	}
	if m.ContextStats.WorkTurns != 0 {
		t.Fatalf("thinking counted as model work: %+v", m.ContextStats)
	}
}

func TestUserMessageStartsAFreshUpstreamStreak(t *testing.T) {
	var m Meta
	for i, uuid := range []string{"e1", "e2"} {
		m.ClaudeTurnStarted(true)
		text := "API Error: Connection closed"
		if i == 1 {
			text = "API Error: 502 upstream request failed"
		}
		ParseLine(i+1, []byte(apiErrorLine(t, uuid, text, nil)), &m)
	}
	if m.UpstreamErrorStreak != 2 {
		t.Fatalf("setup streak = %d, want 2", m.UpstreamErrorStreak)
	}
	m.ClaudeTurnStarted(false) // the user typed a new message, possibly on the next day
	if m.UpstreamErrorStreak != 0 || m.TurnErrorCode != "" {
		t.Fatalf("user turn inherited old streak: %+v", m.ContextStats)
	}
	ParseLine(10, []byte(apiErrorLine(t, "e3", "API Error: 502 upstream request failed", nil)), &m)
	if m.UpstreamErrorStreak != 1 || m.TurnErrorCode == proto.TurnErrorUpstreamUnavailable {
		t.Fatalf("first failure of the new chain already looks repeated: streak=%d code=%q", m.UpstreamErrorStreak, m.TurnErrorCode)
	}
}

func TestSuccessfulWorkClearsStreamCutoffStreak(t *testing.T) {
	var m Meta
	m.ClaudeTurnStarted(true)
	ParseLine(1, []byte(apiErrorLine(t, "e1", "API Error: Connection closed", nil)), &m)
	if m.UpstreamErrorStreak != 1 {
		t.Fatalf("streak = %d, want 1", m.UpstreamErrorStreak)
	}
	ParseLine(2, []byte(replyLine), &m)
	if m.UpstreamErrorStreak != 0 || m.ContextStats.WorkTurns == 0 {
		t.Fatalf("successful reply did not clear the streak: %+v", m.ContextStats)
	}
}
