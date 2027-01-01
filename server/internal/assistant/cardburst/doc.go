// Package cardburst detects repeated permission and ask interaction storms within the same task or session,
// coalesces redundant user notifications and supervisor wakes, and notifies the supervisor once per cycle when a
// repeated pattern crosses its burst threshold.
//
// Coalescing never auto-allows or auto-denies permissions: cards stay registered and visible to the owner, and the
// threshold only suppresses duplicate pushes/relays and emits the supervisor notice. The owner still answers every
// card; a cooldown window resets the pattern.
//
//persona:layer application
package cardburst
