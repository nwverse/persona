package procinfo

import "time"

// Booted is when the computer started: every process from before it has ended. The zero time where the system does not
// tell.
func Booted() time.Time {
	at, _ := booted()
	return at
}
