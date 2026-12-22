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
	slug, title string
	archived    bool
}

func NewTrack(slug, title string, archived bool) Track {
	return Track{slug: slug, title: title, archived: archived}
}

// ExtensionSpaceIDs lists the main space and all registered tracks. The
// extension reader applies the calling extension's privacy policy afterward.
func ExtensionSpaceIDs(tracks []Track) []string {
	out := []string{""}
	for _, track := range tracks {
		if track.slug != "" {
			out = append(out, track.slug)
		}
	}
	return out
}

type recordLedger interface {
	ListMemoryRecords(context.Context, proto.AssistantEntriesParams, string, string) (proto.AssistantEntriesResult, error)
	MarkMemoryRecordWrong(context.Context, string, string) error
}

type recordEditor interface {
	EditMemory(context.Context, string, string, wire.MemoryEdit) (json.RawMessage, error)
	ForgetMemory(context.Context, string, string, string) error
}

type recordKnowledge interface {
	Get(context.Context) (*kb.Engine, error)
	Dir() string
	Writable(context.Context) bool
}

type recordBindings struct {
	recordLedger
	recordEditor
	kb                  recordKnowledge
	readTracks          func(context.Context) []Track
	callMemory          func(context.Context, map[string]any, any) error
	session             func(context.Context, string, string) (proto.Session, bool)
	changeProjectLesson func(*kb.Engine, string, string, string, bool) error
	canonicalMachine    func(string) string
	notedRefSpaces      func(context.Context, [][2]string) (map[[2]string]string, error)
	visibleTaskIDs      func(context.Context, []string) []wireids.TodoID
}

// NewRecordHost binds the manager's stores and privacy lookups to the projection.
func NewRecordHost(ledger recordLedger, editor recordEditor, knowledge recordKnowledge,
	tracks func(context.Context) []Track, memory func(context.Context, map[string]any, any) error,
	session func(context.Context, string, string) (proto.Session, bool),
	changeLesson func(*kb.Engine, string, string, string, bool) error, canonicalMachine func(string) string,
	notedRefSpaces func(context.Context, [][2]string) (map[[2]string]string, error),
	visibleTaskIDs func(context.Context, []string) []wireids.TodoID) RecordsHost {
	return recordBindings{
		recordLedger:        ledger,
		recordEditor:        editor,
		kb:                  knowledge,
		readTracks:          tracks,
		callMemory:          memory,
		session:             session,
		changeProjectLesson: changeLesson,
		canonicalMachine:    canonicalMachine,
		notedRefSpaces:      notedRefSpaces,
		visibleTaskIDs:      visibleTaskIDs,
	}
}

func (h recordBindings) Spaces(ctx context.Context) []wire.MemoryRecordRef {
	out := []wire.MemoryRecordRef{{ID: ""}}
	for _, track := range h.readTracks(ctx) {
		if track.slug != "" && !track.archived {
			out = append(out, wire.MemoryRecordRef{ID: wire.MemoryRecordRefID(track.slug), Name: track.title})
		}
	}
	return out
}

func (h recordBindings) Memory(ctx context.Context, op map[string]any, out any) error {
	return h.callMemory(ctx, op, out)
}
func (h recordBindings) Knowledge(ctx context.Context) (*kb.Engine, error) { return h.kb.Get(ctx) }
func (h recordBindings) KnowledgeDir() string                              { return h.kb.Dir() }
func (h recordBindings) KnowledgeWritable(ctx context.Context) bool        { return h.kb.Writable(ctx) }

func (h recordBindings) SourceConversationSpaces(ctx context.Context, refs [][2]string) (map[[2]string]string, error) {
	canonical := slices.Clone(refs)
	for i := range canonical {
		canonical[i][0] = h.canonicalMachine(canonical[i][0])
	}
	notes, err := h.notedRefSpaces(ctx, canonical)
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

func (h recordBindings) ConversationInSpace(ctx context.Context, space, machine, id string) bool {
	row, ok := h.session(ctx, machine, id)
	return ok && spacework.SpaceOf(row) == space
}

func (h recordBindings) VisibleTodos(ctx context.Context, ids []string) []wireids.TodoID {
	return h.visibleTaskIDs(ctx, ids)
}

func (h recordBindings) ChangeLesson(e *kb.Engine, project, id, text string, forget bool) error {
	return h.changeProjectLesson(e, project, id, text, forget)
}
