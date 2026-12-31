// Package secrets owns how a secret reaches a command or an Agent on this computer, and how one may not: the hand-off
// of approved values to one Agent start or one fill (handoff.go, start.go, fill.go), the password card's commands
// (run.go), and the refusal of the 1Password CLI an Agent runs itself (op_gate.go). The values staged, their tickets
// and what the process hides live here alone; the node hands over requests and what it knows of a launcher.
//
//persona:layer application
package secrets
