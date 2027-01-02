package runtimehost

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/resident/hosted"
	"github.com/nwverse/persona/server/internal/node/runtimehost/companions"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

func (rh *Host) CompanionRun() companions.Run {
	rh.mu.Lock()
	defer rh.mu.Unlock()
	return companions.NewRun(rh.ctx, rh.path, rh.pipe, rh.usesPipeDiscovery(), rh.autoCompanions, rh.socketCheck, rh.slotRelease, rh.runners)
}

func (rh *Host) CompanionHome() string {
	if n := rh.current(); n != nil {
		if home := n.home; home != "" {
			return home
		}
	}
	return light.Home()
}

func (rh *Host) RememberAgyRoot(dir string) {
	if r := rh.current(); r != nil {
		r.local.RememberAgyRoot(dir)
	}
}

func (rh *Host) EnsureDesktopMCP() {
	if n := rh.current(); n != nil {
		go n.local.EnsureDesktopMCP()
	}
}

// CompanionStatus exposes observations without granting control of a bridge.
type CompanionStatus interface {
	AgyStatus() companions.AgyStatus
	AgyFailure() string
	DesktopStarting() bool
	ReconnectingAgy([]int) bool
}

func (rh *Host) Companions() CompanionStatus { return rh.companions }

// RestoreAgyCompanion checks the transferred identity before giving the
// stream to the running bridge.
func (rh *Host) RestoreAgyCompanion(_ context.Context, e sessionhost.Hosted, s *hosted.Stream) error {
	state, err := agy.DecodeCompanionState(e.AdapterBlob)
	if err != nil {
		return err
	}
	if rh == nil || !rh.autoCompanions {
		return errors.New("no Antigravity bridge on this node")
	}
	client, meta := s.Connection()
	return rh.companions.Adopt(e, state, client, meta)
}
