// Package steerrest holds the settled-state predicate for an interrupt/steer of
// a root-node agent turn. It is a leaf package so the root internal/node package
// keeps its size ratchet; the state set mirrors the runtime rest states.
//
//persona:layer library
package steerrest

import "github.com/nwverse/persona/server/internal/proto"

// AtRest reports whether a runtime status is a settled state after an
// interrupt: idle, done, explicitly interrupted, or offline. An interrupted
// request is settled even before the process busy flag is cleared (#33479).
func AtRest(status string) bool {
	switch status {
	case proto.StatusIdle, proto.StatusDone, proto.StatusInterrupted, proto.StatusOffline:
		return true
	default:
		return false
	}
}
