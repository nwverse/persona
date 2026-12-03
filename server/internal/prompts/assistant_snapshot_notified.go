package prompts

import "time"

// SnapshotNotified is one notification the user was sent (#21835): when, at which push level ("P0" interrupts, "P1"
// does not), its title (clipped, never the body) and whether quiet mode held it back from the phone. The context
// snapshot lists the recent ones (Snapshot.Notified).
type SnapshotNotified struct {
	At    time.Time
	Level string
	Title string
	Held  bool
}
