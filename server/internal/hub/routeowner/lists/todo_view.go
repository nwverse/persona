package lists

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/todoids"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The To-dos view (#10226, docs/assistant/todo-status-sop.md "The hub's view") is the managers': each works out its own
// to-dos' views, counts and places. The hub relays them and joins several managers' answers, adding their counts up
// field by field and key by key; it never works out a phase itself (docs/server/architecture.md "The hub is only a
// communication center"). Clients order a merged list by rank, then manager, then id: the hub does not rank again.

const (
	// TodoRevisionRoute is the pushed read's cheap validator, answered by every manager and merged (TodoRevision).
	TodoRevisionRoute = "GET /api/v1/todos/revision"
	// TodoPlacesRoute is answered by every manager the to-dos list merges, joined (TodoPlaces).
	TodoPlacesRoute = "GET /api/v1/todos/places"
)

// Features advertises a capability only if every manager whose lists the
// client may read supports it. Keep the declaration order and the same groups
// of roster reads during rolling upgrades.
func Features(h Reader) []string {
	out := []string{}
	view, places := true, true
	for _, id := range h.featureManagers() {
		view = view && h.host.Capability(id, assistantwire.CapabilityTodoView) == http.StatusOK
		places = places && h.host.Capability(id, assistantwire.CapabilityTodoPlaces) == http.StatusOK
	}
	if view {
		out = append(out, assistantwire.CapabilityTodoView)
	}
	if places {
		out = append(out, assistantwire.CapabilityTodoPlaces)
	}
	// Each to-do feature gets its own roster read and timeout. An older
	// manager could ignore an image or reject the answer to an ask.
	for _, feature := range []string{assistantwire.CapabilityTodoRevision, assistantwire.CapabilityTodoListNotes, assistantwire.CapabilityTodoRelatedConversation, assistantwire.CapabilityTodoDecisionLater, assistantwire.CapabilityTodoAsks, assistantwire.CapabilityTodoTimeline, assistantwire.CapabilityTodoImages} {
		if h.allSupport(h.featureManagers(), feature) {
			out = append(out, feature)
		}
	}
	managers := h.featureManagers()
	for _, capability := range []string{assistantwire.CapabilityPlanPermissionPreview, assistantwire.CapabilityHandoffImages, assistantwire.CapabilityHandoffModel, assistantwire.CapabilityAssistantAsideImages, assistantwire.CapabilityDecisionReplyImages} {
		if h.allSupport(managers, capability) {
			out = append(out, capability)
		}
	}
	return out
}

func (h Reader) featureManagers() []string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return h.Managers(ctx)
}

func (h Reader) allSupport(managers []string, capability string) bool {
	return !slices.ContainsFunc(managers, func(id string) bool {
		return h.host.Capability(id, capability) != http.StatusOK
	})
}

// A manager can downgrade after hello. Pass its rejection through so the client retries the complete fleet.
func writeUnsupportedTodoNotes(w http.ResponseWriter, answers []listAnswer) bool {
	for _, answer := range answers {
		if answer.status != http.StatusBadRequest {
			continue
		}
		var failure struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(answer.body, &failure) == nil && failure.Code == assistantwire.CodeInvalidTodoFields {
			copyHeader(w.Header(), answer.header)
			w.WriteHeader(answer.status)
			_, _ = w.Write(answer.body)
			return true
		}
	}
	return false
}

// todoListSums are the members of a merged to-dos list the hub adds up over its answers (Merge, before the list's
// validator is taken): counts, closed cursors and the optional todos_v2 boards and shared blockers.
func todoListSums(answers []listAnswer) map[string]json.RawMessage {
	var counts, blockers []json.RawMessage
	var boards []*assistantwire.TodoBoardProjection
	boardsByManager := make(map[string]*assistantwire.TodoBoardProjection)
	for i := range answers {
		answer := &answers[i]
		if raw, ok := mergedMember(answer, "todos", "counts"); ok {
			counts = append(counts, raw)
		}
		if raw, ok := mergedMember(answer, "todos", "shared_blockers"); ok {
			blockers = append(blockers, raw)
		}
		if raw, ok := mergedMember(answer, "todos", "board"); ok {
			var board *assistantwire.TodoBoardProjection
			if json.Unmarshal(raw, &board) == nil && board != nil {
				boards = append(boards, board)
				boardsByManager[answer.id] = board
			}
		}
	}
	out := make(map[string]json.RawMessage)
	if sum, ok := todoids.Sum(counts); ok {
		out["counts"] = sum
	}
	if merged, ok := mergeSharedBlockers(blockers); ok {
		out["shared_blockers"] = merged
	}
	if len(boards) > 0 {
		out["board"], _ = json.Marshal(mergeTodoBoards(boards))
		if len(answers) > 1 {
			out["boards_by_manager"], _ = json.Marshal(boardsByManager)
		}
	}
	if cursors := todoClosedCursors(answers); len(cursors) > 0 {
		out["closed_cursors"], _ = json.Marshal(cursors)
	}
	return mergeTodoReadMetadata(out, answers)
}

func mergeTodoReadMetadata(out map[string]json.RawMessage, answers []listAnswer) map[string]json.RawMessage {
	var contract *assistantwire.TodoReadCapabilities
	complete := len(answers) > 0
	revisions := make(map[assistantwire.ManagerID]string)
	countRevisions := make(map[assistantwire.ManagerID]string)
	for i := range answers {
		answer := &answers[i]
		if len(answers) > 1 {
			if raw, ok := mergedMember(answer, "todos", "count_revision"); ok {
				var revision string
				if json.Unmarshal(raw, &revision) == nil && revision != "" {
					countRevisions[assistantwire.ManagerID(answer.id)] = revision
				}
			}
		}
		if raw, ok := mergedMember(answer, "todos", "settings_revision"); ok {
			var revision string
			if json.Unmarshal(raw, &revision) == nil && revision != "" {
				revisions[assistantwire.ManagerID(answer.id)] = revision
				if i == 0 {
					out["settings_revision"] = raw
				}
			}
		}
		var peer assistantwire.TodoReadCapabilities
		raw, _ := mergedMember(answer, "todos", "todo_contract")
		if json.Unmarshal(raw, &peer) != nil || peer.Version == 0 {
			complete = false
			continue
		}
		if contract == nil {
			contract = &peer
			continue
		}
		contract.Version = min(contract.Version, peer.Version)
		contract.CanonicalStates = contract.CanonicalStates && peer.CanonicalStates
		contract.ProjectGroups = contract.ProjectGroups && peer.ProjectGroups
		contract.PrimaryWait = contract.PrimaryWait && peer.PrimaryWait
		contract.PendingDecisions = contract.PendingDecisions && peer.PendingDecisions
		contract.WriteCounts = contract.WriteCounts && peer.WriteCounts
	}
	if len(answers) > 1 && len(revisions) > 0 || len(countRevisions) > 0 || contract != nil {
		if len(answers) > 1 && len(revisions) > 0 {
			out["settings_revisions_by_manager"], _ = json.Marshal(revisions)
		}
		if complete {
			out["todo_contract"], _ = json.Marshal(contract)
		} else if contract != nil {
			out["todo_contract"] = json.RawMessage("null")
		}
		if len(countRevisions) > 0 {
			out["count_revision"] = json.RawMessage("null")
			out["count_revisions_by_manager"], _ = json.Marshal(countRevisions)
		}
	}
	return out
}

// mergeTodoBoards joins boards in manager order. The managers supply membership, counts and member order.
func mergeTodoBoards(boards []*assistantwire.TodoBoardProjection) *assistantwire.TodoBoardProjection {
	if len(boards) == 1 {
		return boards[0]
	}
	out := &assistantwire.TodoBoardProjection{
		SidebarTree:      []assistantwire.TodoBoardSidebarNode{},
		PendingDecisions: []assistantwire.TodoPendingDecision{},
	}
	projectGroupsComplete, pendingComplete, dueComplete := true, true, true
	for _, board := range boards {
		out.Counts.Add(board.Counts)
		out.SidebarTree = append(out.SidebarTree, board.SidebarTree...)
		projectGroupsComplete = projectGroupsComplete && board.ProjectGroups != nil
		dueComplete = dueComplete && board.Due != nil
		pendingComplete = pendingComplete && board.PendingDecisions != nil
		out.PendingDecisions = append(out.PendingDecisions, board.PendingDecisions...)
	}
	if !pendingComplete {
		out.PendingDecisions = nil
	}
	out.StatusGroups = mergeTodoBoardGroups(boards,
		func(b *assistantwire.TodoBoardProjection) []assistantwire.TodoBoardStatusGroup { return b.StatusGroups },
		func(g assistantwire.TodoBoardStatusGroup) assistantwire.TodoBoardSectionKey { return g.Key },
		func(g *assistantwire.TodoBoardStatusGroup, next assistantwire.TodoBoardStatusGroup) {
			g.Entries = append(slices.Clone(g.Entries), next.Entries...)
			g.TotalCount += next.TotalCount
			g.VisibleCount += next.VisibleCount
		})
	out.DirectionGroups = mergeTodoBoardGroups(boards,
		func(b *assistantwire.TodoBoardProjection) []assistantwire.TodoBoardDirectionGroup {
			return b.DirectionGroups
		},
		func(g assistantwire.TodoBoardDirectionGroup) wireids.ConversationID { return g.DirectionID },
		func(g *assistantwire.TodoBoardDirectionGroup, next assistantwire.TodoBoardDirectionGroup) {
			g.TodoIds = slices.Concat(g.TodoIds, next.TodoIds)
			g.Label = cmp.Or(g.Label, next.Label)
			g.Counts.NeedsYou += next.Counts.NeedsYou
			g.Counts.InProgress += next.Counts.InProgress
			g.Counts.PendingReview += next.Counts.PendingReview
			g.Counts.Waiting += next.Counts.Waiting
			g.Counts.Done += next.Counts.Done
			g.Counts.Total += next.Counts.Total
		})
	// Keep the ungrouped direction last, independent of which manager contributed it first.
	if i := slices.IndexFunc(out.DirectionGroups, func(g assistantwire.TodoBoardDirectionGroup) bool { return g.DirectionID == "" }); i >= 0 {
		group := out.DirectionGroups[i]
		copy(out.DirectionGroups[i:], out.DirectionGroups[i+1:])
		out.DirectionGroups[len(out.DirectionGroups)-1] = group
	}
	if projectGroupsComplete {
		out.ProjectGroups = mergeTodoBoardGroups(boards,
			func(b *assistantwire.TodoBoardProjection) []assistantwire.TodoBoardProjectGroup {
				return b.ProjectGroups
			},
			func(g assistantwire.TodoBoardProjectGroup) string { return g.Key },
			func(g *assistantwire.TodoBoardProjectGroup, next assistantwire.TodoBoardProjectGroup) {
				g.TodoIds = slices.Concat(g.TodoIds, next.TodoIds)
				g.DirectionID = cmp.Or(g.DirectionID, next.DirectionID)
				g.Project = cmp.Or(g.Project, next.Project)
				g.Label = cmp.Or(g.Label, next.Label)
				if len(g.Repositories) == 0 {
					g.Repositories = next.Repositories
				}
				g.Counts.Total += next.Counts.Total
				g.Counts.Open += next.Counts.Open
				g.Counts.NeedsYou += next.Counts.NeedsYou
			})
	}
	if dueComplete {
		out.Due = mergeTodoBoardDue(boards)
	}
	return out
}

// mergeTodoBoardDue joins the managers' due buckets (#19376) in manager order, as the status groups: each manager
// orders its own members. The next boundary is the earliest any manager names, the zone the one they all name.
func mergeTodoBoardDue(boards []*assistantwire.TodoBoardProjection) *assistantwire.TodoBoardDue {
	out := &assistantwire.TodoBoardDue{Zone: boards[0].Due.Zone}
	for _, board := range boards {
		if next := board.Due.NextBoundary; !next.IsZero() && (out.NextBoundary.IsZero() || next.Before(out.NextBoundary)) {
			out.NextBoundary = next
		}
		if board.Due.Zone != out.Zone {
			out.Zone = ""
		}
	}
	out.Groups = mergeTodoBoardGroups(boards,
		func(b *assistantwire.TodoBoardProjection) []assistantwire.TodoBoardDueGroup { return b.Due.Groups },
		func(g assistantwire.TodoBoardDueGroup) assistantwire.TodoBoardDueKey { return g.Key },
		func(g *assistantwire.TodoBoardDueGroup, next assistantwire.TodoBoardDueGroup) {
			g.TodoIds = slices.Concat(g.TodoIds, next.TodoIds)
			g.TotalCount += next.TotalCount
			g.VisibleCount += next.VisibleCount
		})
	return out
}

// A group's first appearance sets its order. The reducer keeps members in manager order.
func mergeTodoBoardGroups[G any, K comparable](boards []*assistantwire.TodoBoardProjection, groups func(*assistantwire.TodoBoardProjection) []G, key func(G) K, merge func(*G, G)) []G {
	out := []G{}
	index := make(map[K]int)
	for _, board := range boards {
		for _, group := range groups(board) {
			k := key(group)
			if i, ok := index[k]; ok {
				merge(&out[i], group)
			} else {
				index[k] = len(out)
				out = append(out, group)
			}
		}
	}
	return out
}

// todoClosedCursors are the older-closed cursors each manager's default answer carries, keyed by the manager a
// paginated read must name. A manager from before #15683 has none.
func todoClosedCursors(answers []listAnswer) map[string]assistantwire.TodoClosedCursor {
	out := map[string]assistantwire.TodoClosedCursor{}
	for i := range answers {
		rawHasMore, ok := mergedMember(&answers[i], "todos", "closed_has_more")
		if !ok {
			continue
		}
		var hasMore bool
		if json.Unmarshal(rawHasMore, &hasMore) != nil || !hasMore {
			continue
		}
		rawCursor, ok := mergedMember(&answers[i], "todos", "closed_next_cursor")
		if !ok {
			continue
		}
		var cursor string
		if json.Unmarshal(rawCursor, &cursor) != nil || cursor == "" {
			continue
		}
		out[answers[i].id] = assistantwire.TodoClosedCursor{NextCursor: cursor, HasMore: true}
	}
	return out
}

func mergeSharedBlockers(all []json.RawMessage) (json.RawMessage, bool) {
	return todoids.MergeSharedBlockers(all)
}

// mergedMember is the top-level member name of a, one answer of a list merged under key, as the merge reads it; false
// when a has none, or is no answer the merge takes (not 2xx, not a JSON object, its list not an array).
func mergedMember(a *listAnswer, key, name string) (json.RawMessage, bool) {
	if !a.ok() {
		return nil, false
	}
	s, use := a.scan(key)
	switch use {
	case scanMerge:
		for _, m := range s.members {
			if string(m.key) == name {
				return m.val, true
			}
		}
	case scanDecode: // as writeDecoded reads it
		var t map[string]json.RawMessage
		if json.Unmarshal(a.body, &t) != nil || t == nil {
			return nil, false
		}
		if raw, has := t[key]; has && json.Unmarshal(raw, new([]json.RawMessage)) != nil {
			return nil, false
		}
		v, has := t[name]
		return v, has
	}
	return nil, false
}

// TodoPlaces answers GET /api/v1/todos/places from the managers a merged list asks (Participants): each place that
// is no project (All To-dos, Today, Upcoming, and any fixed place a newer manager adds) once by id, its needs_you added
// up; then each manager's projects as it lists them, stamped with it, the default's first (a project is its manager's
// knowledge base's: two managers' project:<slug> are two places); and the counts added up as the list's are
// (sumTodoCounts). The hub reads only a place's id, kind and needs_you, and passes every other member, of a place or of
// the answer (the first answer's, the default's when it answers), on as sent: a newer manager's additions are not
// dropped. A manager without the route (an older one answers 404 or 405) adds nothing, nor does one that gives no
// places. When none gives places: the first other failure as it is (503 assistant_offline, say), else 404 as a hub
// without the route.
func (h Reader) TodoPlaces(w http.ResponseWriter, r *http.Request) {
	ids, body, ok := h.Participants(w, r)
	if !ok {
		return
	}
	type joined struct {
		id       string
		place    map[string]json.RawMessage
		needsYou int64
	}
	var top map[string]json.RawMessage
	var fixed []joined
	var own, counts []json.RawMessage
	var failed *Buffer
	for _, id := range ids {
		bw := NewBuffer()
		h.host.Forward(bw, WithBody(r, body), id)
		bw.status = cmp.Or(bw.status, http.StatusOK)
		var ans map[string]json.RawMessage
		var places []json.RawMessage
		if bw.status >= 300 || json.Unmarshal(bw.body.Bytes(), &ans) != nil || ans == nil ||
			ans["places"] != nil && json.Unmarshal(ans["places"], &places) != nil {
			if failed == nil && bw.status >= 300 && bw.status != http.StatusNotFound && bw.status != http.StatusMethodNotAllowed {
				failed = bw
			}
			continue
		}
		if top == nil {
			top = ans
		}
		if c, has := ans["counts"]; has {
			counts = append(counts, c)
		}
		for _, raw := range places {
			var pl map[string]json.RawMessage
			var head struct {
				ID   string `json:"id"`
				Kind string `json:"kind"`
			}
			if json.Unmarshal(raw, &pl) != nil || pl == nil || json.Unmarshal(raw, &head) != nil {
				continue // no place
			}
			if head.Kind == assistantwire.TodoPlaceKindProject {
				own = append(own, stampManager(raw, id))
				continue
			}
			n, _ := todoids.Integer(pl["needs_you"])
			if i := slices.IndexFunc(fixed, func(f joined) bool { return f.id == head.ID }); i >= 0 {
				fixed[i].needsYou += n
				continue
			}
			delete(pl, assistantwire.ManagerQuery) // a place of every manager's is no one manager's
			fixed = append(fixed, joined{id: head.ID, place: pl, needsYou: n})
		}
	}
	switch {
	case top != nil:
		out := make([]json.RawMessage, 0, len(fixed)+len(own))
		for _, f := range fixed {
			if _, has := f.place["needs_you"]; has || f.needsYou != 0 {
				f.place["needs_you"] = strconv.AppendInt(nil, f.needsYou, 10)
			}
			b, _ := json.Marshal(f.place)
			out = append(out, b)
		}
		top["places"], _ = json.Marshal(append(out, own...))
		delete(top, "counts")
		if c, ok := todoids.Sum(counts); ok {
			top["counts"] = c
		}
		apierr.WriteJSON(w, top)
	case failed != nil:
		copyHeader(w.Header(), failed.header)
		w.WriteHeader(failed.status)
		_, _ = w.Write(failed.body.Bytes())
	default:
		apierr.Write(w, http.StatusNotFound, errors.New(http.StatusText(http.StatusNotFound)))
	}
}
