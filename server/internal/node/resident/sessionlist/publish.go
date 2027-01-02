package sessionlist

import (
	"context"
	"errors"
	"log"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/resident/listpush"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Gate reads the connection's launch policy, including its initial configuration barrier.
type gate struct {
	sessionListingPending, personaStartedSessionsOnly *atomic.Bool
	sessionConfigReady                                chan struct{}
	state                                             *record.Store
	runtimes                                          *runtimeowner.Directory
}

func NewGate(pending, only *atomic.Bool, ready chan struct{}, state *record.Store, runtimes *runtimeowner.Directory) gate {
	return gate{pending, only, ready, state, runtimes}
}

type Publisher struct {
	gate
	inventory        *listpush.Inventory
	sent             *listpush.SentList
	peer             *rpc.Peer
	managerListPatch *atomic.Bool
	outsideListGen   *atomic.Uint64
	listingDrops     *hooks.ListingDrops
	logger           *log.Logger
	botmuxPending    func() bool
}

func (g gate) Publisher(inventory *listpush.Inventory, sent *listpush.SentList, peer *rpc.Peer, patch *atomic.Bool, generation *atomic.Uint64, drops *hooks.ListingDrops, logger *log.Logger, pending func() bool) Publisher {
	return Publisher{g, inventory, sent, peer, patch, generation, drops, logger, pending}
}

func (n Publisher) Publish(list []proto.Session, incomplete bool) map[string]int64 {
	return n.publishChecked(list, incomplete, false, 0)
}

func (n Publisher) PublishGen(list []proto.Session, gen uint64, incomplete bool) map[string]int64 {
	return n.publishChecked(list, incomplete, true, gen)
}

func (n Publisher) publishChecked(list []proto.Session, incomplete, checkGen bool, gen uint64) map[string]int64 {
	if n.botmuxPending() || !n.Ready() {
		n.NoteDrop("publish")
		return nil
	}
	if checkGen && n.outsideListGen.Load() != gen {
		return nil
	}
	list = n.Visible(list)
	if checkGen && n.outsideListGen.Load() != gen {
		return nil
	}
	revs, changed, accepted := n.inventory.Record(list, incomplete, time.Now(), checkGen, n.outsideListGen, gen)
	if !accepted {
		return nil
	}
	if n.peer == nil {
		return revs
	}
	if changed {
		list = n.inventory.ForManager(list)
		n.sent.Send(n.peer, list, incomplete, n.managerListPatch.Load(), checkGen, n.outsideListGen, gen)
	} else if len(revs) > 0 {
		n.sent.SendRevs(n.peer, revs)
	}
	return revs
}

func (n Publisher) NoteDrop(source string) {
	now := time.Now()
	reason := "gate_closed"
	switch {
	case n.sessionListingPending.Load():
		reason = "sessionListingPending"
	case n.botmuxPending():
		reason = "botmuxPending"
	case n.personaStartedSessionsOnly.Load() && n.state.IsLoading():
		reason = "persona_state_loading"
	}
	n.listingDrops.Drop(now, source, reason, n.logger)
}

func (n Publisher) Ready() bool {
	return !n.sessionListingPending.Load() && (!n.personaStartedSessionsOnly.Load() || !n.state.IsLoading())
}

func (n Publisher) Configured() {
	if n.sessionListingPending.Swap(false) {
		if n.sessionConfigReady != nil {
			close(n.sessionConfigReady)
		}
		n.listingDrops.Open(time.Now(), n.logger)
	}
}

// AwaitConfig: a warm startup can serve a call about many sessions before the rules, in the full node.configure, reach the node.
func (n gate) AwaitConfig(ctx context.Context) error {
	if n.sessionListingPending.Load() && n.sessionConfigReady != nil {
		select {
		case <-n.sessionConfigReady:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// Visible is the list sent to the manager. Keep the full inventory for node operations such as update safety.
func (n Publisher) Visible(list []proto.Session) []proto.Session {
	visible, _ := n.VisibleWithCounts(list)
	return visible
}

// VisibleWithCounts is Visible together with the Persona-only filter accounting: the full inventory
// size, the rows kept and the rows hidden. The counts ride the sessions.list reply so the hub can show how many
// sessions the filter hides on the computer's Work page.
func (n Publisher) VisibleWithCounts(list []proto.Session) ([]proto.Session, devicewire.PersonaFilterCounts) {
	counts := devicewire.PersonaFilterCounts{On: n.personaStartedSessionsOnly.Load(), Total: len(list)}
	if !counts.On {
		counts.Shown = len(list)
		return list, counts
	}
	visible := []proto.Session{}
	for i := range list {
		if row := &list[i]; n.StartedByPersona(row) {
			visible = append(visible, *row)
			visible[len(visible)-1].StartedByPersona = true
		}
	}
	counts.Shown = len(visible)
	counts.Hidden = counts.Total - counts.Shown
	return visible, counts
}

// StartedByPersona resolves the original session launch for live rows, filtering and history.
func (n gate) StartedByPersona(row *proto.Session) bool {
	if owned, known := n.state.LaunchOrigin(row.SessionID); known {
		return owned
	}
	if row.StartedByPersona {
		return true
	}
	transcript := n.runtimes.TranscriptOf(row.SessionID)
	return transcript != "" && n.state.OwnsLaunch(transcript)
}

func (n Publisher) Exists(ctx context.Context, p devicewire.SessionsExistsParams) (devicewire.SessionsExistsReply, error) {
	var none devicewire.SessionsExistsReply
	if p.SessionID == "" {
		return none, errors.New("sessions.exists: session_id is required")
	}
	if err := ctx.Err(); err != nil {
		return none, err
	}
	list, at := n.inventory.Probe()
	if !sessionexec.FreshProbeInventory(at, time.Now()) {
		return none, errors.New("sessions.exists: fresh session inventory unavailable")
	}
	if sessionexec.InventoryContains(list, string(p.SessionID)) {
		return devicewire.SessionsExistsReply{Exists: true}, nil
	}
	if err := ctx.Err(); err != nil {
		return none, err
	}
	return devicewire.SessionsExistsReply{Exists: false}, nil
}
