package runtimehost

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/agentexec/light"
)

type cursorACPBridgeState struct {
	mu          sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
	instance    string
	defaultMode string
	active      *cursor.ACPBridge
}

func (rh *Host) SetCursorACPDefaultMode(mode string) {
	state := bridgeState[cursorACPBridgeState](rh, cursor.ECursorACPRuntimeID)
	mode = cursor.NormalizeDefaultMode(mode)
	state.mu.Lock()
	state.defaultMode = mode
	active := state.active
	state.mu.Unlock()
	if active != nil {
		active.SetDefaultMode(mode)
	}
}

func (rh *Host) setCursorACPBridge(on bool) {
	if !on {
		rh.stopCursorACPBridge("cursor ACP bridge disabled")
		return
	}
	b := bridgeState[cursorACPBridgeState](rh, cursor.ECursorACPRuntimeID)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cancel != nil {
		return
	}
	ctx, cancel := rh.bridgeContext()
	b.cancel, b.done = cancel, make(chan struct{})
	go rh.cursorACPBridgeLoop(ctx, b.done)
}

func (rh *Host) stopCursorACPBridge(reason string) {
	b := bridgeState[cursorACPBridgeState](rh, cursor.ECursorACPRuntimeID)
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

func (rh *Host) cursorACPBridgeLoop(ctx context.Context, done chan struct{}) {
	defer close(done)
	for ctx.Err() == nil {
		err := rh.runCursorACPBridge(ctx)
		if ctx.Err() != nil {
			return
		}
		if rh.logger != nil {
			rh.logger.Printf("cursor-acp bridge: %v (restarting in %s)", err, cursor.ACPBridgeRestart)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(cursor.ACPBridgeRestart):
		}
	}
}

func (rh *Host) runCursorACPBridge(ctx context.Context) error {
	state := bridgeState[cursorACPBridgeState](rh, cursor.ECursorACPRuntimeID)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	bridgeEnd := rh.bridgePipe(ctx, cancel)
	home := light.Home()
	if n := rh.current(); n != nil {
		if dir := n.home; dir != "" {
			home = dir
		}
	}
	logf := func(string, ...any) {}
	if rh.logger != nil {
		logf = rh.logger.Printf
	}
	b := cursor.NewACPBridge(home, bridgeEnd, logf)
	cursor.WireAssistantBridge(b, func() *cursor.AssistantBridgeBindings {
		if n := rh.current(); n != nil {
			return n.local.CursorBridgeBindings()
		}
		return nil
	})
	state.mu.Lock()
	defMode := state.defaultMode
	if defMode == "" {
		if n := rh.current(); n != nil {
			defMode = n.local.CursorDefaultPermissionMode()
		}
	}
	if defMode != "" {
		b.SetDefaultMode(defMode)
	}
	state.instance = b.InstanceID()
	state.active = b
	state.mu.Unlock()
	defer func() {
		state.mu.Lock()
		if state.instance == b.InstanceID() {
			state.instance = ""
			state.active = nil
		}
		state.mu.Unlock()
	}()
	return b.RunContext(ctx, rh.version)
}

func (rh *Host) ActiveCursorACPBridge() *cursor.ACPBridge {
	if rh == nil {
		return nil
	}
	st := bridgeState[cursorACPBridgeState](rh, cursor.ECursorACPRuntimeID)
	st.mu.Lock()
	b := st.active
	st.mu.Unlock()
	return b
}
