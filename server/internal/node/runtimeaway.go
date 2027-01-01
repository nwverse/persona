package node

// A runtime that left keeps listing transcript-backed conversations as
// not-running rows. The registry also retains Codex ownership for stop
// probes without adding those threads to the displayed inventory.

// leftRows keeps h's rows whose conversation is a Claude transcript here, as
// rows not running, once runtime id has no connection any more. Not for a
// daemon: its transcripts are not on this machine. Callers hold b.mu.
// another connection of the same runtime (it reconnected before the old one was gone) lists them

// backAgain drops what runtime id kept listing while it was away: its list, now
// that it is back, says what it has. Callers hold b.mu.
