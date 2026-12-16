package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	cursorAssistantPoCEnv        = cursor.AssistantPoCEnv
	cursorAssistantPoCSessionEnv = cursor.AssistantPoCSessionEnv
)

var (
	errCursorAssistantPoCDisabled = cursor.ErrAssistantPoCDisabled
	errCursorAssistantPoCInvalid  = errors.New("invalid cursor assistant root binding")
)

type cursorAssistantRoot struct {
	sessionID string
	cwd       string
	start     string
	alive     func() bool
}

func cursorAssistantPoCEnvEnabled() bool { return cursor.AssistantPoCEnvEnabled() }

func (n *Node) setCursorAssistantPoC(on bool) {
	if n != nil {
		n.cursorAssistantPoC.Store(on)
	}
}

func (n *Node) cursorAssistantPoCActive() bool {
	return (n != nil && n.cursorAssistantPoC.Load()) || cursorAssistantPoCEnvEnabled()
}

// registerCursorAssistantRoot binds a live cursor-agent acp worker root PID to an explicit
// assistant conversation session ID in localAssistantRoots before its MCP child connects.
func (n *Node) registerCursorAssistantRoot(pid int, sessionID, cwd string, alive func() bool) error {
	if n == nil || !n.cursorAssistantPoCActive() {
		return errCursorAssistantPoCDisabled
	}
	sessionID = strings.TrimSpace(sessionID)
	if pid <= 1 || sessionID == "" || alive == nil || !alive() {
		return errCursorAssistantPoCInvalid
	}
	start := procStartMarkOf(pid)
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.cursorAssistantPoCActive() {
		return errCursorAssistantPoCDisabled
	}
	if !alive() {
		return errCursorAssistantPoCInvalid
	}
	if prev, exists := n.cursorAssistantRoots[pid]; exists && prev.sessionID != sessionID &&
		prev.alive != nil && prev.alive() && (prev.start == "" || start == "" || prev.start == start) {
		return fmt.Errorf("cursor assistant worker pid %d is already bound to session %s", pid, prev.sessionID)
	}
	if n.cursorAssistantRoots == nil {
		n.cursorAssistantRoots = make(map[int]cursorAssistantRoot)
	}
	n.cursorAssistantRoots[pid] = cursorAssistantRoot{
		sessionID: sessionID,
		cwd:       strings.TrimSpace(cwd),
		start:     start,
		alive:     alive,
	}
	return nil
}

func (n *Node) unregisterCursorAssistantRoot(pid int) {
	if n == nil || pid <= 1 {
		return
	}
	n.mu.Lock()
	delete(n.cursorAssistantRoots, pid)
	n.mu.Unlock()
}

// startCursorACPAssistantPoC starts or resumes a Cursor ACP session explicitly bound on this
// node to assistantSessionID when the experimental PoC gate is enabled.
func (n *Node) startCursorACPAssistantPoC(ctx context.Context, assistantSessionID string, rp runtimeStartParams) (*proto.Session, error) {
	if n == nil || !n.cursorAssistantPoCActive() {
		return nil, errCursorAssistantPoCDisabled
	}
	assistantSessionID = strings.TrimSpace(assistantSessionID)
	if assistantSessionID == "" {
		return nil, errCursorAssistantPoCInvalid
	}
	rp.Launcher = cmp.Or(strings.TrimSpace(rp.Launcher), cursorAgent)
	rp.assistantSessionID = assistantSessionID
	s, err, handled := n.tryStartCursorACP(ctx, "", "", rp.Resume, rp.Launcher, cursorAgent, rp)
	if !handled {
		return nil, refusal(cursor.ECodeCursorACPUnavailable, "Cursor ACP runtime is not available for assistant PoC.", nil)
	}
	return s, err
}
