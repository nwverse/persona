package sessionlist

import (
	"cmp"

	"github.com/nwverse/persona/server/internal/proto"
)

func ApplySubagentState(machineID func() string, s *proto.Session, parentSID, parentMID, origin string) {
	if s == nil {
		return
	}
	if s.Status == proto.StatusBlocked {
		// Preserve #4494: blocked subagents stay surfaced as top-level rows with asking_parent_session_id.
		if parentSID != "" && s.AskingParentSessionID() == "" {
			s.SetAskingParentSessionID(parentSID)
		}
		return
	}
	s.IsSubagent = true
	if s.ParentSessionID == "" && parentSID != "" {
		s.ParentSessionID = parentSID
	}
	localMid := machineID()
	if parentMID != "" && localMid != "" && parentMID == localMid {
		parentMID = ""
	}
	s.SetSubagentProvenance(
		cmp.Or(s.ParentMachineID(), parentMID),
		s.A2ATaskID(),
		cmp.Or(s.SubagentOrigin(), origin),
	)
}
