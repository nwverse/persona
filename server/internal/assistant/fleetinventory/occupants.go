package fleetinventory

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/i18n"
)

// occupantVerdictTimeout bounds the reads that decide which occupants a refusal may name. What they do not tell in time
// is counted, not named.
const occupantVerdictTimeout = 2 * time.Second

// OccupantHost is what the full concurrency line asks the manager about the sessions that fill it.
type OccupantHost interface {
	// OccupantMain is the configured main conversation, "" when none is, and whether its computer is machine.
	OccupantMain(machine string) (session string, here bool)
	// OccupantRuns are the to-dos sessions were ever linked to; an error when they cannot be read now.
	OccupantRuns(ctx context.Context, sessions map[string]bool) (spacework.Runs, error)
	// OccupantTodosTold are those of todos the owner's ordinary conversations may be told of.
	OccupantTodosTold(ctx context.Context, todos []string) (map[string]bool, error)
	// OccupantTitle is what the session works on, "" when only its own row names it.
	OccupantTitle(machine, session string) string
}

// Occupants are the full concurrency lines of one evaluation, whose working sessions are still to be named. Naming them
// reads to-do history, so the caller does it once the admission lock is released, and only for a refusal it tells.
type Occupants struct {
	full []fullLine
}

// fullLine is one such line: args are the arguments its message and its placement record share.
type fullLine struct {
	machine string
	rows    []workingSession
	args    i18n.Args
	claims  int
}

// Add keeps the full line of machine, which prev is the snapshot of. A nil Occupants keeps nothing, and neither does a
// line no snapshot was counted for.
func (o *Occupants) Add(machine string, prev Previous, args i18n.Args, claims int) {
	if o == nil {
		return
	}
	if rows, has := prev.workingSessions(); has {
		o.full = append(o.full, fullLine{machine: machine, rows: rows, args: args, claims: claims})
	}
}

// Name adds to each line's arguments who fills it: the main conversation, the title of a session the owner's ordinary
// conversations may be told of, and the number of the others.
func (o *Occupants) Name(ctx context.Context, h OccupantHost) {
	for _, line := range o.full {
		line.name(ctx, h)
	}
}

func (l fullLine) name(ctx context.Context, h OccupantHost) {
	main, here := h.OccupantMain(l.machine)
	var placed, chats []string // the sessions known to be in no space, and the conversations among them
	for _, row := range l.rows {
		if row.inSpace || row.spaceUnknown {
			continue
		}
		placed = append(placed, row.sessionID)
		if row.assistant {
			chats = append(chats, row.sessionID)
		}
	}
	if main == "" && len(chats) == 1 { // none is configured: the only one there is
		main = chats[0]
	}
	hidden := occupantsHidden(ctx, h, placed)
	occupants := make([]admissionline.ProcsOccupant, 0, len(l.rows))
	for _, row := range l.rows {
		switch id := row.sessionID; {
		case here && id == main:
			occupants = append(occupants, admissionline.NewProcsOccupant(id, "", true))
		case row.inSpace || row.spaceUnknown || hidden[id]:
			occupants = append(occupants, admissionline.NewPrivateSpaceProcsOccupant())
		default:
			label := cmp.Or(strings.TrimSpace(h.OccupantTitle(l.machine, id)), strings.TrimSpace(row.title))
			occupants = append(occupants, admissionline.NewProcsOccupant(id, label, false))
		}
	}
	admissionline.AttachProcsOccupants(l.args, occupants, l.claims)
}

// occupantsHidden reports which of sessions were ever linked to a to-do the owner's ordinary conversations may not be
// told of, or may not for all that can be told now. The session's own title may repeat the to-do's, so neither names it.
func occupantsHidden(ctx context.Context, h OccupantHost, sessions []string) map[string]bool {
	ctx, cancel := context.WithTimeout(ctx, occupantVerdictTimeout)
	defer cancel()
	hidden, all := map[string]bool{}, make(map[string]bool, len(sessions))
	for _, id := range sessions {
		all[id] = true
	}
	runs, err := h.OccupantRuns(ctx, all) // by session alone: a link may keep an older name of the computer
	if err != nil {
		return all
	}
	var todos []string
	for _, id := range sessions {
		todos = append(todos, runs.Todos(id)...)
	}
	if len(todos) == 0 {
		return hidden
	}
	told, err := h.OccupantTodosTold(ctx, todos)
	for _, id := range sessions {
		hidden[id] = slices.ContainsFunc(runs.Todos(id), func(todo string) bool { return err != nil || !told[todo] })
	}
	return hidden
}
