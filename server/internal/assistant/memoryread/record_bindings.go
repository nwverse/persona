package memoryread

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/spacework"
	wire "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Track holds the registry fields used by the memory views.
type Track struct {
	Slug, Title string
	Archived    bool
}

// ExtensionSpaceIDs lists the main space and all registered tracks. The
// extension reader applies the calling extension's privacy policy afterward.
func ExtensionSpaceIDs(tracks []Track) []string {
	out := []string{""}
	for _, track := range tracks {
		if track.Slug != "" {
			out = append(out, track.Slug)
		}
	}
	return out
}

type RecordLedger interface {
	ListMemoryRecords(context.Context, proto.AssistantEntriesParams, string, string) (proto.AssistantEntriesResult, error)
	MarkMemoryRecordWrong(context.Context, string, string) error
}

type RecordEditor interface {
	EditMemory(context.Context, string, string, wire.MemoryEdit) (json.RawMessage, error)
	ForgetMemory(context.Context, string, string, string) error
}

type RecordKnowledge interface {
	Get(context.Context) (*kb.Engine, error)
	Dir() string
	Writable(context.Context) bool
}

// RecordBindings adapts the manager's existing stores and privacy lookups.
type RecordBindings struct {
	RecordLedger
	RecordEditor
	KB                  RecordKnowledge
	ReadTracks          func(context.Context) []Track
	CallMemory          func(context.Context, map[string]any, any) error
	Session             func(context.Context, string, string) (proto.Session, bool)
	ChangeProjectLesson func(*kb.Engine, string, string, string, bool) error
	CanonicalMachine    func(string) string
	NotedRefSpaces      func(context.Context, [][2]string) (map[[2]string]string, error)
	VisibleTaskIDs      func(context.Context, []string) []wireids.TodoID
}

func (h RecordBindings) Spaces(ctx context.Context) []wire.MemoryRecordRef {
	out := []wire.MemoryRecordRef{{ID: ""}}
	for _, track := range h.ReadTracks(ctx) {
		if track.Slug != "" && !track.Archived {
			out = append(out, wire.MemoryRecordRef{ID: wire.MemoryRecordRefID(track.Slug), Name: track.Title})
		}
	}
	return out
}

func (h RecordBindings) Memory(ctx context.Context, op map[string]any, out any) error {
	return h.CallMemory(ctx, op, out)
}
func (h RecordBindings) Knowledge(ctx context.Context) (*kb.Engine, error) { return h.KB.Get(ctx) }
func (h RecordBindings) KnowledgeDir() string                              { return h.KB.Dir() }
func (h RecordBindings) KnowledgeWritable(ctx context.Context) bool        { return h.KB.Writable(ctx) }

func (h RecordBindings) SourceConversationSpaces(ctx context.Context, refs [][2]string) (map[[2]string]string, error) {
	canonical := slices.Clone(refs)
	for i := range canonical {
		canonical[i][0] = h.CanonicalMachine(canonical[i][0])
	}
	notes, err := h.NotedRefSpaces(ctx, canonical)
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

func (h RecordBindings) ConversationInSpace(ctx context.Context, space, machine, id string) bool {
	row, ok := h.Session(ctx, machine, id)
	return ok && spacework.SpaceOf(row) == space
}

func (h RecordBindings) VisibleTodos(ctx context.Context, ids []string) []wireids.TodoID {
	return h.VisibleTaskIDs(ctx, ids)
}

func (h RecordBindings) ChangeLesson(e *kb.Engine, project, id, text string, forget bool) error {
	return h.ChangeProjectLesson(e, project, id, text, forget)
}
