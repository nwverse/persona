package placement

import (
	"cmp"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"
)

// VerdictReasonLimit bounds the reason of a machine verdict, in characters.
const VerdictReasonLimit = 200

// The levels of a machine verdict, what a scheduler says of starting work on a computer, strongest first.
const (
	VerdictBlocked   = "blocked"
	VerdictThrottled = "throttled"
	VerdictNormal    = "normal"
)

// CompareVerdictLevels orders two levels by strength: above 0 when a is the stronger. An unknown level is the weakest.
func CompareVerdictLevels(a, b string) int { return cmp.Compare(verdictRank(a), verdictRank(b)) }

func verdictRank(level string) int {
	switch level {
	case VerdictBlocked:
		return 3
	case VerdictThrottled:
		return 2
	case VerdictNormal:
		return 1
	default:
		return 0
	}
}

// CheckVerdict is why one verdict of a scheduler's table is refused; repeated says the table already has its machine.
func CheckVerdict(machine, level, reason string, expiresAt time.Time, repeated bool) error {
	switch {
	case machine == "":
		return errors.New("machine is required")
	case repeated:
		return fmt.Errorf("duplicate machine %q", machine)
	case verdictRank(level) == 0:
		return errors.New("level must be blocked, throttled, or normal")
	case utf8.RuneCountInString(reason) > VerdictReasonLimit:
		return fmt.Errorf("reason exceeds %d characters", VerdictReasonLimit)
	case expiresAt.IsZero():
		return errors.New("expires_at must be an RFC3339 timestamp")
	}
	return nil
}
