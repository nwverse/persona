package assistant

import (
	"cmp"
	"context"
	"slices"
	"time"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/wireids"
)

// workspaceDirectionNotes builds the workspace projection's notes revision.
// A nil revision time must leave NotesAt nil; a non-nil time always projects
// the revision (including the zero time).
func workspaceDirectionNotes(notes string, at *time.Time) modapi.WorkspaceDirectionNotes {
	out := modapi.WorkspaceDirectionNotes{Notes: notes}
	if at != nil {
		out.NotesAt = &modapi.WorkspaceNotesRevision{Time: *at}
	}
	return out
}

func (p workspaceConfigPort) Directions(ctx context.Context) ([]modapi.WorkspaceDirection, error) {
	out, _, err := p.identified(ctx)
	return out, err
}

func (p workspaceConfigPort) identified(ctx context.Context) ([]modapi.WorkspaceDirection, supervisionstore.Identities, error) {
	return supervisionstore.Identify(ctx, p.s.supervisors(ctx), p.s.directionList, func(v leaderView) string { return v.ID }, workspaceDirection)
}

func (p workspaceConfigPort) Direction(ctx context.Context, id modapi.WorkspaceDirectionID) (modapi.WorkspaceDirection, error) {
	list, ids, err := p.identified(ctx)
	key := ids.Key(string(id))
	if i := slices.IndexFunc(list, func(d modapi.WorkspaceDirection) bool { return key != "" && d.Key == key }); i >= 0 {
		return list[i], nil
	}
	return modapi.WorkspaceDirection{}, cmp.Or(err, directionowner.ErrNoDirection)
}

func (p workspaceConfigPort) CreateDirection(ctx context.Context, in modapi.WorkspaceDirectionCreate) (modapi.WorkspaceDirection, error) {
	view, err := p.s.createOutsideDirection(ctx, directionCreateInput{
		Name: in.Name, Project: in.Project, MachineID: string(in.MachineID), SessionID: string(in.SessionID),
	})
	if err != nil {
		return modapi.WorkspaceDirection{}, err
	}
	return workspaceDirection(*view, supervisionstore.Begun(view.ID)), nil
}

func (p workspaceConfigPort) RenameDirection(ctx context.Context, id modapi.WorkspaceDirectionID, name string) (string, error) {
	return directionowner.CleanName(name), p.s.setDirectionName(ctx, string(id), name, directionowner.ByUser)
}

func (p workspaceConfigPort) EditDirectionNotes(ctx context.Context, id modapi.WorkspaceDirectionID, edit modapi.WorkspaceDirectionNotes) (modapi.WorkspaceDirectionNotes, error) {
	from := &directionowner.NotesFrom{}
	if edit.NotesAt != nil {
		from.At = &edit.NotesAt.Time
	}
	notes, at, err := p.s.setDirectionNotes(ctx, string(id), edit.Notes, from)
	return workspaceDirectionNotes(notes, at), err
}

func (p workspaceConfigPort) EndDirection(ctx context.Context, id modapi.WorkspaceDirectionID) (bool, error) {
	if _, err := p.Direction(ctx, id); err != nil {
		return false, err
	}
	return p.s.endDirection(ctx, string(id))
}

func workspaceDirection(view leaderView, key modapi.WorkspaceDirectionKey) modapi.WorkspaceDirection {
	out := modapi.WorkspaceDirection{
		WorkspaceDirectionNotes: workspaceDirectionNotes(view.Notes, view.NotesAt),
		Key:                     key, ID: modapi.WorkspaceDirectionID(view.ID), Name: view.Name, Title: view.Title, Project: view.Project, TenureID: modapi.WorkspaceTenureID(view.tenureID),
		At: view.At, External: view.External, MachineID: wireids.MachineID(view.MachineID),
		SessionID: modapi.WorkspaceSessionID(view.SessionID), EndedAt: convpins.DerefTime(view.EndedAt),
	}
	if !view.External {
		out.Lead = wireids.ConversationID(view.ID)
	}
	return out
}
