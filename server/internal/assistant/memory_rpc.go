package assistant

import (
	"context"
	"errors"
	"slices"

	entriesapi "github.com/nwverse/persona/server/internal/assistant/entries"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/provenance"
	"github.com/nwverse/persona/server/internal/assistant/memoryread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The owner projection shares the existing node memory, ledger, and knowledge
// stores. The root only binds their narrow read and write interfaces.
func registerMemoryRecords(s *Service, memoryProvenance *provenance.Service) {
	memoryread.RegisterRecordRoutes(s.handle, recordViewHost{s, memoryProvenance, s.entries()})
}

type recordViewHost struct {
	s *Service
	*provenance.Service
	*entriesapi.Component
}

func (h recordViewHost) Spaces(ctx context.Context) []assistantwire.MemoryRecordRef {
	out := []assistantwire.MemoryRecordRef{{ID: ""}}
	for _, track := range h.s.tracks(ctx) {
		if track.Slug != "" && !track.Archived {
			out = append(out, assistantwire.MemoryRecordRef{ID: assistantwire.MemoryRecordRefID(track.Slug), Name: track.Title})
		}
	}
	return out
}

func (h recordViewHost) Memory(ctx context.Context, op map[string]any, out any) error {
	return h.s.memory(ctx, op, out)
}
func (h recordViewHost) Knowledge(ctx context.Context) (*kb.Engine, error) {
	return h.s.knowledge.Get(ctx)
}
func (h recordViewHost) KnowledgeDir() string { return h.s.knowledge.Dir() }
func (h recordViewHost) KnowledgeWritable(ctx context.Context) bool {
	return h.s.knowledge.Writable(ctx)
}
func (h recordViewHost) SourceConversationSpaces(ctx context.Context, refs [][2]string) (map[[2]string]string, error) {
	canonical := slices.Clone(refs)
	for i := range canonical {
		canonical[i][0] = h.s.canonical(canonical[i][0])
	}
	notes, err := h.s.notedRefSpaces(ctx, canonical)
	if err != nil {
		return nil, err
	}
	spaces := make(map[[2]string]string, len(notes))
	for i, ref := range refs {
		if space, ok := notes[canonical[i]]; ok {
			spaces[ref] = space
		}
	}
	return spaces, nil
}
func (h recordViewHost) ConversationInSpace(ctx context.Context, space, machine, id string) bool {
	row, ok := h.s.session(ctx, machine, id)
	return ok && spaceOf(row) == space
}
func (h recordViewHost) VisibleTodos(ctx context.Context, ids []string) []wireids.TodoID {
	if h.s.ensureTodosLoaded(ctx) != nil {
		return nil
	}
	verdicts := h.s.todoVerdictsFor(ctx, ids, nil, nil, workerOutcomeBlocked)
	var visible []wireids.TodoID
	for _, id := range ids {
		if verdict, ok := verdicts[id]; id != "" && ok && verdict == todoShown {
			visible = append(visible, wireids.TodoID(id))
		}
	}
	return visible
}
func (h recordViewHost) ChangeLesson(e *kb.Engine, project, id, text string, forget bool) error {
	return knowledge.ChangeProjectLesson(e, project, id, text, forget)
}

// memoryRead is what an extension granted assistant.memory.read reads of the assistant's memory (#7891,
// internal/assistant/memoryread). It holds no state, so the root makes one on each use. The spaces an extension may
// be shown, the memory call on the assistant's computer and the codes of its failures stay here, behind its Host.
func (s *Service) memoryRead() *memoryread.Component { return memoryread.New(&memoryReadHost{s}) }

// extensionMemory answers assistant.memory (conversations_rpc.go).
func (s *Service) extensionMemory(ctx context.Context, p assistantwire.AssistantMemoryParams) (assistantwire.AssistantMemoryResult, error) {
	return s.memoryRead().ExtensionMemory(ctx, p)
}

// memoryReadHost is the memory read's Host: the Service it forwards to, held in a field so that the compiler writes
// the adapter no wrapper for each of the Service's methods.
type memoryReadHost struct{ s *Service }

func (h *memoryReadHost) MemorySpaces(ctx context.Context) []string { return h.s.memorySpaces(ctx) }
func (h *memoryReadHost) ExtensionHides(ctx context.Context, space string) bool {
	return h.s.extensionHides(ctx, space)
}
func (h *memoryReadHost) Memory(ctx context.Context, op map[string]any, out any) error {
	return h.s.memory(ctx, op, out)
}
func (h *memoryReadHost) CallError(err error) error       { return memoryCallError(err) }
func (h *memoryReadHost) Logf(format string, args ...any) { h.s.logf(format, args...) }

// memorySpaces are the tracks whose memory an extension may be shown, the main track first.
func (s *Service) memorySpaces(ctx context.Context) []string {
	out := []string{""}
	for _, e := range s.tracks(ctx) {
		if e.Slug != "" {
			out = append(out, e.Slug)
		}
	}
	return out
}

// memoryCallError codes what reaching the assistant's memory failed on as the conversations' calls code it: no
// assistant computer, or one not connected, is machine_offline.
func memoryCallError(err error) error {
	switch {
	case errors.Is(err, errNoAssistantMachine):
		return &rpc.Error{Code: assistantwire.CodeMachineOffline, Message: "the assistant's computer is not set up"}
	case errors.Is(err, errMemoryMachineOffline):
		return &rpc.Error{Code: assistantwire.CodeMachineOffline, Message: "the assistant's computer is not connected"}
	}
	return conversationsCallError(err)
}

// errMemoryMachineOffline: the assistant's computer has not reported its home yet, so its memory cannot be found.
var errMemoryMachineOffline = errors.New("assistant machine is offline")
