package assembly

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/externalsources"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/proto"
)

// ExternalSourcesPorts are the root Service questions the external sources ask. The exported alias names an unexported
// constructor record, keeping the composition API explicit without adding an exported-field record to the domain ratchet.
type ExternalSourcesPorts = externalSourcesPorts

type externalSourcesPorts struct {
	AuditFleetAutonomy            func(ctx context.Context, machine, session, toolName, op, setting, summary string, before, after json.RawMessage, restoreTool string, restoreArgs json.RawMessage, class proto.DecisionClass, save func(context.Context) error) error
	DispatchScheduleGuard         func(ctx context.Context, machine, self string) error
	EnsureTodosLoaded             func(ctx context.Context) error
	InternalFleetAutonomyCallerOK func(ctx context.Context, machine, session string) bool
	KnownSpace                    func(ctx context.Context, self string) (string, error)
	SavedLeaders                  func(ctx context.Context) ([]string, bool)
	MainOn                        func(ctx context.Context, machine, session string) bool
	TodoTitle                     func(id string) (string, bool)
	TodosChanged                  func(ctx context.Context)
	TrackTitle                    func(ctx context.Context, slug string) (string, bool)
	SourceRequiresChosenSender    func(source string) bool
}

// NewExternalSources constructs the external sources component on the root's narrow ports.
func NewExternalSources(base platform.Base, request platform.Request, p ExternalSourcesPorts, opts ...externalsources.Option) *externalsources.Component {
	requirePorts("NewExternalSources",
		portCheck{"Base", base != nil},
		portCheck{"Request", request != nil},
		portCheck{"AuditFleetAutonomy", p.AuditFleetAutonomy != nil},
		portCheck{"DispatchScheduleGuard", p.DispatchScheduleGuard != nil},
		portCheck{"EnsureTodosLoaded", p.EnsureTodosLoaded != nil},
		portCheck{"InternalFleetAutonomyCallerOK", p.InternalFleetAutonomyCallerOK != nil},
		portCheck{"KnownSpace", p.KnownSpace != nil},
		portCheck{"SavedLeaders", p.SavedLeaders != nil},
		portCheck{"MainOn", p.MainOn != nil},
		portCheck{"TodoTitle", p.TodoTitle != nil},
		portCheck{"TodosChanged", p.TodosChanged != nil},
		portCheck{"TrackTitle", p.TrackTitle != nil},
		portCheck{"SourceRequiresChosenSender", p.SourceRequiresChosenSender != nil},
	)
	c := externalsources.New(externalSourcesHost{Base: base, Request: request, externalSourcesPorts: p}, opts...)
	return c.WithSourceSenderIdentity(p.SourceRequiresChosenSender)
}

type externalSourcesHost struct {
	platform.Base
	platform.Request
	externalSourcesPorts
}

var _ externalsources.Host = externalSourcesHost{}

func (h externalSourcesHost) AuditFleetAutonomy(ctx context.Context, machine, session, toolName, op, setting, summary string, before, after json.RawMessage, restoreTool string, restoreArgs json.RawMessage, class proto.DecisionClass, save func(context.Context) error) error {
	return h.externalSourcesPorts.AuditFleetAutonomy(ctx, machine, session, toolName, op, setting, summary, before, after, restoreTool, restoreArgs, class, save)
}

func (h externalSourcesHost) DispatchScheduleGuard(ctx context.Context, machine, self string) error {
	return h.externalSourcesPorts.DispatchScheduleGuard(ctx, machine, self)
}

func (h externalSourcesHost) EnsureTodosLoaded(ctx context.Context) error {
	return h.externalSourcesPorts.EnsureTodosLoaded(ctx)
}

func (h externalSourcesHost) InternalFleetAutonomyCallerOK(ctx context.Context, machine, session string) bool {
	return h.externalSourcesPorts.InternalFleetAutonomyCallerOK(ctx, machine, session)
}

func (h externalSourcesHost) KnownSpace(ctx context.Context, self string) (string, error) {
	return h.externalSourcesPorts.KnownSpace(ctx, self)
}

func (h externalSourcesHost) Leaders(ctx context.Context) ([]string, bool) {
	return h.externalSourcesPorts.SavedLeaders(ctx)
}

func (h externalSourcesHost) MainOn(ctx context.Context, machine, session string) bool {
	return h.externalSourcesPorts.MainOn(ctx, machine, session)
}

func (h externalSourcesHost) TodoTitle(id string) (string, bool) {
	return h.externalSourcesPorts.TodoTitle(id)
}

func (h externalSourcesHost) TodosChanged(ctx context.Context) {
	h.externalSourcesPorts.TodosChanged(ctx)
}

func (h externalSourcesHost) TrackTitle(ctx context.Context, slug string) (string, bool) {
	return h.externalSourcesPorts.TrackTitle(ctx, slug)
}

// RegisterExternalSources registers the source-binding and watch route modules through the kernel.
func RegisterExternalSources(reg *seam.Registry, component *externalsources.Component) {
	reg.Register(component.SourceRoutes())
	reg.Register(component.WatchRoutes())
}
