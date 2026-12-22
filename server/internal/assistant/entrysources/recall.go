package entrysources

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// RecallScene is the closed set of Manager-side recall entry points. The zero
// value is invalid and is rejected when a request is built.
type RecallScene struct{ value uint8 }

const (
	recallSceneMain uint8 = iota + 1
	recallSceneLeader
	recallSceneTask
	recallSceneWorker
	recallSceneInbox
)

func RecallSceneMain() RecallScene   { return RecallScene{value: recallSceneMain} }
func RecallSceneLeader() RecallScene { return RecallScene{value: recallSceneLeader} }
func RecallSceneTask() RecallScene   { return RecallScene{value: recallSceneTask} }
func RecallSceneWorker() RecallScene { return RecallScene{value: recallSceneWorker} }
func RecallSceneInbox() RecallScene  { return RecallScene{value: recallSceneInbox} }

func (s RecallScene) valid() bool { return s.value >= recallSceneMain && s.value <= recallSceneInbox }

// Name returns the stable internal trace name for a known scene.
func (s RecallScene) Name() string {
	switch s.value {
	case recallSceneMain:
		return "main"
	case recallSceneLeader:
		return "leader"
	case recallSceneTask:
		return "task"
	case recallSceneWorker:
		return "worker"
	case recallSceneInbox:
		return "inbox"
	default:
		return ""
	}
}

func SceneFor(role int, memoryRole string, task bool) RecallScene {
	switch {
	case role == memoryapp.RoleInbox:
		return RecallSceneInbox()
	case role == memoryapp.RoleHandOff || role == memoryapp.RoleHandOffRules:
		return RecallSceneWorker()
	case role != memoryapp.RoleStanding && role != memoryapp.RoleRecall:
		return RecallScene{}
	case task:
		return RecallSceneTask()
	case memoryRole == "leader":
		return RecallSceneLeader()
	case memoryRole == "worker":
		return RecallSceneWorker()
	case memoryRole == "" || memoryRole == "main":
		return RecallSceneMain()
	default:
		return RecallScene{}
	}
}

func ParseRecallScene(raw string) (out outcome.Of[RecallScene, RecallFailure]) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "main", "assistant_standing", "assistant_recall":
		return out.Ok(RecallSceneMain())
	case "leader", "leader_context", "supervision":
		return out.Ok(RecallSceneLeader())
	case "task":
		return out.Ok(RecallSceneTask())
	case "worker", "worker_handoff", "worker_recall":
		return out.Ok(RecallSceneWorker())
	case "inbox", "inbox_helper":
		return out.Ok(RecallSceneInbox())
	default:
		return out.Err(invalidRecall("scene"))
	}
}

// RecallMode is the closed set of rollout modes for the internal port. The
// zero value is invalid and is never used as a configured mode.
type RecallMode struct{ value uint8 }

const (
	recallLegacy uint8 = iota + 1
	recallShadow
	recallUnified
)

func RecallLegacy() RecallMode  { return RecallMode{value: recallLegacy} }
func RecallShadow() RecallMode  { return RecallMode{value: recallShadow} }
func RecallUnified() RecallMode { return RecallMode{value: recallUnified} }

func (m RecallMode) valid() bool { return m.value >= recallLegacy && m.value <= recallUnified }

// Name returns the stable internal trace name for a known mode.
func (m RecallMode) Name() string {
	switch m.value {
	case recallLegacy:
		return "legacy"
	case recallShadow:
		return "shadow"
	case recallUnified:
		return "unified"
	default:
		return ""
	}
}

const (
	EnvRecallPort = "PERSONA_MEMORY_RECALL_PORT"
	EnvRecallMode = "PERSONA_MEMORY_RECALL_MODE"
)

func ParseRecallMode(raw string) RecallMode {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "shadow", "compare":
		return RecallShadow()
	case "on", "1", "true", "yes", "unified":
		return RecallUnified()
	default:
		return RecallLegacy()
	}
}

func RecallModeFromEnvironment(getenv func(string) string) RecallMode {
	if getenv == nil {
		return RecallLegacy()
	}
	raw := strings.TrimSpace(getenv(EnvRecallPort))
	if raw == "" {
		raw = getenv(EnvRecallMode)
	}
	return ParseRecallMode(raw)
}

type RecallTrace struct {
	scene         RecallScene
	mode          RecallMode
	legacyIDs     []string
	unifiedIDs    []string
	legacyBytes   int
	unifiedBytes  int
	providerError bool
	changed       bool
}

func newRecallTrace(scene RecallScene, legacy *RecallResult, unified RecallResult, providerError bool) RecallTrace {
	trace := RecallTrace{scene: scene, mode: RecallUnified(), unifiedIDs: memoryapp.EntryIDs(unified.entries), unifiedBytes: unified.bytes, providerError: providerError}
	if legacy != nil {
		trace.mode = RecallShadow()
		trace.legacyIDs, trace.legacyBytes = memoryapp.EntryIDs(legacy.entries), legacy.bytes
		trace.changed = !slices.Equal(legacy.sensitive, unified.sensitive) || !slices.EqualFunc(legacy.entries, unified.entries, func(a, b proto.AssistantEntry) bool {
			return a.ID == b.ID && a.Text == b.Text
		}) || !slices.Equal(legacy.notes.full, unified.notes.full) || !slices.Equal(legacy.notes.index, unified.notes.index) || legacy.notes.omitted != unified.notes.omitted
	}
	return trace
}

func (t RecallTrace) Scene() RecallScene   { return t.scene }
func (t RecallTrace) Mode() RecallMode     { return t.mode }
func (t RecallTrace) LegacyIDs() []string  { return slices.Clone(t.legacyIDs) }
func (t RecallTrace) UnifiedIDs() []string { return slices.Clone(t.unifiedIDs) }
func (t RecallTrace) LegacyBytes() int     { return t.legacyBytes }
func (t RecallTrace) UnifiedBytes() int    { return t.unifiedBytes }
func (t RecallTrace) ProviderError() bool  { return t.providerError }
func (t RecallTrace) Changed() bool        { return t.changed }

type RecallResult struct {
	entries     []proto.AssistantEntry
	sensitive   []string
	bytes       int
	notes       RecallAgentNotes
	trace       RecallTrace
	providerErr error
}

func NewRecallResult(entries []proto.AssistantEntry, sensitive []string) RecallResult {
	return RecallResult{entries: slices.Clone(entries), sensitive: slices.Clone(sensitive), bytes: memoryapp.EntryBytes(entries)}
}

func (r RecallResult) WithAgentNotes(notes RecallAgentNotes) RecallResult {
	r.notes = NewRecallAgentNotes(notes.full, notes.index, notes.omitted)
	return r
}

func (r RecallResult) Entries() []proto.AssistantEntry { return slices.Clone(r.entries) }
func (r RecallResult) SensitiveIDs() []string          { return slices.Clone(r.sensitive) }
func (r RecallResult) Bytes() int                      { return r.bytes }
func (r RecallResult) AgentNotes() RecallAgentNotes    { return r.notes }
func (r RecallResult) Trace() RecallTrace              { return r.trace }
func (r RecallResult) ProviderError() error            { return r.providerErr }

// RecallAgentNotes is the read-only projection of published agent-notes rules
// selected for one worker scene. The full bodies and the index share the
// AgentNotesDispatchBytes budget, and paths are stable handles for kb_agent_read.
type RecallAgentNotes struct {
	full    []prompts.AgentNote
	index   []prompts.AgentNote
	omitted int
}

func NewRecallAgentNotes(full, index []prompts.AgentNote, omitted int) RecallAgentNotes {
	return RecallAgentNotes{full: cloneAgentNotes(full), index: cloneAgentNotes(index), omitted: max(omitted, 0)}
}

func (n RecallAgentNotes) Full() []prompts.AgentNote  { return cloneAgentNotes(n.full) }
func (n RecallAgentNotes) Index() []prompts.AgentNote { return cloneAgentNotes(n.index) }
func (n RecallAgentNotes) Omitted() int               { return n.omitted }
func (n RecallAgentNotes) Empty() bool                { return len(n.full) == 0 && len(n.index) == 0 }

func (n RecallAgentNotes) Append(prompt, lang string) string {
	if n.Empty() {
		return prompt
	}
	return agentprompt.AppendSection(prompt, prompts.RenderAgentNotesDispatch(prompts.AgentNotesDispatch{
		Lang: lang, Full: n.full, Index: n.index, Omitted: n.omitted,
	}))
}

func cloneAgentNotes(in []prompts.AgentNote) []prompts.AgentNote {
	if len(in) == 0 {
		return nil
	}
	out := make([]prompts.AgentNote, len(in))
	copy(out, in)
	return out
}

type RecallSources struct {
	ledger              []proto.AssistantEntry
	extension           []memoryapp.Entry
	extensionTagged     bool
	extensionBytes      int
	extensionNames      []string
	extensionGeneration *uint64
	agentNotes          RecallAgentNotes
}

func NewRecallSources(ledger []proto.AssistantEntry, extension []memoryapp.Entry, tagged bool, standingBytes int, names []string) RecallSources {
	return RecallSources{ledger: slices.Clone(ledger), extension: slices.Clone(extension), extensionTagged: tagged, extensionBytes: max(standingBytes, 0), extensionNames: slices.Clone(names)}
}

func (s RecallSources) WithExtensionGeneration(generation uint64) RecallSources {
	s.extensionGeneration = &generation
	return s
}

func (s RecallSources) Ledger() []proto.AssistantEntry { return slices.Clone(s.ledger) }
func (s RecallSources) Extension() []memoryapp.Entry   { return slices.Clone(s.extension) }
func (s RecallSources) ExtensionTagged() bool          { return s.extensionTagged }
func (s RecallSources) ExtensionBytes() int            { return s.extensionBytes }
func (s RecallSources) ExtensionNames() []string       { return slices.Clone(s.extensionNames) }
func (s RecallSources) AgentNotes() RecallAgentNotes {
	return NewRecallAgentNotes(s.agentNotes.full, s.agentNotes.index, s.agentNotes.omitted)
}
func (s RecallSources) WithAgentNotes(n RecallAgentNotes) RecallSources {
	s.agentNotes = NewRecallAgentNotes(n.full, n.index, n.omitted)
	return s
}

type RecallRequest struct {
	scene      RecallScene
	assembly   memoryapp.Assembly
	params     proto.AssistantEntriesParams
	personal   bool
	sources    RecallSources
	hasSources bool
	shadow     *RecallResult
}

func NewRecallRequest(scene RecallScene, assembly memoryapp.Assembly, params proto.AssistantEntriesParams, personal bool) (out outcome.Of[RecallRequest, RecallFailure]) {
	if !scene.valid() {
		return out.Err(invalidRecall("scene"))
	}
	return out.Ok(RecallRequest{scene: scene, assembly: assembly, params: params, personal: personal})
}

func (r RecallRequest) WithSources(s RecallSources) RecallRequest {
	r.sources, r.hasSources = s, true
	return r
}
func (r RecallRequest) WithShadowResult(legacy RecallResult) RecallRequest {
	r.shadow = &legacy
	return r
}
func (r RecallRequest) Scene() RecallScene                         { return r.scene }
func (r RecallRequest) Assembly() memoryapp.Assembly               { return r.assembly }
func (r RecallRequest) LedgerParams() proto.AssistantEntriesParams { return r.params }
func (r RecallRequest) Personal() bool                             { return r.personal }
func (r RecallRequest) Sources() (RecallSources, bool)             { return r.sources, r.hasSources }

type RecallSelector func(context.Context, RecallRequest, RecallSources) RecallResult

// RecallPort is the Manager-side recall boundary used by Assistant callers.
type RecallPort interface {
	Recall(context.Context, RecallRequest) outcome.Of[RecallResult, RecallFailure]
}

type recallPort struct {
	ledger                     func(context.Context, proto.AssistantEntriesParams, bool) ([]proto.AssistantEntry, error)
	ext                        func(context.Context, RecallRequest) (RecallSources, error)
	currentExtensionGeneration func() uint64
	selectFn                   RecallSelector
	logf                       func(string, ...any)
}

func NewRecallPort(ledger func(context.Context, proto.AssistantEntriesParams, bool) ([]proto.AssistantEntry, error), ext func(context.Context, RecallRequest) (RecallSources, error), currentGeneration func() uint64, selectFn RecallSelector, logf func(string, ...any)) RecallPort {
	return recallPort{ledger: ledger, ext: ext, currentExtensionGeneration: currentGeneration, selectFn: selectFn, logf: logf}
}

func (p recallPort) Recall(ctx context.Context, req RecallRequest) (out outcome.Of[RecallResult, RecallFailure]) {
	if !req.Scene().valid() {
		return out.Err(invalidRecall("scene"))
	}
	if p.selectFn == nil {
		return out.Err(unavailableRecall())
	}
	sources, hasSources := req.Sources()
	var providerErr error
	if !hasSources {
		if p.ledger != nil {
			ledger, err := p.ledger(ctx, req.LedgerParams(), req.Personal())
			providerErr = errors.Join(providerErr, err)
			sources = NewRecallSources(ledger, nil, false, 0, nil)
		}
		if p.ext != nil {
			ext, err := p.ext(ctx, req)
			providerErr = errors.Join(providerErr, err)
			if err == nil {
				sources.extension = ext.extension
				sources.extensionTagged = ext.extensionTagged
				sources.extensionBytes = ext.extensionBytes
				sources.extensionNames = ext.extensionNames
				sources.extensionGeneration = ext.extensionGeneration
				sources.agentNotes = ext.agentNotes
			}
		}
	}
	if sources.extensionGeneration != nil && (p.currentExtensionGeneration == nil ||
		*sources.extensionGeneration != p.currentExtensionGeneration()) {
		sources = RecallSources{ledger: sources.ledger, agentNotes: sources.agentNotes}
	}
	unified := p.selectFn(ctx, req, sources)
	if unified.notes.Empty() && !sources.agentNotes.Empty() {
		unified = unified.WithAgentNotes(sources.agentNotes)
	}
	var legacy *RecallResult
	if req.shadow != nil {
		shadow := req.shadow.WithAgentNotes(unified.notes)
		legacy = &shadow
	}
	trace := newRecallTrace(req.Scene(), legacy, unified, providerErr != nil)
	if req.shadow != nil {
		if p.logf != nil {
			p.logf("memory recall shadow scene=%s changed=%t legacy_count=%d unified_count=%d legacy_bytes=%d unified_bytes=%d provider_error=%t", req.Scene().Name(), trace.Changed(), len(req.shadow.entries), len(unified.entries), trace.legacyBytes, trace.unifiedBytes, providerErr != nil)
		}
		legacy.trace = trace
		return out.Ok(*legacy)
	}
	unified.trace, unified.providerErr = trace, providerErr
	return out.Ok(unified)
}

// Assemble validates a Manager assembly, invokes the internal port and keeps
// provider errors alongside the selected result for legacy callers.
func Assemble(ctx context.Context, port RecallPort, scene RecallScene, assembly memoryapp.Assembly, params proto.AssistantEntriesParams, personal bool, sources *RecallSources, shadow *RecallResult) (RecallResult, error) {
	request, failure := outcome.Unpack(NewRecallRequest(scene, assembly, params, personal))
	if failure != nil {
		return RecallResult{}, errors.New("memory recall request rejected")
	}
	if sources != nil {
		request = request.WithSources(*sources)
	}
	if shadow != nil {
		request = request.WithShadowResult(*shadow)
	}
	result, failure := outcome.Unpack(port.Recall(ctx, request))
	if failure != nil {
		return RecallResult{}, errors.New("memory recall failed")
	}
	return result, result.ProviderError()
}
