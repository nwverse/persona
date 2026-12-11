// Package spaceretain selects the registered Space conversations a computer must keep listed, projects rows for
// conversations that are registered but no computer lists, and adopts known durable histories into logical
// conversations. It keeps the bounds and ordering out of the assistant root package.
//
//persona:layer library
package spaceretain

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// PerSpace is the newest activity allowance for one Space before the overall cap applies.
	PerSpace = 50
	// Total bounds all registered Space keep references in one profile.
	Total = 300
)

// Select returns the newest retained conversations per Space, up to PerSpace each and Total overall. Spaces take
// turns by rank, so one populous Space cannot consume the whole overall cap and a Space with fewer rows keeps all
// of them. skip excludes archived, deleted or otherwise ineligible rows before either bound is applied.
func Select(rows []db.SpaceConversation, skip func(db.SpaceConversation) bool) []db.SpaceConversation {
	bySpace := map[string][]db.SpaceConversation{}
	for _, row := range rows {
		if row.Space == "" || skip != nil && skip(row) {
			continue
		}
		bySpace[row.Space] = append(bySpace[row.Space], row)
	}
	spaces := slices.Sorted(maps.Keys(bySpace))
	for _, space := range spaces {
		rows := bySpace[space]
		slices.SortFunc(rows, func(a, b db.SpaceConversation) int {
			return cmp.Or(
				b.Activity.Compare(a.Activity),
				cmp.Compare(a.MachineID, b.MachineID),
				cmp.Compare(a.SessionID, b.SessionID),
			)
		})
		if len(rows) > PerSpace {
			rows = rows[:PerSpace]
		}
		bySpace[space] = rows
	}
	out := make([]db.SpaceConversation, 0, min(Total, len(rows)))
	for rank := 0; rank < PerSpace && len(out) < Total; rank++ {
		for _, space := range spaces {
			rows := bySpace[space]
			if rank >= len(rows) {
				continue
			}
			out = append(out, rows[rank])
			if len(out) == Total {
				break
			}
		}
	}
	return out
}

// Refs maps selected rows to profile keep references. canonical may be nil.
func Refs(rows []db.SpaceConversation, canonical func(string) string) []assistantwire.SessionRef {
	out := make([]assistantwire.SessionRef, 0, len(rows))
	for _, row := range rows {
		machine := row.MachineID
		if canonical != nil && machine != "" {
			machine = canonical(machine)
		}
		out = append(out, assistantwire.SessionRef{MachineID: machine, SessionID: row.SessionID})
	}
	return out
}

// Sessions projects registered rows as offline assistant placeholders. A row already deleted is omitted; an
// archived row is returned with Archived set when the caller asks for archived conversations. These are manager
// projections: LogicalPlaceholder keeps send on the existing read-only refusal path, while durable history can
// still answer conversation_read.
func Sessions(rows []db.SpaceConversation, canonical func(string) string) []proto.Session {
	out := make([]proto.Session, 0, len(rows))
	for _, row := range rows {
		if row.Deleted {
			continue
		}
		machine := row.MachineID
		if canonical != nil && machine != "" {
			machine = canonical(machine)
		}
		c := proto.Session{
			MachineID: machine, SessionID: row.SessionID, Assistant: true, Status: proto.StatusOffline,
			Space: row.Space, Title: row.Title, UpdatedAt: row.Activity, Rev: row.Revision,
			LogicalPlaceholder: true, Archived: row.Archived,
		}
		out = append(out, c)
	}
	return out
}

// adoptionStore is the durable side of registration-time logical adoption.
type adoptionStore interface {
	ConversationHistory(context.Context, string, string) (*db.ConversationHistory, error)
	LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error)
	AdoptConversationAliases(context.Context, string, string, string, string, string, []string) error
}

// Adopt makes known-history Space rows logical. It never invents a history generation: a conversation whose first
// durable page has not arrived yet is left for the history-sync retry. The database adoption itself is idempotent
// and serializes concurrent first adoption; seeing an existing row here only avoids that work.
func Adopt(
	ctx context.Context,
	store any,
	rows []db.ConversationSpace,
	segmentID func() string,
	engine func(string) string,
	aliases func(string) []string,
	logf func(string, ...any),
	changed func(),
) {
	st, ok := store.(adoptionStore)
	if !ok {
		return
	}
	for _, row := range rows {
		if row.Space == "" || row.MachineID == "" || row.SessionID == "" {
			continue
		}
		current, err := st.LogicalConversation(ctx, row.MachineID, row.SessionID)
		if err != nil {
			if logf != nil {
				logf("space keep: logical lookup %s: %v", row.SessionID, err)
			}
			continue
		}
		if current != nil {
			continue
		}
		history, err := st.ConversationHistory(ctx, row.MachineID, row.SessionID)
		if err != nil {
			if logf != nil {
				logf("space keep: history lookup %s: %v", row.SessionID, err)
			}
			continue
		}
		if history == nil || history.History == "" {
			continue
		}
		eng := "claude"
		if engine != nil {
			if got := engine(row.MachineID); got != "" {
				eng = got
			}
		}
		var physical []string
		if aliases != nil {
			physical = aliases(row.MachineID)
		}
		if err := st.AdoptConversationAliases(ctx, row.MachineID, row.SessionID, segmentID(), eng, history.History, physical); err != nil {
			if !errors.Is(err, db.ErrConversationDeleted) && !errors.Is(err, db.ErrConversationEpoch) && logf != nil {
				logf("space keep: adopt %s: %v", row.SessionID, err)
			}
			continue
		}
		if changed != nil {
			changed()
		}
	}
}
