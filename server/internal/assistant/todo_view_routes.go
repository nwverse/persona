package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/overviewdigest"
	"github.com/nwverse/persona/server/internal/assistant/overviewoutline"
	"github.com/nwverse/persona/server/internal/assistant/reconcile"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/todo/readmodel"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/telemetry"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The To-dos view on the wire (#10226, docs/assistant/todo-status-sop.md "The hub's view"): every row of
// GET /api/v1/todos carries its view and the list its counts, GET /api/v1/todos/{id} answers one row the same way, and
// GET /api/v1/todos/places the sidebar's places. Each read works the view out once, over the whole list, through the
// read model (todo/readmodel). A single item's read uses the same placement and its indexed neighborhood.
// Rank orders rows within a list. Every time in a view is absolute, so the same state gives
// the same bytes and the list's ETag (#9590) holds while nothing changes. The manager names CapabilityTodoView and
// CapabilityTodoPlaces in its hello; the hub adds the counts and places of several managers up.

type todoListSnapshot struct {
	rows       []readmodel.ListedTodo
	projection readmodel.TodoProjection
	settings   Settings
	directions map[string]string
}

func (s *Service) todoListSettings(ctx context.Context) Settings {
	cfg, _ := s.settingsLastGood(ctx)
	observeTodoListInput(ctx, cfg, func(ctx context.Context) Settings {
		current, _ := s.settingsLastGood(ctx)
		return current
	})
	return cfg
}

// readTodoList collects and projects every to-do with one settings snapshot. Keep those settings with the rows for
// the board and revision. What each row is filed under is held against what the apps were told (readmodel.ListSeen).
func (s *Service) readTodoList(ctx context.Context, briefs bool) (todoListSnapshot, error) {
	gen, writes, moves := s.viewBook.Gen(), s.revision.Writes(), s.viewBook.Moves()
	reads, cfg := s.todoReads(), todolist.RunPhase(ctx, telemetry.ListTodos, telemetry.PhaseSettings, s.todoListSettings)
	list, err := todolist.RunPhaseRows(ctx, telemetry.ListTodos, telemetry.PhaseCollect, func(ctx context.Context) ([]readmodel.ListedTodo, error) {
		return reads.Collect(ctx, briefs, true, nil, cfg.Zone.Location())
	})
	if err != nil {
		return todoListSnapshot{}, err
	}
	pctx, projected := telemetry.ListPhase(ctx, telemetry.ListTodos, telemetry.PhaseProject)
	directions := s.todoDirectionLabels(pctx, cfg)
	observeTodoListInput(ctx, directions, func(ctx context.Context) map[string]string { return s.todoDirectionLabels(ctx, cfg) })
	s.populateTodoEffectiveDirections(list, directions) // keep the view book's fingerprints equal to the Core list
	p := reads.Project(pctx, list, s.viewBook.Now(), s.todoReadRequest(pctx, cfg), nil, false, true)
	p.Apply(list)
	projected(len(list))
	if p.Err != nil {
		return todoListSnapshot{}, p.Err
	}
	if reads.ListSeen(s, gen, writes, moves, p) {
		s.viewBook.Differ(s)
	}
	if p.TaskListErr == nil && writes == s.revision.Writes() && gen == s.viewBook.Gen() {
		s.todosCountedWith(gen, writes, p.Counts(), p, list, s.viewBook.Now())
	}
	return todoListSnapshot{rows: list, projection: p, settings: cfg, directions: directions}, nil
}

// todoItem is GET /api/v1/todos/{id}'s answer: the to-do's row, and beside it the paper's rounds, results and recap
// (todo_timeline.go, #10465), plus the latest auditable context handoff when present (#12980).
type todoItem struct {
	Todo json.RawMessage `json:"todo"`
	assistantwire.TodoReconcileDetail
	Handoff *TodoContextHandoff `json:"handoff,omitempty"`
}

// viewedTodo is to-do id as GET /api/v1/todos/{id} answers it: its row as the list has it, with its view and its
// brief; false when there is none.
func (s *Service) viewedTodo(ctx context.Context, id string) (readmodel.ListedTodo, bool, error) {
	t, _, found, err := s.viewedTodoRuns(ctx, id, false, true)
	return t, found, err
}

// viewedTodoRuns is viewedTodo with the sessions of the to-do's active runs as its view read them (readmodel.TodoProjection.Detail),
// which its timeline reads rather than ask the computers again (todo_timeline.go).
func (s *Service) viewedTodoRuns(ctx context.Context, id string, extension, legacy bool) (readmodel.ListedTodo, []proto.Session, bool, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return readmodel.ListedTodo{}, nil, false, err
	}
	cfg, _ := s.settingsLastGood(ctx)
	if err := s.book().Ensure(ctx, id); err != nil {
		return readmodel.ListedTodo{}, nil, false, err
	}
	// Always build the direction neighborhood: the Core task detail projects effective_direction_* too.
	reads := s.todoReads()
	ids, hierarchy := reads.Neighborhood(id, true)
	if ids == nil {
		return readmodel.ListedTodo{}, nil, false, nil
	}
	list, err := reads.Collect(ctx, false, true, ids, cfg.Zone.Location())
	if err != nil || !slices.ContainsFunc(list, func(t readmodel.ListedTodo) bool { return t.ID == id }) {
		return readmodel.ListedTodo{}, nil, false, err
	}
	now := s.viewBook.Now()
	p := reads.Project(ctx, list, now, s.todoReadRequest(ctx, cfg), s.todoSupersededFor(list, now), true, legacy)
	if p.Err != nil {
		return readmodel.ListedTodo{}, nil, false, p.Err
	}
	p.Apply(list)
	t, sessions, _ := p.Detail(list, id)
	t.Todo = s.withBrief(t.Todo)
	if hierarchy != nil {
		if extension {
			// Direction and parent labels use only visible hierarchy rows.
			visible, _, err := s.extensionRows(ctx, hierarchy, p)
			if err != nil {
				return readmodel.ListedTodo{}, nil, false, err
			}
			hierarchy = visible
			*t.TaskSummary = taskview.ShownTo(true, visible, func(row readmodel.ListedTodo) string { return row.ID })(*t.TaskSummary)
			t = t.ForExtension()
		} else {
			readmodel.NameParents(hierarchy)
		}
		s.populateTodoEffectiveDirections(hierarchy, s.todoDirectionLabels(ctx, cfg))
		if j := slices.IndexFunc(hierarchy, func(t readmodel.ListedTodo) bool { return t.ID == id }); j >= 0 {
			row := hierarchy[j]
			t.ParentTitle = row.ParentTitle
			t.EffectiveDirectionID, t.EffectiveDirectionName = row.EffectiveDirectionID, row.EffectiveDirectionName
		}
	}
	return t, sessions, true, nil
}

func (s *Service) todoViewRoutes() {
	s.todoDeliverableRoutes()
	s.todoJourneyRoutes()
	s.todoReconcileRoutes()
	// GET /api/v1/todos/{id}: one to-do as GET /api/v1/todos lists it, its view included, and what the paper shows of
	// its history (todoItemDetail; an extension's token as todoTimelineOf reads it) → {"todo": row, "rounds",
	// "rounds_total", "recap"?, "results"?}; an unknown id 404 todo_not_found, as is one an extension is not shown
	// (todoScoped).
	s.handle("GET /api/v1/todos/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !s.todosReadable(r.Context(), w) {
			return
		}
		known := s.book().KnownRow(id)
		if !known {
			apierr.WriteCode(w, http.StatusNotFound, "todo_not_found", i18n.Err("assistant-todos.not_found"))
			return
		}
		if f := s.todoItemCopyHook; f != nil {
			f(id)
		}
		ext := r.Header.Get(RoleHeader) == roleExtension
		t, sessions, found, err := s.viewedTodoRuns(ownerReadCloseCtx(r.Context(), r), id, ext, true)
		switch {
		case err != nil:
			apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
		case !found: // deleted meanwhile
			apierr.WriteCode(w, http.StatusNotFound, "todo_not_found", i18n.Err("assistant-todos.not_found"))
		default:
			if fullRole(r) {
				s.decorateTodoCategory(r.Context(), &t.Todo)
			}
			raw, err := json.Marshal(t)
			if err != nil {
				apierr.Write(w, http.StatusInternalServerError, err)
				return
			}
			// Its runs' sessions as its view read them: the timeline asks no computer again.
			item := todoItem{Todo: raw, TodoReconcileDetail: assistantwire.TodoReconcileDetail{TodoItemDetail: s.todoItemDetail(r.Context(), t.Todo, raw, sessions, ext)}}
			if ext && !s.extensionTodoAllowed(r.Context(), w, id, &t.Todo, fleetinventory.BySession(sessions)) {
				return
			}
			if !ext {
				item.Handoff = s.latestTodoContextHandoff(r.Context(), t.ID)
			}
			if fullRole(r) {
				store, _ := s.store().(reconcile.Store)
				proposals, proposalErr := reconcile.ListProposals(r.Context(), store, t.ID)
				if proposalErr != nil {
					s.logf("todo %s: reconcile proposals: %v", t.ID, proposalErr)
				} else {
					item.ReconcileProposals = proposals
					web := s.webBase(r.Context())
					for i := range item.ReconcileProposals {
						item.ReconcileProposals[i].DeepLink = todoLink(web, string(proposals[i].TodoID))
					}
				}
			}
			apierr.WriteJSON(w, item)
		}
	})
	// GET /api/v1/todos/places: the To-dos sidebar's places with the list's counts (assistantwire.TodoPlaces).
	taskRoutesOf(s).HandleWorkspaceWave0("GET /api/v1/todos/places", func(w http.ResponseWriter, r *http.Request) {
		list, err := s.readTodoList(r.Context(), false)
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
			return
		}
		apierr.WriteJSON(w, s.todoPlaces(r.Context(), list.projection))
	})
}

func (s *Service) todoReconcileRoutes() {
	record := func(ctx context.Context, decision db.TodoDecisionRow) error {
		todoStore, _ := s.store().(todoStore)
		if todoStore == nil {
			return errNoDecisionStore
		}
		_, err := s.saveTodoDecision(ctx, todoStore, decision)
		return err
	}
	reconcile.RegisterRoutes(taskRoutesOf(s).HandleTask, s.reconciler(), fullRole, record, s.ownerDoneTodo)
}

// overviewDigestRoutes registers the Overview's manager-owned read pair and the outline's routes, and returns the
// outline's automatic extraction (#38708), a kernel module New registers. Scoring, clustering, attention and the
// extraction's state stay in their application packages; this root seam supplies the digest's hydrated input and the
// shared accessors. The packages own their wire-route registrations, so the hub standard-relays them.
func (s *Service) overviewDigestRoutes() *overviewoutline.Trigger {
	overviewdigest.Register(s, s.handle, func() any { return s.store() }, s.viewBook.Now)
	return overviewoutline.Register(s.handle, s, s.viewBook.Now, func(ctx context.Context) string { return answerLanguage(string(s.botLang(ctx))) },
		func(ctx context.Context) map[string]string { return s.todoDirectionLabels(ctx, s.settings(ctx)) }, s.isMain, s.isLeader, s.models().PurposeModel)
}

// OverviewDigestInput implements overviewdigest.Source over the same hydrated read as GET /api/v1/todos.
func (s *Service) OverviewDigestInput(ctx context.Context) (assistantwire.OverviewDigestInput, error) {
	snap, err := s.readTodoList(ctx, false)
	if err != nil {
		return assistantwire.OverviewDigestInput{}, err
	}
	s.decorateTodoCategories(ctx, snap.rows)
	var categoryNames map[string]string
	if cats, err := s.readTodoCategorySettings(ctx); err == nil {
		categoryNames = overviewdigest.DigestCategoryNames(cats.Categories)
	}
	in := assistantwire.OverviewDigestInput{
		Now: s.viewBook.Now().UTC(), CategoryNames: categoryNames,
		DirectionNames: s.todoDirectionLabels(ctx, snap.settings), Items: make([]assistantwire.OverviewDigestItem, 0, len(snap.rows)),
	}
	for i := range snap.rows {
		t := &snap.rows[i]
		section, _ := t.BoardSection()
		item := assistantwire.OverviewDigestItem{
			ID: assistantwire.OverviewDigestID(t.ID), Kind: overviewdigest.KindForID(t.ID, t.Ask != nil), Title: t.Title, Open: t.DoneAt == nil, Quiet: t.Quiet,
			BoardBucket: string(section), CategoryID: t.TodoCategoryAssignment.CategoryID, DirectionID: wireids.ConversationID(t.EffectiveDirectionID), Project: strings.TrimSpace(t.Project),
			CreatedAt: t.CreatedAt, Priority: t.Priority, DueAt: overviewdigest.TimeValue(t.DueAt), RemindAt: overviewdigest.TimeValue(t.RemindAt),
			PartOf: strings.TrimSpace(t.PartOf), After: slices.Clone(t.After), ConversationID: wireids.ConversationID(t.ConversationID), Origin: t.Origin,
			MergedInto: assistantwire.OverviewDigestID(t.MergedInto), ReopenedAt: overviewdigest.TimeValue(t.ReopenedAt), LifecycleState: assistantwire.OverviewLifecycleState(t.LifecycleState), ExpiresAt: t.ExpiresAt, ReviewAt: t.ReviewAt,
		}
		if t.Ask != nil {
			overviewdigest.ApplyAskHydration(&item, t.ID, t.Ask.TodoDecisionAsk)
			item.SourceCheck = t.Ask.SourceCheck
		}
		var supState, criteria, progressAt = "", []db.TodoCriterion(nil), time.Time{}
		if v := t.Supervision; v != nil {
			supState, criteria = v.State, v.Criteria
			if v.Progress != nil {
				progressAt = v.Progress.At
			}
		}
		overviewdigest.ApplyDigestItemHydration(&item, section, t.StartWaiting, t.WaitingKind, supState, t.HasChildren, t.DueFromEstimate(),
			t.Ask != nil, strings.HasPrefix(t.ID, "todo_od_") && s.accept.OutsideWaits(t.ID),
			t.Supervision != nil && t.Supervision.State == todobook.ReviewPending && t.Supervision.Progress != nil && t.Supervision.Progress.Kind == "done", progressAt, criteria, in.Now)
		in.Items = append(in.Items, item)
	}
	in.Tasks = overviewdigest.TasksFrom(s.schedule().TasksView(ctx, nil))
	return in, nil
}
