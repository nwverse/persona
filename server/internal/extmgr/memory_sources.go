package extmgr

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extmgr/memoryengine"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// OnMemorySourcesChanged registers a non-blocking callback invoked whenever a running memory extension reports a
// live data mutation via the "memory.changed" event so downstream caches can refresh immediately without waiting
// for the periodic polling interval.
func (h *Manager) OnMemorySourcesChanged(fn func(context.Context)) {
	if fn == nil {
		h.memorySourcesChangedCb.Store(nil)
		return
	}
	h.memorySourcesChangedCb.Store(&fn)
}

func (h *Manager) notifyMemorySourcesChanged(ctx context.Context) {
	if h == nil {
		return
	}
	if cb := h.memorySourcesChangedCb.Load(); cb != nil && *cb != nil {
		(*cb)(ctx)
	}
}

// memoryConnector says whether connector c is an extension's that declares memory_sources: the extension that runs it
// when one does (ownerOf), so a connector id another extension also names decides nothing; else (none runs it now)
// any extension that declares it and contributes c's id, the stricter reading.
func (ps *extensions) memoryConnector(c connector.Connector) bool {
	if ps == nil || ps.reg == nil || c == nil {
		return false
	}
	if hp := ps.ownerOf(c); hp != nil {
		return extension.DeclaresMemorySources(ps.reg.Get(hp.id))
	}
	return memoryConnectorIn(ps.reg.List(), c.ID())
}

// memoryConnectorIn says whether one of list that declares memory_sources contributes connector id (as installed, on
// or off).
func memoryConnectorIn(list []*extension.Extension, id string) bool {
	for _, p := range list {
		if !extension.DeclaresMemorySources(p) {
			continue
		}
		m := p.Full
		if m == nil {
			m = p.Manifest
		}
		if slices.ContainsFunc(m.Connectors(), func(c extension.ConnectorItem) bool { return c.ID == id }) {
			return true
		}
	}
	return false
}

// memoryWithheld says whether name is a read tool of a connector that an extension declaring memory_sources
// contributes: the assistant's conversations are not offered it, nor may they call it, as what it reads would reach
// them around the hub's filter (decisions_query recalls the entries instead). Its writes, and what coding Agents get
// of it (agent_tools), stay as they were.
func (h *Manager) memoryWithheld(name string) bool {
	if h.connectors == nil || h.extensions == nil || !h.connectors.ReadOnly(name) {
		return false
	}
	return h.extensions.memoryConnector(h.connectors.Owner(name))
}

// withoutMemoryReads is tools without the ones memoryWithheld withholds.
func (h *Manager) withoutMemoryReads(tools []proto.Tool) []proto.Tool {
	return slices.DeleteFunc(tools, func(t proto.Tool) bool { return h.memoryWithheld(t.Name) })
}

// memoryWithheldResult is the answer to a call of a withheld tool.
func memoryWithheldResult(name string) proto.ToolResult {
	return proto.TextResult(name+" is not offered in the assistant's conversations: Persona reads this extension's memory itself "+
		"and puts what each conversation may use in its context; decisions_query recalls more.", true)
}

func (h *Manager) MemorySourcesGeneration() uint64 {
	return h.activeMemoryService().MemorySourcesGeneration()
}

func (h *Manager) MemorySourceReads(ctx context.Context, b MemoryReadBounds) []MemorySourceRead {
	return h.activeMemoryService().MemorySourceReads(ctx, b)
}

func (h *Manager) MemorySceneReads(ctx context.Context, b MemoryReadBounds, scene wire.MemoryEntriesParams) []MemorySourceRead {
	return h.activeMemoryService().MemorySceneReads(ctx, b, scene)
}

func (h *Manager) PrimaryMemorySceneReads(ctx context.Context, b MemoryReadBounds, scene wire.MemoryEntriesParams, includeAssistantOnly bool) []MemorySourceRead {
	return h.activeMemoryService().PrimaryMemorySceneReads(ctx, b, scene, includeAssistantOnly)
}

func (h *Manager) MemoryRecall(ctx context.Context, provider string, params wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
	return h.memoryService().MemoryRecall(ctx, provider, params)
}

func (h *Manager) MemoryRecallWithProvider(ctx context.Context, provider string, params wire.MemoryRecallParams) (wire.MemoryRecallResult, string, error) {
	return h.memoryService().MemoryRecallWithProvider(ctx, provider, params)
}

func (h *Manager) MemoryTensionBrief(ctx context.Context, provider string, params wire.MemoryTensionBriefParams) (wire.MemoryTensionBriefResult, error) {
	return h.memoryService().MemoryTensionBrief(ctx, provider, params)
}

func (h *Manager) MemoryLedgerFeedback(ctx context.Context, provider string, params wire.MemoryLedgerFeedbackParams) (wire.MemoryLedgerFeedbackResult, error) {
	return h.memoryService().MemoryLedgerFeedback(ctx, provider, params)
}

func (h *Manager) MemorySceneConfigured() bool {
	return h.activeMemoryService().MemorySceneConfigured()
}

func (h *Manager) LocalPrimaryMemory() bool {
	return h.activeMemoryService().LocalPrimaryMemory()
}

func (h *Manager) PrimaryMemoryConfigured() bool {
	return h.activeMemoryService().PrimaryMemoryConfigured()
}

// MemoryRetainConfigured is checked when the archive's lanes are built.
// Configuration is loaded before either manager starts its worker loops.
func (h *Manager) MemoryRetainConfigured() bool {
	if h == nil {
		return false
	}
	if h.startedNow() && h.extensions != nil {
		return h.MemoryRetainConsumer() != ""
	}
	return h.cfg != nil && h.cfg.ExtensionMemoryEngines.ArchiveWriter() != nil
}

func (h *Manager) WorkerMemoryWritable() bool {
	return h.activeMemoryService().WorkerMemoryWritable()
}

func (h *Manager) MemoryRetainConsumer() kbwire.EventConsumer {
	return h.activeMemoryService().MemoryRetainConsumer()
}

func (h *Manager) MemoryRetainAllowed(ctx context.Context, consumer kbwire.EventConsumer, categories []string) (bool, error) {
	return h.activeMemoryService().MemoryRetainAllowed(ctx, consumer, categories)
}

func (h *Manager) PollMemoryRetain(ctx context.Context, consumer kbwire.EventConsumer, r kbwire.RetainSubmitted) (string, error) {
	return h.activeMemoryService().PollMemoryRetain(ctx, consumer, r)
}

func (h *Manager) RetainMemorySource(ctx context.Context, consumer kbwire.EventConsumer, event kbwire.DurableEvent, material kbwire.RetainMaterial, reserve func() (func(), error)) error {
	return h.activeMemoryService().RetainMemorySource(ctx, consumer, event, material, reserve)
}

type MemoryReadBounds = memoryengine.MemoryReadBounds
type MemorySourceRead = memoryengine.MemorySourceRead
type memoryEngineConfig = memoryengine.Config
type memoryInstallation = memoryengine.Installation

func DefaultMemoryReadBounds() MemoryReadBounds { return memoryengine.DefaultMemoryReadBounds() }

func (hp *hubExtension) MemoryProcess() *host.Proc { return hp.proc }

func (hp *hubExtension) MemoryEpoch() *uint64 { return hp.settingsEpoch }

func (hp *hubExtension) MemoryState() *memoryengine.RuntimeState { return &hp.memoryState }

func (ps *extensions) memoryService() *memoryengine.Service {
	if ps == nil {
		return nil
	}
	s := &memoryengine.Service{Tracker: &ps.memory, Registry: ps.reg, Logf: ps.logf, RuntimeAt: func(id string) memoryengine.Runtime {
		if hp := ps.runtimeAt(id); hp != nil {
			return hp
		}
		return nil
	}}
	if ps.h != nil {
		s.Notify = func() { ps.h.notifyMemorySourcesChanged(ps.runtimeContext(nil)) }
	}
	return s
}

// Wait for the manager startup signal before observing the installed extensions.
// An active manager without extension support has a complete, empty set of reads.
func (h *Manager) activeMemoryService() *memoryengine.Service {
	if h == nil || !h.startedNow() {
		return nil
	}
	if h.extensions == nil {
		return &memoryengine.Service{}
	}
	return h.memoryService()
}

func (h *Manager) memoryService() *memoryengine.Service {
	if h == nil {
		return nil
	}
	s := h.extensions.memoryService()
	if s != nil {
		s.Store = h.store
		s.IsMember = h.isMember
	}
	return s
}

func (ps *extensions) memorySourcesConfigChanged(c extension.Change) {
	ps.memoryService().ConfigChanged(c)
}

func (ps *extensions) memoryChanged(hp *hubExtension, p *extension.Extension, params json.RawMessage) {
	if hp != nil {
		ps.memoryService().Changed(hp, p, params)
	}
}

func (ps *extensions) memorySourceUp(hp *hubExtension, p *extension.Extension) {
	if ps != nil && hp != nil && p != nil && sameExtensionRevision(ps.reg.SnapshotExact(p.Record.ID), p) {
		ps.memoryService().SourceUp(hp, p)
	}
}

var (
	ErrMemoryProviderAmbiguous = memoryengine.ErrMemoryProviderAmbiguous
	ErrMemoryProviderMissing   = memoryengine.ErrMemoryProviderMissing
	ErrMemoryMethodUndeclared  = memoryengine.ErrMemoryMethodUndeclared
	ErrMemoryMethodUnknown     = memoryengine.ErrMemoryMethodUnknown
	ErrMemoryResponseTooLarge  = memoryengine.ErrMemoryResponseTooLarge
	ErrMemoryResponseInvalid   = memoryengine.ErrMemoryResponseInvalid
	ErrMemoryRequestInvalid    = memoryengine.ErrMemoryRequestInvalid
)
