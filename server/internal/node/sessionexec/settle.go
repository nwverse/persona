package sessionexec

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
