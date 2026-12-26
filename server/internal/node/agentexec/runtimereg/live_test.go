package runtimereg

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSanitizeLiveFormattingAndClamping(t *testing.T) {
	now := time.Date(2026, 12, 2, 7, 0, 1, 0, time.UTC)

	if got := SanitizeLive(nil, now); got != nil {
		t.Fatalf("nil live = %+v, want nil", got)
	}
	if got := SanitizeLive(&proto.SessionLive{Verb: "   \t\n  "}, now); got != nil {
		t.Fatalf("whitespace-only live = %+v, want nil", got)
	}

	// Whole-second timestamp formats with .000Z; whitespace collapses; verb and retry error clip by runes.
	longVerb := "  " + strings.Repeat("思", MaxLiveVerbRunes+10) + "  "
	longErr := "rate\t\nlimit " + strings.Repeat("e", maxLiveRetryErrorRunes+10)
	got := SanitizeLive(&proto.SessionLive{
		Verb:         longVerb,
		RetryError:   longErr,
		ElapsedS:     -5,
		TokensDown:   120,
		ThoughtS:     -1,
		RetryAttempt: -2,
		RetryMax:     3,
		At:           "2026-12-02T07:00:01Z",
	}, now)
	if got == nil {
		t.Fatal("expected sanitized live")
	}
	if len([]rune(got.Verb)) != MaxLiveVerbRunes {
		t.Fatalf("verb runes = %d, want %d", len([]rune(got.Verb)), MaxLiveVerbRunes)
	}
	if len([]rune(got.RetryError)) != maxLiveRetryErrorRunes || strings.ContainsAny(got.RetryError, "\t\n") {
		t.Fatalf("retry error = %q (runes=%d)", got.RetryError, len([]rune(got.RetryError)))
	}
	if got.ElapsedS != 0 || got.TokensDown != 120 || got.ThoughtS != 0 || got.RetryAttempt != 0 || got.RetryMax != 3 {
		t.Fatalf("counters = %+v", got)
	}
	if got.At != "2026-12-02T07:00:01.000Z" {
		t.Fatalf("whole-second At = %q, want 2026-12-02T07:00:01.000Z", got.At)
	}

	// Fractional nanoseconds preserve sub-second precision normalized to UTC.
	if at := formatLiveAt("2026-12-02T09:00:04.123+02:00", now); at != "2026-12-02T07:00:04.123Z" {
		t.Fatalf("fractional At = %q, want 2026-12-02T07:00:04.123Z", at)
	}
	// Invalid or empty timestamp falls back to now.
	if at := formatLiveAt("not-a-timestamp", now); at != "2026-12-02T07:00:01.000Z" {
		t.Fatalf("fallback At = %q, want 2026-12-02T07:00:01.000Z", at)
	}
}
