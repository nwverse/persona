package runtimehost

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/cindy"
	"github.com/nwverse/persona/server/internal/proto"
)

// Thin Host wiring for the in-process Cindy bridge. The bridge protocol
// and adapter logic live in server/internal/node/agentexec/cindy; this file only owns
// the Host lifecycle state.

const cindyRuntimeID = cindy.RuntimeID

// cindyBridgeState is the Host-owned lifecycle wrapper for the Cindy bridge.
type cindyBridgeState struct {
	lifecycle
	status string
}

// setCindyBridge starts or stops the Cindy runtime bridge on rh.
func (rh *Host) setCindyBridge(on bool) {
	if !on {
		rh.stopCindyBridge("the engine is not Cindy any more")
		return
	}
	b := bridgeState[cindyBridgeState](rh, proto.EngineCindy)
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
	go rh.cindyBridgeLoop(ctx, done)
}

func (rh *Host) stopCindyBridge(reason string) {
	b := bridgeState[cindyBridgeState](rh, proto.EngineCindy)
	b.stop(rh.logger, "cindy", reason)
}

func (rh *Host) CindyStatus() string {
	state := bridgeState[cindyBridgeState](rh, proto.EngineCindy)
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.cancel == nil {
		return ""
	}
	return state.status
}

func (rh *Host) setCindyStatus(s string) {
	state := bridgeState[cindyBridgeState](rh, proto.EngineCindy)
	state.mu.Lock()
	state.status = s
	state.mu.Unlock()
}

func (rh *Host) cindyBridgeLoop(ctx context.Context, done chan struct{}) {
	defer close(done)
	for ctx.Err() == nil {
		ep, ok := cindy.DiscoverEndpoint(ctx, cindy.DataDirs())
		if ok && (ep.BaseURL != "" || ep.DBPath != "") {
			err := rh.runCindyBridge(ctx, ep)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				rh.setCindyStatus(err.Error())
				rh.logger.Printf("cindy bridge: %v (again in %s)", err, cindy.RestartInterval)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(cindy.RestartInterval):
		}
	}
}

func (rh *Host) runCindyBridge(ctx context.Context, ep *cindy.Endpoint) error {
	// If an external runtime connection already owns "cindy", yield until it leaves.
	if rh.reg != nil {
		existing := rh.reg.Runtime(cindyRuntimeID)
		if existing != nil {
			return nil
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	bridgeEnd := rh.bridgePipe(ctx, cancel)
	ver := ep.Version
	if ver == "" {
		ver = cindy.InstalledVersion(rh.programs.CindyBin(), cindy.DataDirs())
	}
	if ver == "" {
		ver = rh.version
	}
	b := cindy.NewBridge(ep, bridgeEnd, rh.logger.Printf)
	rh.setCindyStatus("")
	return b.Run(ctx, ver)
}
