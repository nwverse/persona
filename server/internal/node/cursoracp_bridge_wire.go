package node

import (
	"context"

	"net"

	"strings"

	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/proto"
)

func (rh *RuntimeHost) setCursorACPDefaultMode(mode string) {
	mode = strings.TrimSpace(mode)
	if mode != "" {
		mode = cursor.ENormalizeCursorACPMode(mode)
	}
	if !cursor.ECursorACPPermissionModes.Has(mode) {
		mode = proto.ModeBypass
	}
	rh.cursorACP().mu.Lock()
	rh.cursorACP().defaultMode = mode
	active := rh.cursorACP().active
	rh.cursorACP().mu.Unlock()
	if active != nil {
		active.SetDefaultMode(mode)
	}
}

func (rh *RuntimeHost) setCursorACPBridge(on bool) {
	if !on {
		rh.stopCursorACPBridge("cursor ACP bridge disabled")
		return
	}
	b := rh.cursorACP()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cancel != nil {
		return
	}
	ctx, cancel := rh.bridgeContext()
	b.cancel, b.done = cancel, make(chan struct{})
	go rh.cursorACPBridgeLoop(ctx, b.done)
}

func (rh *RuntimeHost) stopCursorACPBridge(reason string) {
	b := rh.cursorACP()
	b.mu.Lock()
	if b.cancel == nil {
		b.mu.Unlock()
		return
	}
	b.cancel()
	b.cancel = nil
	done := b.done
	b.mu.Unlock()
	<-done
	if reason != "" && rh.logger != nil {
		rh.logger.Printf("cursor-acp bridge: stopped (%s)", reason)
	}
}

func (rh *RuntimeHost) cursorACPBridgeLoop(ctx context.Context, done chan struct{}) {
	defer close(done)
	for ctx.Err() == nil {
		err := rh.runCursorACPBridge(ctx)
		if ctx.Err() != nil {
			return
		}
		if rh.logger != nil {
			rh.logger.Printf("cursor-acp bridge: %v (restarting in %s)", err, cursor.ECursorACPBridgeRestart)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(cursor.ECursorACPBridgeRestart):
		}
	}
}

func (rh *RuntimeHost) runCursorACPBridge(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	hostEnd, bridgeEnd := net.Pipe()
	go func() {
		rh.serveConn(ctx, hostEnd, "", "")
		cancel()
	}()
	home := userHome()
	if n := rh.current(); n != nil {
		if dir, _, _ := n.runtimePaths(); dir != "" {
			home = dir
		}
	}
	logf := func(string, ...any) {}
	if rh.logger != nil {
		logf = rh.logger.Printf
	}
	b := cursor.ENewCursorACPBridge(home, bridgeEnd, logf)
	b.SetNodeInfo(func() (bin, dir string) {
		if n := rh.current(); n != nil {
			_, bin, dir := n.runtimePaths()
			return bin, dir
		}
		return "", ""
	})
	b.SetAssistantEnabled(func() bool {
		if n := rh.current(); n != nil {
			return n.cursorACPEnabled()
		}
		return false
	})
	b.SetBindAssistantRoot(func(pid int, assistantSessionID, cwd string, alive func() bool) error {
		n := rh.current()
		if n == nil {
			return cursor.ErrAssistantDisabled
		}
		return n.registerCursorAssistantRoot(pid, assistantSessionID, cwd, alive)
	})
	b.SetPromoteAssistantRoot(func(pid int, fromSessionID, toSessionID string) error {
		n := rh.current()
		if n == nil {
			return cursor.ErrAssistantDisabled
		}
		return n.promoteCursorAssistantRoot(pid, fromSessionID, toSessionID)
	})
	b.SetUnbindAssistantRoot(func(pid int) {
		if n := rh.current(); n != nil {
			n.unregisterCursorAssistantRoot(pid)
		}
	})
	b.SetVerifyReadonlyReportCaller(func(sessionID, assistantSessionID string, workerPID int, dispatchReadonly bool) bool {
		n := rh.current()
		if n == nil {
			return false
		}
		return n.cursorACPReadonlyReportBound(sessionID, assistantSessionID, workerPID, dispatchReadonly)
	})
	b.SetIsRuntimeAssistant(func(sessionID string) bool {
		n := rh.current()
		if n == nil {
			return false
		}
		return n.isAuthoritativeCursorAssistantSession(sessionID)
	})
	b.SetReclaimAdoptedAssistantWorker(func(sessionID string, extPID int) (bool, string) {
		n := rh.current()
		if n == nil {
			return false, "assistant_disabled"
		}
		return n.reclaimAdoptedCursorAssistantWorker(sessionID, extPID)
	})
	b.SetCloseAdoptedAssistantWorker(func(sessionID string) {
		if n := rh.current(); n != nil {
			n.closeAdoptedCursorAssistantWorkers(sessionID)
		}
	})
	b.SetAssistantRecoveryState(func(sessionID string) (cursorAssistantRecoveryState, bool) {
		n := rh.current()
		if n == nil {
			return cursorAssistantRecoveryState{}, false
		}
		return n.cursorAssistantRecoveryOf(sessionID)
	})
	b.SetMarkAssistantRecovery(func(sessionID string, st cursorAssistantRecoveryState) {
		if n := rh.current(); n != nil {
			n.setCursorAssistantRecovery(sessionID, st)
		}
	})
	b.SetClearAssistantRecovery(func(sessionID string) {
		if n := rh.current(); n != nil {
			n.clearCursorAssistantRecovery(sessionID)
		}
	})
	b.SetPreCompactSnapshot(func(conv string) (cursor.PreCompactSnapshot, bool) {
		if n := rh.current(); n != nil {
			if snap, ok := n.cursorPreCompactSnapshot(conv); ok {
				return snap.toCursor(), true
			}
		}
		return cursor.PreCompactSnapshot{}, false
	})
	b.SetContextWindowLookup(contextWindowOf)
	if n := rh.current(); n != nil {
		n.restoreCursorAssistantRoots()
	}
	rh.cursorACP().mu.Lock()
	defMode := rh.cursorACP().defaultMode
	if defMode == "" {
		if n := rh.current(); n != nil {
			defMode = n.cursorDefaultPermissionMode()
		}
	}
	if defMode != "" {
		b.SetDefaultMode(defMode)
	}
	rh.cursorACP().instance = b.InstanceID()
	rh.cursorACP().active = b
	rh.cursorACP().mu.Unlock()
	defer func() {
		rh.cursorACP().mu.Lock()
		if rh.cursorACP().instance == b.InstanceID() {
			rh.cursorACP().instance = ""
			rh.cursorACP().active = nil
		}
		rh.cursorACP().mu.Unlock()
	}()
	return b.RunContext(ctx, rh.version)
}
