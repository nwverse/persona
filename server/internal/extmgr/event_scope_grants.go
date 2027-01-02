package extmgr

// Implied event grants (#19435, docs/extensions/extensions.md "Events that gained a scope"): thin manager wiring
// around eventbus.ImpliedGrantState for persistence, background retry, audit emission, and DELETE …/-/implied-events.

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/eventbus"
)

// eventGrantsRetry is how long a failed write of the setting waits before it is tried again.
var eventGrantsRetry = 30 * time.Second

// extensionEventGrants are the implied event grants in memory.
type extensionEventGrants struct {
	mu       sync.Mutex
	save     sync.Mutex // one write at a time, of the newest
	settings eventbus.ImpliedGrantState
	audits   []eventbus.ImpliedGrantAudit
	retrying bool
}

// loadEventGrants reads the implied grants, then checks every install no manager with this code has seen
// (considerEventGrants) when listed is true.
func (ps *extensions) loadEventGrants(ctx context.Context, listed bool) {
	if ps.h == nil || ps.h.store == nil {
		return
	}
	var in eventbus.ImpliedGrantState
	if _, err := ps.h.store.Setting(ctx, eventbus.ImpliedEventGrantsKey, &in); err != nil {
		ps.logf("extensions: implied event grants: %v", err)
		return
	}
	g := &ps.eventGrants
	g.mu.Lock()
	g.settings.ReplacePreservingConsidered(in)
	g.mu.Unlock()
	if listed {
		ps.considerEventGrants(ctx)
	}
}

func (ps *extensions) considerEventGrants(ctx context.Context) {
	g := &ps.eventGrants
	g.mu.Lock()
	audits, changed := g.settings.Consider(time.Now().UTC(), ps.reg.DormantKeys(), ps.reg.List(), ps.logf)
	g.audits = append(g.audits, audits...)
	g.mu.Unlock()
	if changed {
		ps.persistEventGrants(ctx)
	}
}

func (ps *extensions) noteOwnRevision(ctx context.Context, c extension.Change) {
	p := ps.reg.Snapshot(c.ID)
	g := &ps.eventGrants
	g.mu.Lock()
	audit, changed := g.settings.NoteOwnRevision(p, c.Old, ps.logf)
	if audit != nil {
		g.audits = append(g.audits, *audit)
	}
	g.mu.Unlock()
	if changed {
		ps.persistEventGrants(ctx)
	}
}

// eventGrantsChanged is the registry's news, for the implied grants.
func (ps *extensions) eventGrantsChanged(ctx context.Context, c extension.Change) {
	switch c.Kind {
	case "installed", "upgraded", "renamed", "rolled_back", "attached", "detached":
		ps.noteOwnRevision(ctx, c)
	}
}

func (ps *extensions) persistEventGrants(ctx context.Context) {
	if err := ps.saveEventGrants(ctx); err != nil {
		ps.logf("extensions: implied event grants: %v (tried again)", err)
		ps.retryEventGrants()
	}
}

func (ps *extensions) retryEventGrants() {
	g := &ps.eventGrants
	g.mu.Lock()
	if g.retrying {
		g.mu.Unlock()
		return
	}
	g.retrying = true
	g.mu.Unlock()
	ctx := ps.runtimeContext(context.Background())
	go func() {
		defer func() {
			g.mu.Lock()
			g.retrying = false
			g.mu.Unlock()
		}()
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(eventGrantsRetry):
			}
			if err := ps.saveEventGrants(ctx); err == nil {
				return
			}
		}
	}()
}

func (ps *extensions) saveEventGrants(ctx context.Context) error {
	if ps.h == nil || ps.h.store == nil {
		return nil
	}
	g := &ps.eventGrants
	g.save.Lock()
	defer g.save.Unlock()
	g.mu.Lock()
	out := g.settings.Clone()
	audits := g.audits
	g.audits = nil
	g.mu.Unlock()
	if err := ps.h.store.PutSetting(ctx, eventbus.ImpliedEventGrantsKey, out); err != nil {
		g.mu.Lock()
		g.audits = append(audits, g.audits...)
		g.mu.Unlock()
		return err
	}
	for _, a := range audits {
		ps.reg.Audit(ctx, a.ID(), a.Action(), eventbus.ImpliedEventActor, a.Detail())
	}
	return nil
}

func (ps *extensions) impliedHears(id, topic string) bool {
	p := ps.reg.Snapshot(id)
	g := &ps.eventGrants
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.settings.Hears(p, topic)
}

func (ps *extensions) impliedEvents(p *extension.Extension) []string {
	g := &ps.eventGrants
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.settings.ImpliedEvents(p)
}

// eventSubscribers are the extensions told topic: subscribed and granted one of its scopes (EventScopes), or, for a
// topic of EventsScopedLater, holding its implied grant. Every emitter asks this, never the registry alone.
func (ps *extensions) eventSubscribers(topic string) []string {
	ids := ps.reg.EventSubscribers(topic, extension.EventScopes[topic])
	if !slices.Contains(extension.EventsScopedLater, topic) {
		return ids
	}
	for _, id := range ps.reg.EventSubscribers(topic, nil) {
		if !slices.Contains(ids, id) && ps.impliedHears(id, topic) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

func (ps *extensions) revokeImpliedEvents(ctx context.Context, p *extension.Extension, topic, who string) error {
	g := &ps.eventGrants
	g.mu.Lock()
	gone, err := g.settings.Revoke(p, topic)
	g.mu.Unlock()
	if err != nil || len(gone) == 0 {
		return err
	}
	if err := ps.saveEventGrants(ctx); err != nil {
		return err
	}
	ps.reg.Audit(ctx, p.Record.ID, "event_scope_implied_revoke", who, map[string]any{"topics": gone})
	ps.logf("extension %s: implied grant of %v revoked (by %s)", p.Record.ID, gone, who)
	return nil
}

func (ps *extensions) forgetEventGrants(ctx context.Context, key string) {
	g := &ps.eventGrants
	g.mu.Lock()
	changed := g.settings.Forget(key)
	g.mu.Unlock()
	if changed && ps.h != nil && ps.h.store != nil {
		ps.persistEventGrants(ctx)
	}
}

// eventGrantRoutes: DELETE /api/v1/extensions/{id}/-/implied-events[?topic=…] revokes an implied event grant (all of
// the extension's without a topic) and answers the extension's detail.
func (h *Manager) eventGrantRoutes(api *http.ServeMux, full func(f func(w http.ResponseWriter, r *http.Request, p *extension.Extension)) http.HandlerFunc) {
	api.HandleFunc("DELETE /api/v1/extensions/{id}/-/implied-events", full(func(w http.ResponseWriter, r *http.Request, p *extension.Extension) {
		ps := h.extensions
		if err := ps.revokeImpliedEvents(r.Context(), p, r.URL.Query().Get("topic"), actor(r)); err != nil {
			code, status := "internal", http.StatusInternalServerError
			if errors.Is(err, eventbus.ErrNoImpliedEvent) {
				code, status = "bad_request", http.StatusBadRequest
			}
			writeExtensionResponseError(w, r, status, code, err)
			return
		}
		d, ok := ps.detailSnapshot(r.Context(), p.Record.ID)
		if !ok {
			writeExtensionResponseError(w, r, http.StatusNotFound, "not_found", errNoExtension)
			return
		}
		writeExtensionJSON(w, r, detailOut(r, d))
	}))
}
