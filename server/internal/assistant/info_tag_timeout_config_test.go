//go:build !assistant_shard || assistant_cards_views

package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/ownconfig"
	"github.com/nwverse/persona/server/internal/assistant/privacy"
)

// infoTagExitBudget resolves the manager.json override carried by the hello, falling back to the mutable package
// budget (the built-in default tests compress). Out-of-range or absent values keep the fallback.
func TestInfoTagExitBudgetResolution(t *testing.T) {
	ctx := context.Background()
	orig := infoTagExitTimeout
	t.Cleanup(func() { infoTagExitTimeout = orig })
	infoTagExitTimeout = defaultInfoTagExitTimeout

	if got := (&Service{}).infoTagExitBudget(ctx); got != defaultInfoTagExitTimeout {
		t.Fatalf("nil hub budget = %s, want default %s", got, defaultInfoTagExitTimeout)
	}

	f := newFakeHub()
	s := &Service{hub: f}
	const maxSeconds = ownconfig.InfoTagExitTimeoutMaxSeconds
	for _, tc := range []struct {
		seconds *int
		want    time.Duration
	}{
		{nil, defaultInfoTagExitTimeout}, {ptr(12), 12 * time.Second},
		{ptr(0), defaultInfoTagExitTimeout}, {ptr(-1), defaultInfoTagExitTimeout},
		{ptr(ownconfig.InfoTagExitTimeoutMinSeconds - 1), defaultInfoTagExitTimeout},
		{ptr(maxSeconds + 1), defaultInfoTagExitTimeout}, {ptr(maxSeconds), time.Duration(maxSeconds) * time.Second},
	} {
		f.setHello(func(h *Hello) { h.Assistant.InfoTagExitTimeoutSeconds = tc.seconds })
		if got := s.infoTagExitBudget(ctx); got != tc.want {
			t.Fatalf("budget = %s, want %s", got, tc.want)
		}
	}
}

// The KB-write path keeps its own generous floor: a nil hub, absent or out-of-range hello value leaves it in
// place, a smaller operator value does not shrink it, and a larger one wins. The floor stays at or above
// ai.MinNormalTimeoutBudget so a KB tagging deadline is a normal failure on the write path (#38389).
func TestInfoTagKBWriteBudgetResolution(t *testing.T) {
	ctx := context.Background()
	origExit, origKB := infoTagExitTimeout, infoTagKBWriteTimeout
	t.Cleanup(func() { infoTagExitTimeout, infoTagKBWriteTimeout = origExit, origKB })
	infoTagExitTimeout = defaultInfoTagExitTimeout
	infoTagKBWriteTimeout = defaultInfoTagKBWriteTimeout

	if defaultInfoTagKBWriteTimeout < ai.MinNormalTimeoutBudget || defaultInfoTagKBWriteTimeout <= defaultInfoTagExitTimeout {
		t.Fatalf("KB floor %s must be >= %s and greater than the interactive default %s", defaultInfoTagKBWriteTimeout, ai.MinNormalTimeoutBudget, defaultInfoTagExitTimeout)
	}
	if got := (&Service{}).infoTagKBWriteBudget(ctx); got != defaultInfoTagKBWriteTimeout {
		t.Fatalf("nil hub budget = %s, want KB floor %s", got, defaultInfoTagKBWriteTimeout)
	}

	f := newFakeHub()
	s := &Service{hub: f}
	const maxSeconds = ownconfig.InfoTagExitTimeoutMaxSeconds
	for _, tc := range []struct {
		seconds *int
		want    time.Duration
	}{
		{nil, defaultInfoTagKBWriteTimeout},
		{ptr(1), defaultInfoTagKBWriteTimeout},
		{ptr(12), defaultInfoTagKBWriteTimeout},
		{ptr(20), 20 * time.Second},
		{ptr(0), defaultInfoTagKBWriteTimeout}, {ptr(-1), defaultInfoTagKBWriteTimeout},
		{ptr(ownconfig.InfoTagExitTimeoutMinSeconds - 1), defaultInfoTagKBWriteTimeout},
		{ptr(maxSeconds + 1), defaultInfoTagKBWriteTimeout},
		{ptr(maxSeconds), time.Duration(maxSeconds) * time.Second},
	} {
		f.setHello(func(h *Hello) { h.Assistant.InfoTagExitTimeoutSeconds = tc.seconds })
		if got := s.infoTagKBWriteBudget(ctx); got != tc.want {
			t.Fatalf("seconds=%v budget = %s, want %s", tc.seconds, got, tc.want)
		}
	}

	// The shared exit-budget compression hook still shortens the KB path, so existing fail-closed write tests
	// do not wait for the production KB floor.
	infoTagExitTimeout = 50 * time.Millisecond
	if got := (&Service{}).infoTagKBWriteBudget(ctx); got != 50*time.Millisecond {
		t.Fatalf("compressed exit hook budget = %s, want 50ms", got)
	}
}

// A slow model that misses a compressed KB-write budget fails closed (known=false, error), while the hello's
// manager.json override extends the budget enough for the same call to tag and the write to proceed.
func TestInfoTagKBWriteTagBudgetConfigChangesOutcome(t *testing.T) {
	origExit, origKB := infoTagExitTimeout, infoTagKBWriteTimeout
	t.Cleanup(func() { infoTagExitTimeout, infoTagKBWriteTimeout = origExit, origKB })
	infoTagExitTimeout = defaultInfoTagExitTimeout
	infoTagKBWriteTimeout = 80 * time.Millisecond

	for _, tc := range []struct {
		name    string
		seconds *int
		known   bool
		tagErr  bool
	}{
		{"compressed KB default times out", nil, false, true},
		{"hello override lets it complete", ptr(1), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, _ := infoUseService(t)
			f.mu.Lock()
			f.infoTagModelDelay = 250 * time.Millisecond
			f.hello.Assistant.InfoTagExitTimeoutSeconds = tc.seconds
			f.mu.Unlock()
			_, known, tagErr := infoTagOf(s).KBWriteTag(t.Context(), tc.name, "qa-plain-1", "qa-plain", s.infoTagKBWriteBudget(t.Context()), true)
			if known != tc.known || (tagErr != nil) != tc.tagErr {
				t.Fatalf("KBWriteTag known=%v err=%v, want known=%v tagErr=%v", known, tagErr, tc.known, tc.tagErr)
			}
		})
	}
}

// The built-in default is unchanged at 3s: shipping the knob must not alter behavior unless manager.json sets it.
// It also stays under ai.MinNormalTimeoutBudget so a default-budget deadline is still logged timeout_fallback and
// exempt from failure/circuit accounting.
func TestDefaultInfoTagExitTimeoutStaysThreeSeconds(t *testing.T) {
	if defaultInfoTagExitTimeout != 3*time.Second || infoTagExitTimeout != 3*time.Second {
		t.Fatalf("default must stay 3s for a zero-behavior-change rollout, got const=%s var=%s", defaultInfoTagExitTimeout, infoTagExitTimeout)
	}
	if defaultInfoTagExitTimeout >= ai.MinNormalTimeoutBudget {
		t.Fatalf("default %s must be < %s to keep timeout_fallback accounting", defaultInfoTagExitTimeout, ai.MinNormalTimeoutBudget)
	}
}

// A slow fake model: a compressed package budget times out, while the hello's manager.json override extends the
// budget enough for the same call to tag successfully. This pins the config wiring end to end.
func TestInfoTagExitBudgetConfigChangesOutcome(t *testing.T) {
	orig := infoTagExitTimeout
	t.Cleanup(func() { infoTagExitTimeout = orig })
	infoTagExitTimeout = 80 * time.Millisecond

	for _, tc := range []struct {
		name    string
		seconds *int
		want    privacy.Tag
	}{
		{"compressed default times out", nil, privacy.TagTimedOut()},
		{"hello override lets it complete", ptr(1), privacy.TagTagged()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, _ := infoUseService(t)
			f.mu.Lock()
			f.infoTagModelDelay = 250 * time.Millisecond
			f.hello.Assistant.InfoTagExitTimeoutSeconds = tc.seconds
			f.mu.Unlock()
			_, tag := s.exitUseTagged(t.Context(), tc.name, "qa-plain-1", "qa-plain")
			if tag != tc.want {
				t.Fatalf("tag = %v, want %v", tag, tc.want)
			}
		})
	}
}
