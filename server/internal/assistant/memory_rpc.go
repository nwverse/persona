package assistant

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/memoryread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (s *Service) memoryRecordRoutes() {
	memoryread.RegisterRecordRoutes(s.handle, memoryread.RecordBindings{
		RecordLedger: s.entries(), RecordEditor: s.backgroundComponents.memoryProvenance, KB: s.knowledge,
		ReadTracks:          s.memoryTracks,
		CallMemory:          s.memory,
		Session:             s.session,
		ChangeProjectLesson: knowledge.ChangeProjectLesson,
		CanonicalMachine:    s.canonical,
		NotedRefSpaces:      s.notedRefSpaces,
		VisibleTaskIDs:      s.visibleMemoryTaskIDs,
	})
}

func (s *Service) memoryTracks(ctx context.Context) []memoryread.Track {
	tracks := s.tracks(ctx)
	out := make([]memoryread.Track, 0, len(tracks))
	for _, t := range tracks {
		out = append(out, memoryread.Track{Slug: t.Slug, Title: t.Title, Archived: t.Archived})
	}
	return out
}

func (s *Service) visibleMemoryTaskIDs(ctx context.Context, ids []string) []wireids.TodoID {
	if s.ensureTodosLoaded(ctx) != nil {
		return nil
	}
	verdicts := s.todoVerdictsFor(ctx, ids, nil, nil, workerOutcomeBlocked)
	var visible []wireids.TodoID
	for _, id := range ids {
		if verdict, ok := verdicts[id]; id != "" && ok && verdict == todoShown {
			visible = append(visible, wireids.TodoID(id))
		}
	}
	return visible
}

func (s *Service) extensionMemory(ctx context.Context, p assistantwire.AssistantMemoryParams) (assistantwire.AssistantMemoryResult, error) {
	return memoryread.NewExtensionReader(s.memorySpaces, s.extensionHides, s.memory, memoryCallError, s.logf).ExtensionMemory(ctx, p)
}

func (s *Service) memorySpaces(ctx context.Context) []string {
	return memoryread.ExtensionSpaceIDs(s.memoryTracks(ctx))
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

// errMemoryMachineOffline means the assistant's computer has not reported its home yet.
var errMemoryMachineOffline = errors.New("assistant machine is offline")
