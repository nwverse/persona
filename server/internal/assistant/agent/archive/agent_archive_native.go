package archive

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistant/nativearchive"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/proto"
)

// The native worker reads a captured publication, never the mutable ledger.
type nativeHost struct{ o *Owner }

func (h nativeHost) Store() platform.Store           { return h.o.host.Store() }
func (h nativeHost) Logf(format string, args ...any) { h.o.host.Logf(format, args...) }
func (h nativeHost) NodeCall(ctx context.Context, m, method string, params, out any) error {
	return h.o.host.NodeCall(ctx, m, method, params, out)
}
func (h nativeHost) PhysicalSession(m, id string) (proto.Session, bool) {
	return h.o.host.PhysicalSession(m, id)
}
func (h nativeHost) RecordSessionSeenAt(ctx context.Context, m, id string, at time.Time) {
	h.o.host.MarkSeen(ctx, m, id, at)
}

// PersonaArchives returns Persona's archive snapshot, loading from the store on a cold start; nil when unavailable.
func (h nativeHost) PersonaArchives() nativearchive.PersonaArchives {
	if m := h.o.ledger.snapshot.Load(); m != nil {
		return loadedArchiveSnapshot{m: m, pub: &h.o.ledger.snapshot}
	}
	if h.o.host.Store() == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), Timeout)
	defer cancel()
	if err := h.o.EnsureLoaded(ctx); err != nil {
		return nil
	}
	m := h.o.ledger.snapshot.Load()
	if m == nil {
		return nil
	}
	return loadedArchiveSnapshot{m: m, pub: &h.o.ledger.snapshot}
}

// loadedArchiveSnapshot is one loaded snapshot of Persona's archive records as the native archive reads them. A nil m
// (no snapshot published yet) has no record.
type loadedArchiveSnapshot struct {
	m   *map[string]archiveread.Record
	pub *archiveread.Publication
}

func (r loadedArchiveSnapshot) Lookup(key string) (s proto.Session, archived, personaOnly, ok bool) {
	if r.m == nil {
		return proto.Session{}, false, false, false
	}
	defer r.pub.Read()()
	p, ok := (*r.m)[key]
	return p.Session.Expand(), p.Archived, p.PersonaOnly() || (p.Archived && idleclose.RequiresRetirementToken(p.Session.Expand(), p.Source)), ok
}

// NativeWanted emits a native archive wish from an idle commit, after the ledger generation is durable.
func (o *Owner) NativeWanted(row proto.Session, archived bool) {
	o.native.Wanted(row, archived)
}

// Native coordinates the runtime's own archive with this owner's publication.
func (o *Owner) Native() *nativearchive.Component { return o.native }
