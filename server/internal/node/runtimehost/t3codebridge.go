package runtimehost

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/t3code"
	visit "github.com/nwverse/persona/server/internal/node/agentexec/t3code/visit"
	"github.com/nwverse/persona/server/internal/proto"
)

// Thin Host wiring for the in-process T3 Code bridge. The bridge protocol
// and adapter logic live in server/internal/node/agentexec/t3code; this file owns the
// Host lifecycle state.

// t3codeBridgeState is the Host-owned lifecycle wrapper for the T3 Code bridge.
type t3codeBridgeState struct {
	lifecycle
	status string
}

func (rh *Host) setT3CodeBridge(on bool) {
	if !on {
		rh.stopT3CodeBridge("the engine is not T3 Code any more")
		return
	}
	b := bridgeState[t3codeBridgeState](rh, proto.EngineT3Code)
	b.lifecycleMu.Lock()
	defer b.lifecycleMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cancel != nil {
		return
	}
	ctx, cancel := rh.bridgeContext()
	done := make(chan struct{})
	b.cancel, b.done, b.status = cancel, done, ""
	go rh.t3codeBridgeLoop(ctx, done)
}

func (rh *Host) stopT3CodeBridge(reason string) {
	b := bridgeState[t3codeBridgeState](rh, proto.EngineT3Code)
	b.stop(rh.logger, "t3code", reason)
}

func (rh *Host) T3CodeStatus() string {
	state := bridgeState[t3codeBridgeState](rh, proto.EngineT3Code)
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.cancel == nil {
		return ""
	}
	return state.status
}

func (rh *Host) setT3CodeStatus(s string) {
	state := bridgeState[t3codeBridgeState](rh, proto.EngineT3Code)
	state.mu.Lock()
	state.status = s
	state.mu.Unlock()
}

func (rh *Host) t3codeBridgeLoop(ctx context.Context, done chan struct{}) {
	defer close(done)
	for ctx.Err() == nil {
		if st, ok := t3code.ServerOf(t3code.Home()); ok {
			err := rh.runT3CodeBridge(ctx, st)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				rh.setT3CodeStatus(err.Error())
				rh.logger.Printf("t3code bridge: %v (again in %s)", err, t3code.RestartInterval)
			}
		} else {
			rh.setT3CodeStatus("")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(t3code.RestartInterval):
		}
	}
}

func (rh *Host) runT3CodeBridge(ctx context.Context, st t3code.ServerState) error {
	// If an external runtime connection already owns "t3code", yield until it leaves.
	if rh.reg != nil {
		existing := rh.reg.Runtime(t3code.RuntimeID)
		if existing != nil {
			return nil
		}
	}
	sid, token, err := issueT3CodeSession(ctx)
	if err != nil {
		return err
	}
	// Revoked however the bridge ends, on a context of its own (ctx may be over already), as is the session the bridge
	// tells T3 Code what was seen in Persona with.
	defer visit.Revoke(t3code.Run, sid, rh.logger.Printf)
	visitor := visit.New(st.MCPEndpoint(), t3code.Run, rh.logger.Printf)
	defer visitor.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	bridgeEnd := rh.bridgePipe(ctx, cancel)
	b := t3code.NewBridge(t3code.NewMCP(st.MCPEndpoint(), token), bridgeEnd, rh.logger.Printf,
		visitor, st.Settings(), st.StateDB(), rh.dataDir)
	rh.setT3CodeStatus("")
	ver := cmp.Or(st.ServerVersion, rh.version)
	return b.Run(ctx, ver)
}

// issueT3CodeSession issues the bridge's MCP client session.
func issueT3CodeSession(ctx context.Context) (id, token string, err error) {
	id, token, err = visit.Issue(ctx, t3code.Run, "mcp-client", "Persona", t3code.SessionTTL)
	if errors.Is(err, visit.ErrNoSession) {
		err = errors.New("t3 auth session issue 没有给出会话")
	}
	return id, token, err
}
