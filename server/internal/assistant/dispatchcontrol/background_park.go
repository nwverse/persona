package dispatchcontrol

import (
	"strings"
	"time"
)

// BackgroundPark is the scalar park descriptor for a background-task wait.
// The root maps it into its private Parked/ParkEvidence types.
type BackgroundPark struct {
	Reason   string
	Until    time.Time
	Target   string
	Evidence string // Wake text carried by the external-event evidence
}

// BackgroundParkArgs is the host-supplied, already-trimmed wait input.
type BackgroundParkArgs struct {
	Background   string
	Reason       string
	UntilRaw     string
	DefaultUntil time.Duration
	Now          time.Time
	ClipReason   func(string, int) string
	ParseUntil   func(string, time.Time) (time.Time, error)
}

// BuildBackgroundPark resolves the default deadline and parses the park time
// for a background-task wait, keeping the pure construction in dc.
func BuildBackgroundPark(a BackgroundParkArgs) (BackgroundPark, error) {
	raw := a.UntilRaw
	if strings.TrimSpace(raw) == "" {
		raw = a.DefaultUntil.String()
	}
	until, err := a.ParseUntil(raw, a.Now)
	if err != nil {
		return BackgroundPark{}, err
	}
	return BackgroundPark{Reason: a.ClipReason(a.Reason, 200), Until: until, Target: "background_task:" + a.Background, Evidence: a.Reason}, nil
}
