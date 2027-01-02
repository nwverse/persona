package codexstart_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
)

func TestReviewNeedsTheSameCompleteDialogAndShortcut(t *testing.T) {
	const full = "  Hooks need review\n  13 hooks are new or changed.\n  Hooks can run outside the sandbox after you trust them.\n\n\n" +
		"› 1. Review hooks\n  2. Trust all and continue\n  3. Continue without trusting (hooks won't run)\n\n  enter confirm · esc skip\n"
	stop := errors.New("paused")
	var r *codexstart.Review
	if err := codexstart.PauseReview(full, stop); !errors.As(err, &r) || !errors.Is(err, stop) || r.Count() != "13" {
		t.Fatalf("pause: %v", err)
	}
	if !r.Matches(strings.Replace(full, "trust them.", "trust\n  them.", 1)) {
		t.Fatal("wrapped prompt lost")
	}
	for _, changed := range []string{
		"enter confirm · esc skip",
		strings.Replace(full, "13 hooks", "8 hooks", 1),
		strings.Replace(full, "Review hooks", "Review files", 1),
		strings.Replace(full, "Trust all and continue", "Go back", 1),
		strings.Replace(full, "hooks won't run", "hooks will run", 1),
		strings.Replace(full, "esc skip", "esc back", 1),
		strings.Replace(full, "Hooks need review", "Discuss Hooks need review", 1),
		full + "\n› Ask Codex to do anything\n\n  ? for shortcuts\n",
	} {
		if r.Matches(changed) {
			t.Errorf("accepted stale screen: %s", changed)
		}
	}
}

// The review leaves the caller's reply its reserve; a caller that says nothing keeps the whole wait.
func TestReviewLimitLeavesTheReplyItsReserve(t *testing.T) {
	now := time.Date(2026, 12, 27, 19, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		replyBy time.Time
		want    time.Duration
	}{
		{time.Time{}, codexstart.ReviewWait},
		{now.Add(5 * time.Minute), 4 * time.Minute},
		{now.Add(time.Hour), codexstart.ReviewWait},
		{now.Add(30 * time.Second), -30 * time.Second},
	} {
		if got := codexstart.ReviewLimit(now, tc.replyBy); got != tc.want {
			t.Errorf("ReviewLimit(%v) = %s, want %s", tc.replyBy, got, tc.want)
		}
	}
	// A reply budget already spent ends the review before it asks anyone.
	ctx, cancel := codexstart.ReviewContext(t.Context(), nil, false, time.Now().Add(codexstart.ReviewReplyReserve/2))
	defer cancel()
	if ctx.Err() == nil {
		t.Fatal("review outlived its caller's reply")
	}
}
