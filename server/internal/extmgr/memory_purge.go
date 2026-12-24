package extmgr

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
)

func memoryPurgeTargets(p *extension.Extension) []assistantwire.PurgeTarget {
	if p == nil {
		return nil
	}
	m := p.Full
	if m == nil {
		m = p.Manifest
	}
	var out []assistantwire.PurgeTarget
	for _, item := range m.MemorySources() {
		out = append(out, assistantwire.PurgeTarget{
			Installation: db.ExtensionInstallationScope(p.Record.StorageKey(), p.Record.InstalledAt),
			Dataset:      item.ID,
		})
	}
	return out
}

func (h *Manager) memoryPurgeInventory() []assistantwire.PurgeTarget {
	var out []assistantwire.PurgeTarget
	if h.extensions != nil {
		for _, p := range h.extensions.reg.Snapshots() {
			out = append(out, memoryPurgeTargets(p)...)
			if target, ok := h.extensions.retainPurgeTarget(p); ok && !slices.Contains(out, target) {
				out = append(out, target)
			}
		}
	}
	return out
}

func (h *Manager) archivePurgeSelector(source string, inbox bool) assistantwire.PurgeSelector {
	s := assistantwire.PurgeSelector{Source: source, IncludeInbox: inbox}
	if c := h.connectorByID(source); c != nil {
		s.ArchiveSources = h.forgetArchiveSources(c)
	}
	return s
}

// beginConnectorPurge fences the data before the connector's slow switch and
// drain. Replaying a locally settled request does not switch off a connector
// the owner has since explicitly enabled.
func (h *Manager) beginConnectorPurge(ctx context.Context, source string, inbox bool, id assistantwire.PurgeID) (assistantwire.PurgeID, *sourceForgotten, error) {
	st := memorypurge.StoreOf(h.store)
	if st == nil {
		return id, nil, nil
	}
	i, err := memorypurge.Accept(ctx, st, id, h.archivePurgeSelector(source, inbox), h.memoryPurgeInventory())
	if err != nil {
		return "", nil, err
	}
	if i.LocalSettled() {
		result := sourceForgotten{KBForgotten: i.Archive, Inbox: i.Inbox, PurgeID: i.Tombstone.ID, PurgePhase: i.Phase}
		return i.Tombstone.ID, &result, nil
	}
	return i.Tombstone.ID, nil, nil
}

// forgetCoordinated establishes the durable fence before asking either local
// store to delete. The connector's existing cleanup reservation stops new
// collection. The old response counts continue to describe local deletion.
func (h *Manager) forgetCoordinated(ctx context.Context, source string, inbox bool, id assistantwire.PurgeID, totals bool) (sourceForgotten, error) {
	st := memorypurge.StoreOf(h.store)
	if st == nil {
		// In-process embedders without a durable manager store retain the
		// legacy deletion route.
		var out sourceForgotten
		counts, err := h.forgetArchive(ctx, source)
		out.KBForgotten = counts
		if inbox {
			n, inboxErr := h.forgetConnectorInbox(ctx, source)
			out.Inbox = n
			err = errors.Join(err, inboxErr)
		}
		return out, err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), kbForgetWait)
	defer cancel()
	h.purgeMu.Lock()
	defer h.purgeMu.Unlock()
	intent, err := memorypurge.Accept(ctx, st, id, h.archivePurgeSelector(source, inbox), h.memoryPurgeInventory())
	if err != nil {
		return sourceForgotten{}, err
	}
	return h.resumeConnectorPurge(ctx, st, intent, totals)
}

func (h *Manager) resumeConnectorPurge(ctx context.Context, st memorypurge.Store, intent assistantwire.PurgeIntent, totals bool) (sourceForgotten, error) {
	t := intent.Tombstone
	source := t.Selector.Source
	out := sourceForgotten{PurgeID: t.ID, PurgePhase: intent.Phase}
	if totals {
		out.KBForgotten, out.Inbox = intent.Archive, intent.Inbox
	}
	var err error
	if !intent.ArchiveDone && !h.kbOff() {
		counts, callErr := buswire.Call(ctx, h.kbCaller(), assistantwire.KBForgetMethod, assistantwire.KBForget{
			Source: source, ArchiveSources: t.Selector.ArchiveSources, PurgeID: t.ID,
		})
		out.KBForgotten = counts
		err = errors.Join(err, callErr)
		// A new assistant records its own verified local step. An older
		// one still answers the same bus method, but has no readback yet.
	}
	if !intent.InboxDone {
		n, callErr := h.forgetConnectorInbox(ctx, source)
		out.Inbox = n
		if callErr == nil {
			// Check the durable rows while the source remains stopped.
			if reader, ok := h.store.(interface {
				HasInboxSource(context.Context, string) (bool, error)
			}); ok {
				var remains bool
				remains, callErr = reader.HasInboxSource(ctx, source)
				if callErr == nil && remains {
					callErr = memorypurge.ErrReadback
				}
			}
			if callErr == nil {
				_, callErr = memorypurge.InboxDone(ctx, st, t, n)
			}
		}
		err = errors.Join(err, callErr)
	}
	if t.Selector.IncludeInbox {
		h.avatars.Drop(source)
	}
	if err != nil {
		_ = memorypurge.Failed(ctx, st, t)
	}
	ledger, loadErr := memorypurge.Load(ctx, st)
	if loadErr != nil {
		return out, errors.Join(err, loadErr)
	}
	intent = ledger.Intents[t.ID]
	if intent.LocalSettled() {
		intent, loadErr = memorypurge.ResumeEngines(ctx, st, intent, h.resolvePurgeEngine)
	}
	out.PurgePhase = intent.Phase
	return out, errors.Join(err, loadErr)
}

// resolvePurgeEngine only admits an adapter for the exact live installation
// and enabled dataset. Legacy memory_sources has no receipt/readback method.
func (h *Manager) resolvePurgeEngine(target assistantwire.PurgeTarget) memorypurge.Engine {
	if h.extensions == nil {
		return nil
	}
	if h.opts.MemoryPurgeEngine == nil {
		grant, ok := h.memoryRetainGrant()
		if !ok || grant.target != target {
			return nil
		}
		return archiveMemoryPurge{manager: h, grant: grant}
	}
	for _, src := range h.extensions.reg.MemorySources() {
		if !src.On {
			continue
		}
		p := h.extensions.reg.Snapshot(src.Extension)
		configured, configuredOK := h.extensions.retainPurgeTarget(p)
		if !(src.Contribution == target.Dataset && slices.Contains(memoryPurgeTargets(p), target)) && !(configuredOK && configured == target) {
			continue
		}
		hp := h.extensions.get(src.Extension)
		if hp != nil && hp.proc != nil {
			return h.opts.MemoryPurgeEngine(target)
		}
	}
	return nil
}

// A configured dataset can have a different identity from its contribution.
// Keep its deletion obligation even while the installation is switched off.
func (ps *extensions) retainPurgeTarget(p *extension.Extension) (assistantwire.PurgeTarget, bool) {
	b := ps.memory.engineConfig().archiveWriter()
	if b == nil || p == nil || p.Record.ID != b.Extension || !p.Record.InstalledAt.Equal(b.InstalledAt) {
		return assistantwire.PurgeTarget{}, false
	}
	return assistantwire.PurgeTarget{Installation: db.ExtensionInstallationScope(p.Record.StorageKey(), p.Record.InstalledAt), Dataset: b.Dataset}, true
}

// The retry loop also picks up intents from a restored bundle, and keeps
// completed local work while a disabled or offline engine is outstanding.
func (h *Manager) memoryPurgeLoop(ctx context.Context) {
	st := memorypurge.StoreOf(h.store)
	if st == nil {
		return
	}
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		if !h.drQuarantined() {
			h.retryMemoryPurges(ctx, st)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (h *Manager) retryMemoryPurges(ctx context.Context, st memorypurge.Store) {
	if err := memorypurge.Register(ctx, st, h.memoryPurgeInventory()); err != nil {
		return
	}
	l, err := memorypurge.Load(ctx, st)
	if err != nil {
		return
	}
	for _, intent := range l.Intents {
		if !intent.Pending() || ctx.Err() != nil {
			continue
		}
		t := intent.Tombstone
		if t.Selector.Artifact != nil && !intent.LocalSettled() {
			// The provenance service owns node file cleanup.
			continue
		}
		finish := func() {}
		if !intent.LocalSettled() {
			// The public deletion path already switched off this source,
			// but a restored snapshot can contain an older switch.
			if builtinNodeHandoff(t.Selector.Source) {
				finish, err = h.startIMessagePurgeRetry(ctx)
				if err != nil {
					continue
				}
			} else if h.connectors.Get(t.Selector.Source) != nil {
				finish, err = h.startConnectorCleanup(ctx, t.Selector.Source, !t.Selector.IncludeInbox)
				if err != nil {
					continue
				}
			}
		}
		h.purgeMu.Lock()
		// The HTTP call may have settled steps since this round's snapshot.
		current, err := memorypurge.Load(ctx, st)
		if err == nil {
			if i, ok := current.Intents[t.ID]; ok && i.Pending() {
				round, cancel := context.WithTimeout(ctx, kbForgetWait)
				if i.Tombstone.Selector.Artifact != nil {
					_, _ = memorypurge.ResumeEngines(round, st, i, h.resolvePurgeEngine)
				} else {
					_, _ = h.resumeConnectorPurge(round, st, i, false)
				}
				cancel()
			}
		}
		h.purgeMu.Unlock()
		finish()
	}
}
