package node

import (
	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/rpc"
)

func newCursorSessionForTest(id, uuid, status string, stopping bool, proc *cursorACPProc) *cursorACPSession {
	s := cursor.NewSessionForTest(id, uuid, status, stopping, proc)
	return s
}

func newCursorProcForTest(closed bool, closeErr error, done chan struct{}) *cursorACPProc {
	return cursor.NewProcForTest2(closed, closeErr, done)
}

func newCursorQueuedPromptForTest(text string) cursorACPQueuedPrompt {
	return cursor.NewQueuedPromptForTest(text)
}

func cursorSessionSetLoaded(s *cursorACPSession, v bool) { s.SetLoadedForTest(v) }

func newCursorBridgeForTest(home string, peer *rpc.Peer) *cursorACPBridge {
	return cursor.NewBridgeForTest2(home, peer)
}
