package convpins

import (
	"cmp"
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/db"
)

// DirectionTodoOps wires the assistant root's to-do reads and writes into direction lifecycle transitions.
type DirectionTodoOps struct {
	ensureLoaded func(context.Context) error
	isLeader     func(context.Context, string) bool
	candidates   func() []tododir.ClaimCandidate
	clearable    func(string) []string
	stillOpen    func(string) (string, bool)
	stillClear   func(string, string) bool
	editDir      func(context.Context, string, db.TodoEdit) error
	logf         func(string, ...any)
}

// NewDirectionTodoOps constructs DirectionTodoOps without exposing mutable record fields.
func NewDirectionTodoOps(
	ensureLoaded func(context.Context) error,
	isLeader func(context.Context, string) bool,
	candidates func() []tododir.ClaimCandidate,
	clearable func(string) []string,
	stillOpen func(string) (string, bool),
	stillClear func(string, string) bool,
	editDir func(context.Context, string, db.TodoEdit) error,
	logf func(string, ...any),
) DirectionTodoOps {
	return DirectionTodoOps{
		ensureLoaded: ensureLoaded,
		isLeader:     isLeader,
		candidates:   candidates,
		clearable:    clearable,
		stillOpen:    stillOpen,
		stillClear:   stillClear,
		editDir:      editDir,
		logf:         logf,
	}
}

// HandBackDirectionTasks transfers an ended direction's open supervised tasks to main and clears labels on its
// unsupervised tasks.
func HandBackDirectionTasks[T any](
	ctx context.Context,
	id, shortID, main string,
	leaders []string,
	checkTarget func(context.Context, string) error,
	openSupervised func(context.Context, string) []T,
	taskID func(T) string,
	transfer func(context.Context, string, string, string) (bool, error),
	ops DirectionTodoOps,
) int {
	if id == "" || main == "" || id == main || slicesContains(leaders, id) {
		return 0
	}
	if err := checkTarget(ctx, main); err != nil {
		ops.logf("direction %s ended: its open tasks keep it as supervisor: %v", shortID, err)
		ClearEndedDirectionLabels(ctx, id, shortID, ops)
		return 0
	}
	if err := ops.ensureLoaded(ctx); err != nil {
		ops.logf("direction %s ended: its open tasks keep it as supervisor, the to-dos could not be read: %v", shortID, err)
		return 0
	}
	moved := 0
	for _, t := range openSupervised(ctx, id) {
		tid := taskID(t)
		ok, err := transfer(ctx, tid, main, id)
		if err != nil {
			ops.logf("direction %s ended: task %s keeps it as supervisor: %v (Move to moves it)", shortID, tid, err)
		} else if ok {
			moved++
		}
	}
	if moved > 0 {
		ops.logf("direction %s ended: %d open tasks are supervised by the main conversation now", shortID, moved)
	}
	ClearEndedDirectionLabels(ctx, id, shortID, ops)
	return moved
}

// ClearEndedDirectionLabels clears explicit direction_id labels left on open unsupervised to-dos after a direction ends.
func ClearEndedDirectionLabels(ctx context.Context, id, shortID string, ops DirectionTodoOps) {
	if ops.ensureLoaded(ctx) != nil {
		return
	}
	none := ""
	for _, tid := range ops.clearable(id) {
		if !ops.stillClear(tid, id) {
			continue
		}
		if err := ops.editDir(ctx, tid, db.TodoEdit{DirectionID: &none}); err != nil {
			ops.logf("direction %s ended: to-do %s keeps its label: %v", shortID, tid, err)
		}
	}
}

// ClaimPromotedDirectionTodos assigns direction_id = id to unassigned open to-dos belonging to conversation id
// when promoted to a direction (promotedAt zero) or during startup reconciliation (promotedAt non-zero).
func ClaimPromotedDirectionTodos(ctx context.Context, id, shortID string, previouslyEndedAt, promotedAt time.Time, loaded bool, ops DirectionTodoOps) int {
	if id == "" || !ops.isLeader(ctx, id) {
		return 0
	}
	if !loaded {
		if err := ops.ensureLoaded(ctx); err != nil {
			ops.logf("direction %s promoted: open to-dos could not be read: %v", shortID, err)
			return 0
		}
	}
	var endedNS, promotedNS int64
	if !previouslyEndedAt.IsZero() {
		endedNS = previouslyEndedAt.UnixNano()
	}
	if !promotedAt.IsZero() {
		promotedNS = promotedAt.UnixNano()
	}
	ids := tododir.ClaimPromotedDirectionIDs(id, ops.candidates(), endedNS, promotedNS)
	if len(ids) == 0 {
		return 0
	}
	claimed := 0
	dir := id
	for _, tid := range ids {
		curDir, ok := ops.stillOpen(tid)
		if !ok || strings.TrimSpace(curDir) != "" {
			continue
		}
		if err := ops.editDir(ctx, tid, db.TodoEdit{DirectionID: &dir}); err != nil {
			ops.logf("direction %s promoted: to-do %s kept unassigned direction: %v", shortID, tid, err)
			continue
		}
		claimed++
	}
	if claimed > 0 {
		ops.logf("direction %s promoted: claimed %d open to-do(s)", shortID, claimed)
	}
	return claimed
}

// BackfillPromotedDirectionTodos reconciles pre-existing stranded open to-dos for already-active directions on to-do load,
// fencing by each direction's promotion timestamp so post-promotion manual direction_id clears are preserved.
func BackfillPromotedDirectionTodos(
	ctx context.Context,
	mainID string,
	leaders []string,
	shortID func(string) string,
	promotedAt func(context.Context, string) (time.Time, bool),
	ops DirectionTodoOps,
) {
	for _, id := range leaders {
		if id == "" || id == mainID {
			continue
		}
		at, ok := promotedAt(ctx, id)
		if !ok || at.IsZero() {
			continue
		}
		ClaimPromotedDirectionTodos(ctx, id, shortID(id), time.Time{}, at, true, ops)
	}
}

// PreserveDirectionTitle copies a direction's current display name back to assistant.titles when it leaves
// assistant.leaders so the conversation keeps the name the owner saw.
func PreserveDirectionTitle(
	id, curTitle, shown, dirMachine, cfgMachine, dirName, dirNameBy, userBy, assistantBy string,
	convMachine func(string, string) string,
	titleSet func(machine, id, title, by string),
) {
	shown = strings.TrimSpace(shown)
	if shown == "" || shown == curTitle {
		return
	}
	machine := cmp.Or(dirMachine, convMachine(id, cfgMachine), cfgMachine)
	by := assistantBy
	if dirName != "" && dirNameBy == userBy {
		by = userBy
	}
	titleSet(machine, id, shown, by)
}

// PriorEndedAt captures EndedAt timestamps for leaders newly added in next relative to before.
func PriorEndedAt(before, next []string, endedAt func(string) (time.Time, bool)) map[string]time.Time {
	var out map[string]time.Time
	for _, id := range next {
		if slicesContains(before, id) {
			continue
		}
		if at, ok := endedAt(id); ok {
			if out == nil {
				out = map[string]time.Time{}
			}
			out[id] = at
		}
	}
	return out
}

// ClaimAddedLeaders runs ClaimPromotedDirectionTodos for every leader newly added in next relative to before.
func ClaimAddedLeaders(ctx context.Context, before, next []string, priorEnded map[string]time.Time, shortID func(string) string, ops DirectionTodoOps) {
	for _, id := range next {
		if slicesContains(before, id) {
			continue
		}
		ClaimPromotedDirectionTodos(ctx, id, shortID(id), priorEnded[id], time.Time{}, false, ops)
	}
}

func slicesContains(list []string, target string) bool {
	for _, v := range list {
		if v == target {
			return true
		}
	}
	return false
}
