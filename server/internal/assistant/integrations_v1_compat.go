package assistant

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/integrationcatalog"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/extmgr"
)

// The projection reads the settings of the manager in this process. The request can select an owner at the hub,
// while every ref here is stamped with the identity this assistant was started with.
type integrationReads interface {
	IntegrationExtensions(context.Context) ([]assistantwire.IntegrationExtensionRead, error)
	IntegrationChannels(context.Context) ([]channel.View, error)
	IntegrationConnectors(context.Context) ([]assistantwire.IntegrationConnectorRead, error)
	IntegrationSubscriptions(context.Context) ([]assistantwire.IntegrationSubscriptionRead, error)
	IntegrationServices(context.Context) []assistantwire.IntegrationServiceRead
	IntegrationServiceRegistrations(context.Context) []assistantwire.IntegrationServiceRegistration
	IntegrationConfiguration(context.Context, string) ([]string, error)
}

var _ integrationReads = (*extmgr.Manager)(nil)

type integrationsV1Compat struct{ s *Service }

func (integrationsV1Compat) Name() seam.ModuleName {
	return seam.NewModuleName("integrations-projection")
}

func (x integrationsV1Compat) Register(k seam.Kernel) {
	for _, route := range []struct {
		pattern string
		serve   http.HandlerFunc
	}{
		{assistantwire.IntegrationsCatalogRoute, x.catalog},
		{assistantwire.IntegrationsDetailRoute, x.detail},
	} {
		k.Route(seam.NewRoute(route.pattern, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "private, no-store")
			// The underlying settings reads are for full-access clients. A composite read keeps that boundary.
			if !k.Full(r) {
				apierr.Write(w, http.StatusForbidden, errors.New(http.StatusText(http.StatusForbidden)))
				return
			}
			route.serve(w, withRequestLang(r))
		}))
	}
}

func (x integrationsV1Compat) catalog(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), integrationReadTimeout)
	defer cancel()
	reads := x.reader()
	reads.load(ctx, integrationcatalog.CollectionReads|integrationcatalog.ReadServiceStatus)
	apierr.WriteJSON(w, integrationcatalog.NewBook(reads.manager, reads.input).LegacyCatalog())
}

func (x integrationsV1Compat) detail(w http.ResponseWriter, r *http.Request) {
	key := integrationcatalog.Key{Kind: assistantwire.IntegrationKind(r.PathValue("kind")), ID: assistantwire.IntegrationResourceID(r.PathValue("id"))}
	if !key.Kind.Valid() {
		apierr.Write(w, http.StatusNotFound, errors.New(http.StatusText(http.StatusNotFound)))
		return
	}
	reads := x.reader()
	ctx, cancel := context.WithTimeout(r.Context(), integrationReadTimeout)
	book, availability := reads.detail(ctx, key)
	cancel()
	if root, ok := book.Root(key); ok {
		apierr.WriteJSON(w, book.LegacyDetail(root, availability, reads.configuration(r.Context(), root)))
		return
	}
	if book.Failed(key.Kind) {
		apierr.WriteCode(w, http.StatusServiceUnavailable, "unavailable", errors.New(http.StatusText(http.StatusServiceUnavailable)))
		return
	}
	apierr.Write(w, http.StatusNotFound, errors.New(http.StatusText(http.StatusNotFound)))
}

func (r *integrationReader) configuration(ctx context.Context, root integrationcatalog.Key) integrationcatalog.Configuration {
	var config integrationcatalog.Configuration
	if root.Kind == assistantwire.IntegrationKindExtension {
		ctx, cancel := context.WithTimeout(ctx, integrationReadTimeout)
		defer cancel()
		config.Groups, config.Err = r.source.IntegrationConfiguration(ctx, string(root.ID))
	}
	return config
}

// Each source reads independently with a shorter deadline than the hub relay. The connector and channel readers
// pass the deadline to their status calls.
const integrationReadTimeout = 4 * time.Second

// integrationReader owns a request's inputs. A dependent read reuses the results of earlier reads in the same request.
type integrationReader struct {
	manager  assistantwire.IntegrationManagerID
	source   integrationReads
	loaded   uint8
	input    integrationcatalog.Input
	services []assistantwire.IntegrationServiceRegistration
}

func (x integrationsV1Compat) reader() integrationReader {
	id := x.s.managerIdentity()
	out := integrationReader{manager: assistantwire.IntegrationManagerID(id), source: x.s.integrationReads}
	if out.source == nil {
		out.input = integrationcatalog.Input{ExtensionsErr: integrationcatalog.ErrRead, ChannelsErr: integrationcatalog.ErrRead,
			ConnectorsErr: integrationcatalog.ErrRead, SubscriptionsErr: integrationcatalog.ErrRead}
	}
	return out
}

func (r *integrationReader) load(ctx context.Context, wanted uint8) {
	needed := wanted &^ r.loaded
	r.loaded |= needed
	if r.source == nil {
		return
	}
	var reads sync.WaitGroup
	if needed&integrationcatalog.ReadExtensions != 0 {
		reads.Go(func() { r.input.Extensions, r.input.ExtensionsErr = r.source.IntegrationExtensions(ctx) })
	}
	if needed&integrationcatalog.ReadChannels != 0 {
		reads.Go(func() { r.input.Channels, r.input.ChannelsErr = r.source.IntegrationChannels(ctx) })
	}
	if needed&integrationcatalog.ReadConnectors != 0 {
		reads.Go(func() { r.input.Connectors, r.input.ConnectorsErr = r.source.IntegrationConnectors(ctx) })
	}
	if needed&integrationcatalog.ReadSubscriptions != 0 {
		reads.Go(func() { r.input.Subscriptions, r.input.SubscriptionsErr = r.source.IntegrationSubscriptions(ctx) })
	}
	if needed&integrationcatalog.ReadServiceStatus != 0 {
		reads.Go(func() { r.input.Services = r.source.IntegrationServices(ctx) })
	} else if needed&integrationcatalog.ReadServiceRegistrations != 0 {
		reads.Go(func() {
			r.services = r.source.IntegrationServiceRegistrations(ctx)
			r.input.Services = make([]assistantwire.IntegrationServiceRead, 0, len(r.services))
			for _, service := range r.services {
				r.input.Services = append(r.input.Services, service.IntegrationServiceRead)
			}
		})
	}
	reads.Wait()
}

func (r *integrationReader) detail(ctx context.Context, key integrationcatalog.Key) (*integrationcatalog.Book, uint8) {
	lookup := r.lookup(ctx, key)
	root, ok := lookup.Root(key)
	if !ok {
		return lookup, r.loaded
	}
	// An alias opens the same view as its owner. Read the sources that can contribute sections or alerts to that owner.
	switch root.Kind {
	case assistantwire.IntegrationKindExtension:
		needed := integrationcatalog.CollectionReads | integrationcatalog.ReadServiceRegistrations
		r.load(ctx, needed)
		return integrationcatalog.NewBook(r.manager, r.input), needed
	case assistantwire.IntegrationKindService:
		return r.serviceDetail(ctx, root.ID)
	case assistantwire.IntegrationKindConnector:
		r.load(ctx, integrationcatalog.ReadSubscriptions)
		input := r.input
		input.Connectors = integrationMatching(input.Connectors, func(v assistantwire.IntegrationConnectorRead) bool { return v.ID == root.ID })
		input.Subscriptions = integrationMatching(input.Subscriptions, func(v assistantwire.IntegrationSubscriptionRead) bool {
			return !v.Push && v.Connector == root.ID
		})
		return integrationcatalog.NewBook(r.manager, input), r.loaded
	default:
		return lookup, r.loaded
	}
}

// lookup resolves the requested address before reading anything solely needed to render its owner.
func (r *integrationReader) lookup(ctx context.Context, key integrationcatalog.Key) *integrationcatalog.Book {
	switch key.Kind {
	case assistantwire.IntegrationKindService, assistantwire.IntegrationKindChannel, assistantwire.IntegrationKindConnector:
		r.load(ctx, integrationcatalog.ReadServiceRegistrations)
		services := integrationcatalog.NewBook(r.manager, r.input)
		if _, ok := services.Root(key); key.Kind == assistantwire.IntegrationKindService || ok {
			return services
		}
	}
	var input integrationcatalog.Input
	switch key.Kind {
	case assistantwire.IntegrationKindExtension:
		r.load(ctx, integrationcatalog.ReadExtensions)
		input = r.input
		input.Extensions = integrationMatching(input.Extensions, func(v assistantwire.IntegrationExtensionRead) bool { return v.ID == key.ID })
	case assistantwire.IntegrationKindChannel:
		r.load(ctx, integrationcatalog.ReadChannels)
		input = r.input
		input.Channels = integrationMatching(input.Channels, func(v channel.View) bool {
			return assistantwire.IntegrationResourceID(v.ID) == key.ID
		})
	case assistantwire.IntegrationKindConnector:
		r.load(ctx, integrationcatalog.ReadConnectors)
		input = r.input
		input.Connectors = integrationMatching(input.Connectors, func(v assistantwire.IntegrationConnectorRead) bool { return v.ID == key.ID })
	case assistantwire.IntegrationKindSubscription, assistantwire.IntegrationKindPushSource:
		r.load(ctx, integrationcatalog.ReadSubscriptions)
		push := key.Kind == assistantwire.IntegrationKindPushSource
		subscriptions := integrationMatching(r.input.Subscriptions, func(v assistantwire.IntegrationSubscriptionRead) bool {
			return v.ID == key.ID && v.Push == push
		})
		if !push && r.input.SubscriptionsErr == nil && len(subscriptions) != 0 {
			r.load(ctx, integrationcatalog.ReadConnectors|integrationcatalog.ReadServiceRegistrations)
		}
		input = r.input
		input.Subscriptions = subscriptions
		input.Connectors = integrationMatching(input.Connectors, func(v assistantwire.IntegrationConnectorRead) bool {
			for _, subscription := range subscriptions {
				if v.ID == subscription.Connector {
					return true
				}
			}
			return false
		})
	}
	lookup := integrationcatalog.NewBook(r.manager, input)
	if lookup.UsesExtensionOwnership() {
		r.load(ctx, integrationcatalog.ReadExtensions)
		input.Extensions, input.ExtensionsErr = r.input.Extensions, r.input.ExtensionsErr
		return integrationcatalog.NewBook(r.manager, input)
	}
	return lookup
}

func (r *integrationReader) serviceDetail(ctx context.Context, id assistantwire.IntegrationResourceID) (*integrationcatalog.Book, uint8) {
	var needed uint8
	var connector assistantwire.IntegrationResourceID
	var probe sync.WaitGroup
	for i, service := range r.services {
		if service.ID != id {
			continue
		}
		connector = service.Connector
		if connector != "" {
			needed = integrationcatalog.ReadSubscriptions
			if !service.LegacyConnectorAlias {
				needed |= integrationcatalog.ReadConnectors
			}
		}
		probe.Go(func() { r.input.Services[i] = service.Read(ctx) })
		break
	}
	r.load(ctx, needed)
	probe.Wait()
	input := integrationcatalog.Input{Services: r.input.Services}
	if needed&integrationcatalog.ReadConnectors != 0 {
		input.ConnectorsErr = r.input.ConnectorsErr
		input.Connectors = integrationMatching(r.input.Connectors, func(v assistantwire.IntegrationConnectorRead) bool { return v.ID == connector })
	}
	if needed&integrationcatalog.ReadSubscriptions != 0 {
		input.SubscriptionsErr = r.input.SubscriptionsErr
		input.Subscriptions = integrationMatching(r.input.Subscriptions, func(v assistantwire.IntegrationSubscriptionRead) bool {
			return !v.Push && v.Connector == connector
		})
	}
	return integrationcatalog.NewBook(r.manager, input), needed | integrationcatalog.ReadServiceStatus
}

func integrationMatching[T any](values []T, match func(T) bool) []T {
	var out []T
	for _, value := range values {
		if match(value) {
			out = append(out, value)
		}
	}
	return out
}
