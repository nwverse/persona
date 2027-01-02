package assembly

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// DurableHistoryPorts are the conversation availability, fleet, settings and logical-conversation questions durable
// history asks of the root. The exported alias names an unexported constructor record, keeping the composition API
// explicit without adding an exported-field record to the domain ratchet.
type DurableHistoryPorts = durableHistoryPorts

type durableHistoryPorts struct {
	ConversationAvailable func(ctx context.Context, machine, id string) error
	Eligible              func(ctx context.Context, machine, sid string) bool
	ListedSession         func(ctx context.Context, machine, sid string) (proto.Session, bool)
	ListedSessions        func(ctx context.Context, machine string) ([]proto.Session, bool)
	LogicalConversation   func(ctx context.Context, machine, sid string) (*db.LogicalConversation, error)
	ObserveLogical        func(ctx context.Context, machine, sid, previous, history string, end int, revision int64) error
	PhysicalAliases       func(machine string) []string
	SameMachine           func(a, b string) bool
	Shadows               func(ctx context.Context) func(machine, sid string) bool
	AfterHistorySync      func(ctx context.Context, st durablehistory.PageStore, machine string, c proto.Session)
}

// NewDurableHistory constructs durable history on the root's narrow ports. Required platform, collaborator, and
// post-sync ports are verified at construction time so none can be silently dropped.
func NewDurableHistory(base platform.Base, routes platform.Routes, p DurableHistoryPorts, opts ...durablehistory.Option) *durablehistory.Component {
	requireDurableHistoryPorts(base, routes, p)
	allOpts := make([]durablehistory.Option, 0, len(opts)+5)
	allOpts = append(allOpts,
		durablehistory.WithAvailability(p.ConversationAvailable, p.Eligible, p.Shadows),
		durablehistory.WithFleetSessions(p.ListedSession, p.ListedSessions),
		durablehistory.WithLogicalHistory(p.LogicalConversation, p.ObserveLogical),
		durablehistory.WithMachineIdentity(p.PhysicalAliases, p.SameMachine),
		durablehistory.WithAfterHistorySync(p.AfterHistorySync),
	)
	allOpts = append(allOpts, opts...)
	return durablehistory.New(durableHistoryHost{Base: base, Routes: routes}, allOpts...)
}

func requireDurableHistoryPorts(base platform.Base, routes platform.Routes, p DurableHistoryPorts) {
	requirePorts("NewDurableHistory",
		portCheck{"Base", base != nil},
		portCheck{"Routes", routes != nil},
		portCheck{"ConversationAvailable", p.ConversationAvailable != nil},
		portCheck{"Eligible", p.Eligible != nil},
		portCheck{"ListedSession", p.ListedSession != nil},
		portCheck{"ListedSessions", p.ListedSessions != nil},
		portCheck{"LogicalConversation", p.LogicalConversation != nil},
		portCheck{"ObserveLogical", p.ObserveLogical != nil},
		portCheck{"PhysicalAliases", p.PhysicalAliases != nil},
		portCheck{"SameMachine", p.SameMachine != nil},
		portCheck{"Shadows", p.Shadows != nil},
		portCheck{"AfterHistorySync", p.AfterHistorySync != nil},
	)
}

type durableHistoryHost struct {
	platform.Base
	platform.Routes
}

var _ durablehistory.Host = durableHistoryHost{}

// HistoryLoopPorts are the other sweeps the durable-history loop drives and the current logical-index question.
type HistoryLoopPorts = historyLoopPorts

type historyLoopPorts struct {
	Store                func() platform.Store
	LogicalSweep         func(ctx context.Context)
	ConvSwitchWake       func()
	MachineFallbackSweep func(ctx context.Context, now time.Time)
	HasLogicalIndex      func(ctx context.Context) bool
}

// RunHistoryLoop does bounded revision-driven pulls, without a session subscription or a connected UI. It also catches
// up after manager/node reconnects and rollback, while keeping logical, conversation-switch and machine-fallback
// sweeps decoupled from slow durable-history sweeps so switches and queued inputs are never head-of-line blocked.
func RunHistoryLoop(ctx context.Context, history *durablehistory.Component, p HistoryLoopPorts) {
	if _, ok := p.Store().(durablehistory.PageStore); !ok {
		return
	}
	histWake := make(chan struct{}, 1)
	histDone := make(chan struct{})
	go func() {
		defer close(histDone)
		for {
			select {
			case <-ctx.Done():
				return
			case <-histWake:
			}
			if ctx.Err() != nil {
				return
			}
			if st := history.DB(ctx); st != nil {
				history.Sweep(ctx, st)
			} else if st, ok := p.Store().(durablehistory.PageStore); ok && p.HasLogicalIndex(ctx) {
				syncCtx := context.WithValue(context.WithValue(ctx, histguard.LogicalSourceKey{}, true), histguard.LogicalHistoryOnlyKey{}, true)
				history.Sweep(syncCtx, st)
			}
		}
	}()
	defer func() { <-histDone }()
	history.Wake()
	wake := history.Wakes()
	for {
		p.LogicalSweep(ctx)
		p.ConvSwitchWake()
		p.MachineFallbackSweep(ctx, time.Now())
		select {
		case histWake <- struct{}{}:
		default:
		}
		timer := time.NewTimer(5 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-wake:
			timer.Stop()
		case <-timer.C:
		}
		// Multiple revisions in one burst share a pull, and source reads stay bounded.
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
