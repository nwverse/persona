package autopull

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestAllAutopullGuardrailBlockedRequiresEveryCandidate(t *testing.T) {
	later := time.Date(2026, 12, 21, 1, 20, 0, 0, time.UTC)
	earlier := later.Add(-10 * time.Minute)
	blocked := []*assistantwire.SelfCheckAutopullQuotaLimitDetail{
		{Launcher: "example-a", ResetAt: later},
		{Launcher: "example-b", ResetAt: earlier},
	}
	all, earliest := allAutopullGuardrailBlocked(blocked)
	if !all || earliest == nil || earliest.Launcher != "example-b" || !earliest.ResetAt.Equal(earlier) {
		t.Fatalf("all=%v earliest=%+v, want all blocked and the earliest recheck", all, earliest)
	}

	withAlternative := append([]*assistantwire.SelfCheckAutopullQuotaLimitDetail(nil), blocked...)
	withAlternative = append(withAlternative, nil)
	if all, _ := allAutopullGuardrailBlocked(withAlternative); all {
		t.Fatal("one unblocked candidate must keep autopull work eligible")
	}
	if all, _ := allAutopullGuardrailBlocked(nil); all {
		t.Fatal("no candidates cannot mean all blocked")
	}
}
