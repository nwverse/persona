package assembly

import (
	"context"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/searchindex"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// SearchIndexPorts are the root questions the chat search index asks. The exported alias names an unexported
// constructor record, keeping the composition API explicit without adding an exported-field record to the domain
// ratchet.
type SearchIndexPorts = searchIndexPorts

type searchIndexPorts struct {
	ConversationAvailable func(ctx context.Context, machine, id string) error
	ConversationDeleted   func(ctx context.Context, machine, id string) (bool, error)
	Conversations         func(ctx context.Context) ([]proto.Session, string)
	DeletionFence         func() sync.Locker
	DeletionLedger        func(ctx context.Context) func(machine, session string) bool
	LogicalIndexCached    func() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation)
	MachineID             func(ctx context.Context) string
	OwnerLines            func(ctx context.Context, c proto.Session, rows []db.SearchItemRow, items []proto.Item)
	PhysicalAliases       func(machine string) []string
	PressureCheck         func(ctx context.Context) bool
	StoreDurable          func() bool
}

// NewSearchIndex constructs the chat search index on the root's narrow ports. Required platform, owner-lookup, and
// collaborator ports are verified at construction time so none can be silently dropped.
func NewSearchIndex(base platform.Base, routes platform.Routes, p SearchIndexPorts, opts ...searchindex.Option) *searchindex.Component {
	requireSearchIndexPorts(base, routes, p)
	allOpts := make([]searchindex.Option, 0, len(opts)+1)
	if p.PressureCheck != nil {
		allOpts = append(allOpts, searchindex.WithPressureCheck(p.PressureCheck))
	}
	allOpts = append(allOpts, opts...)
	return searchindex.NewWithOwners(searchIndexHost{Base: base, Routes: routes, searchIndexPorts: p},
		p.LogicalIndexCached, p.PhysicalAliases, allOpts...)
}

func requireSearchIndexPorts(base platform.Base, routes platform.Routes, p SearchIndexPorts) {
	checks := []struct {
		name string
		ok   bool
	}{
		{"Base", base != nil},
		{"Routes", routes != nil},
		{"ConversationAvailable", p.ConversationAvailable != nil},
		{"ConversationDeleted", p.ConversationDeleted != nil},
		{"Conversations", p.Conversations != nil},
		{"DeletionFence", p.DeletionFence != nil},
		{"DeletionLedger", p.DeletionLedger != nil},
		{"LogicalIndexCached", p.LogicalIndexCached != nil},
		{"MachineID", p.MachineID != nil},
		{"OwnerLines", p.OwnerLines != nil},
		{"PhysicalAliases", p.PhysicalAliases != nil},
		{"StoreDurable", p.StoreDurable != nil},
	}
	for _, check := range checks {
		if !check.ok {
			panic("assembly.NewSearchIndex: missing required port " + check.name)
		}
	}
}

type searchIndexHost struct {
	platform.Base
	platform.Routes
	searchIndexPorts
}

var _ searchindex.Host = searchIndexHost{}

func (h searchIndexHost) ConversationAvailable(ctx context.Context, machine, id string) error {
	return h.searchIndexPorts.ConversationAvailable(ctx, machine, id)
}
func (h searchIndexHost) ConversationDeleted(ctx context.Context, machine, id string) (bool, error) {
	return h.searchIndexPorts.ConversationDeleted(ctx, machine, id)
}
func (h searchIndexHost) Conversations(ctx context.Context) ([]proto.Session, string) {
	return h.searchIndexPorts.Conversations(ctx)
}
func (h searchIndexHost) DeletionFence() sync.Locker { return h.searchIndexPorts.DeletionFence() }
func (h searchIndexHost) DeletionLedger(ctx context.Context) func(machine, session string) bool {
	return h.searchIndexPorts.DeletionLedger(ctx)
}
func (h searchIndexHost) MachineID(ctx context.Context) string {
	return h.searchIndexPorts.MachineID(ctx)
}
func (h searchIndexHost) OwnerLines(ctx context.Context, c proto.Session, rows []db.SearchItemRow, items []proto.Item) {
	h.searchIndexPorts.OwnerLines(ctx, c, rows, items)
}
func (h searchIndexHost) StoreDurable() bool { return h.searchIndexPorts.StoreDurable() }

// RegisterSearchIndex registers the search route and the index sweep through the kernel.
func RegisterSearchIndex(reg *seam.Registry, component *searchindex.Component) {
	reg.Register(searchIndexModule{component: component})
}

type searchIndexModule struct{ component *searchindex.Component }

func (m searchIndexModule) Name() seam.ModuleName { return seam.NewModuleName("search-index") }
func (m searchIndexModule) Register(k seam.Kernel) {
	m.component.RoutesOn(kernelRoutes{k})
	k.Loop(seam.NewLoopName("search-index"), m.component.Loop)
}
