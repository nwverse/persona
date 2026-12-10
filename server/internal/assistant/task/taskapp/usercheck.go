package taskapp

import "time"

// UserCheckState is the supervision ledger state in which an accepted review
// still waits for the owner's personal verification (the To verify card).
const UserCheckState = "user_check"

// RestartWorkTime returns the timestamp stamped on a reopened work round when a
// user_check verification is superseded by new work (#28527). It is strictly
// after every anchor of the round being superseded (the ledger update, the last
// review and the ask), so the stale Pass is ordered before the new round even
// when the writes land in the same microsecond.
func RestartWorkTime(now time.Time, anchors ...time.Time) time.Time {
	restart := now.UTC().Truncate(time.Microsecond)
	for _, at := range anchors {
		if at.IsZero() {
			continue
		}
		floor := at.UTC().Truncate(time.Microsecond)
		if !restart.After(floor) {
			restart = floor.Add(time.Microsecond)
		}
	}
	return restart
}
