package sessionexec

import (
	"errors"

	"github.com/nwverse/persona/server/internal/proto"
)

// Stop is the manager's intent. Only a verified retirement may grant
// automatic recovery. An ordinary stop defaults to the owner's decision.
type Stop struct {
	Retire        bool            `json:"retire"`
	CloseTerminal bool            `json:"close_terminal"`
	Cause         proto.StopCause `json:"stop_cause"`
}

func (s Stop) Resolve(automatic bool) (proto.StopCause, error) {
	if automatic {
		if !s.Retire || !s.Cause.AllowsSupervisorResume() {
			return proto.StopUnknown, errors.New("an automatic stop needs retire and an automatic stop cause")
		}
		if s.CloseTerminal && s.Cause != proto.StopTaskCompleted && s.Cause != proto.StopIdle {
			return proto.StopUnknown, errors.New("automatic terminal close requires a completed task or idle stop")
		}
	}
	if s.Retire && s.Cause.AllowsSupervisorResume() || !s.Retire && s.Cause == proto.StopTimeout {
		return s.Cause, nil
	}
	return proto.StopUser, nil
}
