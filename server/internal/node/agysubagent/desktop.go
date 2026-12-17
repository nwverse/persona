package agysubagent

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// DesktopNeedsParent reports whether an Antigravity Desktop session row still needs
// transcript parent metadata to resolve subagent attribution.
func DesktopNeedsParent(s proto.Session) bool {
	return !s.StartedByPersona && (!s.IsSubagent || !s.AgentIntroduced() || s.ParentSessionID == "")
}

// ApplyDesktopParent attributes a Desktop session row to its parent conversation when
// transcript metadata records a distinct parent and the session was not started by Persona.
func ApplyDesktopParent(s *proto.Session, conversation, parentID, prefix string) {
	if s == nil || parentID == "" || s.StartedByPersona || strings.EqualFold(parentID, conversation) {
		return
	}
	s.IsSubagent = true
	s.SetAgentIntroduced(true)
	if s.ParentSessionID == "" {
		s.ParentSessionID = prefix + strings.ToLower(parentID)
	}
}
