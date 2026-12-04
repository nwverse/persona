package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwords"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/utterance/utteranceadapt"
	"github.com/nwverse/persona/server/internal/db"
)

// ownerWords is the queue of the owner's words (ownerwords) with this service as its host; it holds no state.
func (s *Service) ownerWords() ownerwords.Words { return ownerwords.New(s) }

// noteOwnerAgentUtterance queues an app send in a counted background write, with the Agent's tab, directory and title.
func (s *Service) noteOwnerAgentUtterance(ref SessionRef, text, clientMsgID string, at time.Time) {
	send := utteranceadapt.Record{At: at, Machine: ref.MachineID, Session: ref.SessionID, Text: text}
	if c, ok := s.nodeSession(ref.MachineID, ref.SessionID); ok {
		if runSpace(c) == SpaceHealth {
			return
		}
		send.TabTitle, send.Directory, send.ConversationTitle = c.RenamableTabName(), c.Cwd, ownTitle(c)
	}
	s.startEventWrite(func() {
		ctx, cancel := context.WithTimeout(context.Background(), db.BackgroundWriteTimeout)
		defer cancel()
		s.ownerWords().AgentSend(ctx, send, clientMsgID)
	})
}
