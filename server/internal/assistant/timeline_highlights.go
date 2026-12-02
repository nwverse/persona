package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/saved"
	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type highlightRequestParams struct {
	SessionID  string `json:"session_id"`
	UserInputs bool   `json:"user_inputs"`
	Highlights bool   `json:"highlights"`
}

func parseHighlightRequest(raw json.RawMessage) (highlightRequestParams, bool) {
	if !strings.Contains(string(raw), `"highlights"`) {
		return highlightRequestParams{}, false
	}
	var p highlightRequestParams
	if json.Unmarshal(raw, &p) != nil || p.SessionID == "" || !p.UserInputs || !p.Highlights {
		return highlightRequestParams{}, false
	}
	return p, true
}

func (s *Service) prepareHighlightParams(ctx context.Context, machine string, hp highlightRequestParams, raw json.RawMessage) json.RawMessage {
	pendingIDs := s.pendingToolUseIDsForSession(machine, hp.SessionID)
	stars := s.loadSessionStars(ctx, machine, hp.SessionID)
	var starredIDs []string
	if len(stars) > 0 {
		starredIDs = make([]string, 0, len(stars))
		for _, star := range stars {
			if proto.PositionalItemID(star.Item) {
				// Positional IDs require SourceFingerprint verification against conversation_items;
				// handle them in overlayTimelineHighlights rather than forwarding bare IDs to nodes.
				continue
			}
			if !slices.Contains(starredIDs, star.Item) {
				starredIDs = append(starredIDs, star.Item)
			}
		}
	}
	if len(pendingIDs) == 0 && len(starredIDs) == 0 {
		return raw
	}
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return raw
	}
	if len(pendingIDs) > 0 {
		obj["pending_tool_use_ids"] = pendingIDs
	}
	if len(starredIDs) > 0 {
		obj["starred_item_ids"] = starredIDs
	}
	encoded, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return encoded
}

func segmentStarredItemIDs(seg conversationlog.Segment, starred []string) []string {
	if len(starred) == 0 {
		return nil
	}
	var out []string
	for _, id := range starred {
		segID, itemID, ok := proto.ParseSegmentItemID(id)
		if seg.Ordinal <= 1 {
			if !ok || segID == seg.ID {
				if ok {
					out = append(out, itemID)
				} else {
					out = append(out, id)
				}
			}
			continue
		}
		if ok && segID == seg.ID && seg.ItemID(itemID) == id {
			out = append(out, itemID)
		}
	}
	return out
}

func (s *Service) pendingToolUseIDsForSession(machine, session string) []string {
	pending := s.pendingInteractionsForSession(machine, session)
	if len(pending) == 0 {
		return nil
	}
	var out []string
	for _, ix := range pending {
		if ix.ToolUseID != "" && !slices.Contains(out, ix.ToolUseID) {
			out = append(out, ix.ToolUseID)
		}
	}
	return out
}

func (s *Service) pendingInteractionsForSession(machine, session string) []proto.Interaction {
	all := s.pendingInteractions()
	if len(all) == 0 {
		return nil
	}
	var out []proto.Interaction
	for _, ix := range all {
		if ix.MachineID != machine || ix.SessionID != session {
			continue
		}
		if ix.FoldedUnder != "" || ix.FoldedSide != "" {
			continue
		}
		switch ix.Kind {
		case proto.IxQuestion, proto.IxPlan, proto.IxPermission, proto.IxScreen, proto.IxElicitation:
			out = append(out, ix)
		}
	}
	return out
}

func (s *Service) loadSessionStars(ctx context.Context, machine, session string) []saved.Star {
	st := s.store()
	if st == nil {
		return nil
	}
	var doc struct {
		Stars []saved.Star `json:"stars"`
	}
	if _, err := st.Setting(ctx, saved.StarredKey, &doc); err != nil || len(doc.Stars) == 0 {
		return nil
	}
	var out []saved.Star
	for _, star := range doc.Stars {
		if star.Machine != machine || star.Session != session {
			continue
		}
		if proto.PositionalItemID(star.Item) && star.SourceFingerprint == "" {
			continue
		}
		out = append(out, star)
	}
	return out
}

type highlightItemMetaStore interface {
	ConversationItemMeta(ctx context.Context, machine, session, history string, ids []string) (map[string]db.ConversationItemSummary, error)
}

type highlightInteractionsStore interface {
	Interactions(ctx context.Context, machine, session string, limit int) ([]db.InteractionRecord, error)
}

type highlightFeedStore interface {
	Feed(ctx context.Context, conversation string, since time.Time, limit int) ([]db.FeedRow, error)
}

type highlightPlansStore interface {
	TaskPlans(ctx context.Context, conversation string) ([]db.TaskPlanRow, error)
}

// overlayTimelineHighlights merges manager-owned signals (pending confirmations, open task plans,
// pending-review to-dos, starred messages, substantive resolved interactions, and cached background
// importance judgments) onto a highlights=1 UserInputIndex, strips legacy Phase 1 noise marks from
// older nodes during rolling upgrades, and schedules non-blocking on-demand backfill for recent turns.
func (s *Service) overlayTimelineHighlights(ctx context.Context, machine, session string, raw json.RawMessage) json.RawMessage {
	var index proto.UserInputIndex
	if json.Unmarshal(raw, &index) != nil || len(index.Inputs) == 0 {
		return raw
	}

	// 0. Rolling-upgrade sanitization: strip legacy error/interrupted/delivered marks and changed_files
	// emitted by un-upgraded Phase 1 nodes so upgrading Manager alone eliminates process noise.
	for i := range index.Inputs {
		index.Inputs[i].Marks = proto.SanitizeHighlightMarks(index.Inputs[i].Marks)
		index.Inputs[i].ChangedFiles = 0
	}

	pending := s.pendingInteractionsForSession(machine, session)
	openPlans := s.openTaskPlansForSession(ctx, session)
	pendingReviews := s.pendingReviewTodosForSession(session)
	stars := s.loadSessionStars(ctx, machine, session)

	meta := s.loadHighlightItemMeta(ctx, machine, session, index.History, index.Inputs, stars)
	turnTS := make([]time.Time, len(index.Inputs))
	hasTurnTS := false
	for i, pos := range index.Inputs {
		if m, ok := meta[pos.ID]; ok && !m.TS.IsZero() {
			turnTS[i] = m.TS
			hasTurnTS = true
		}
	}

	turnIndexForTime := func(at time.Time, fallbackLast bool) int {
		if len(index.Inputs) == 0 {
			return -1
		}
		if !hasTurnTS || at.IsZero() {
			if fallbackLast {
				return len(index.Inputs) - 1
			}
			return -1
		}
		best := -1
		for i, ts := range turnTS {
			if ts.IsZero() {
				continue
			}
			if !ts.After(at) {
				best = i
			} else {
				break
			}
		}
		if best >= 0 {
			return best
		}
		if fallbackLast {
			return 0
		}
		return -1
	}

	turnIndexForSeq := func(seq int) int {
		if seq <= 0 || len(index.Inputs) == 0 {
			return -1
		}
		i := sort.Search(len(index.Inputs), func(k int) bool { return index.Inputs[k].Seq > seq }) - 1
		if i < 0 {
			return -1
		}
		return i
	}

	addMark := func(idx int, mark string) {
		if idx < 0 || idx >= len(index.Inputs) {
			return
		}
		index.Inputs[idx].Marks = proto.MergeHighlightMarks(index.Inputs[idx].Marks, mark)
	}

	// 1. Starred messages (manual zero-noise layer): exact ID match, durable conversation_items
	// seq mapping, or additive star.Seq mapping for cold non-persisted node sessions.
	if len(stars) > 0 {
		byID := make(map[string]int, len(index.Inputs))
		for i, pos := range index.Inputs {
			byID[pos.ID] = i
		}
		for _, star := range stars {
			positional := proto.PositionalItemID(star.Item)
			m, hasMeta := meta[star.Item]
			if positional {
				// Positional IDs require SourceFingerprint proof (non-empty enforced by loadSessionStars).
				// When durable metadata exists for this item, verify its fingerprint and never fall back
				// to star.Seq on mismatch.
				if hasMeta {
					if m.SourceFingerprint == "" || star.SourceFingerprint != m.SourceFingerprint {
						continue
					}
					if idx, ok := byID[star.Item]; ok {
						addMark(idx, proto.MarkStarred)
					} else if m.Seq > 0 {
						addMark(turnIndexForSeq(m.Seq), proto.MarkStarred)
					}
					continue
				}
				// Cold non-persisted node session (no durable row for this turn in conversation_items):
				// map via additive star.Seq only when the target turn is not backed by durable metadata.
				if star.Seq > 0 {
					if turnIdx := turnIndexForSeq(star.Seq); turnIdx >= 0 {
						if _, turnInDB := meta[index.Inputs[turnIdx].ID]; !turnInDB {
							addMark(turnIdx, proto.MarkStarred)
						}
					}
				}
				continue
			}
			if idx, ok := byID[star.Item]; ok {
				addMark(idx, proto.MarkStarred)
				continue
			}
			if hasMeta && m.Seq > 0 {
				addMark(turnIndexForSeq(m.Seq), proto.MarkStarred)
				continue
			}
			if star.Seq > 0 {
				if turnIdx := turnIndexForSeq(star.Seq); turnIdx >= 0 {
					_, turnInDB := meta[index.Inputs[turnIdx].ID]
					nextInDB := false
					if turnIdx+1 < len(index.Inputs) {
						_, nextInDB = meta[index.Inputs[turnIdx+1].ID]
					}
					// Use additive star.Seq for cold non-persisted node turns, page boundaries, and live tails;
					// skip when both boundaries of the turn are durably persisted and star.Item is absent.
					if !turnInDB || !nextInDB {
						addMark(turnIdx, proto.MarkStarred)
					}
				}
			}
		}
	}

	// 2. Active pending confirmations, open TaskPlans, and pending_review Todos (P0: needs_you).
	alreadyHasNeedsYou := false
	for _, pos := range index.Inputs {
		if slices.Contains(pos.Marks, proto.MarkNeedsYou) {
			alreadyHasNeedsYou = true
			break
		}
	}
	for _, ix := range pending {
		if ix.ToolUseID != "" && alreadyHasNeedsYou {
			continue
		}
		addMark(turnIndexForTime(ix.CreatedAt, true), proto.MarkNeedsYou)
	}
	for _, at := range openPlans {
		addMark(turnIndexForTime(at, true), proto.MarkNeedsYou)
	}
	for _, at := range pendingReviews {
		addMark(turnIndexForTime(at, true), proto.MarkNeedsYou)
	}

	// 3. Historical resolved substantive decision interactions & plan/answered feed items.
	if hasTurnTS {
		if ist, ok := s.store().(highlightInteractionsStore); ok {
			if recs, err := ist.Interactions(ctx, machine, session, 200); err == nil {
				for _, rec := range recs {
					if !isHighlightHistoricalDecision(rec) {
						continue
					}
					addMark(turnIndexForTime(rec.Interaction.CreatedAt, false), proto.MarkDecision)
				}
			}
		}
		if fst, ok := s.store().(highlightFeedStore); ok {
			if rows, err := fst.Feed(ctx, session, time.Time{}, 200); err == nil {
				for _, row := range rows {
					switch row.Kind {
					case "plan", "answered":
						addMark(turnIndexForTime(row.At, false), proto.MarkDecision)
					}
				}
			}
		}
	}

	// 4. Cached background model importance judgments (decision / conclusion) + non-blocking 40-turn backfill.
	if jst, ok := s.store().(timelineTurnJudgmentStore); ok && index.History != "" {
		if judged, err := jst.TimelineTurnJudgments(ctx, wireids.MachineID(machine), wireids.SessionID(session), index.History); err == nil {
			for i, pos := range index.Inputs {
				if row, hit := judged[proto.UserInputItemID(pos.ID)]; hit && row.PromptVersion == timelineImportancePromptVer {
					for _, mark := range filterModelImportanceMarks(row.Marks) {
						addMark(i, mark)
					}
				}
			}
			if s.timelineHighlightsEnabled(ctx) && s.isTimelineImportanceEligible(ctx, machine, session) {
				var tailIDs []proto.UserInputItemID
				for _, pos := range index.Inputs {
					if pos.Origin == "" && pos.ID != "" {
						tailIDs = append(tailIDs, proto.UserInputItemID(pos.ID))
					}
				}
				if len(tailIDs) > timelineImportanceBackfillMax {
					tailIDs = tailIDs[len(tailIDs)-timelineImportanceBackfillMax:]
				}
				var missing []proto.UserInputItemID
				for _, id := range tailIDs {
					if row, hit := judged[id]; !hit || row.PromptVersion != timelineImportancePromptVer {
						missing = append(missing, id)
					}
				}
				if len(missing) > 0 && s.maybeEnqueueTimelineBackfill(ctx, machine, session, index.History, missing) {
					index.HighlightsPending = true
				}
			}
		}
	}

	// 5. Drop non-user turns whose legacy marks were stripped and carry no current importance mark.
	filtered := index.Inputs[:0]
	for _, pos := range index.Inputs {
		if pos.Origin != "" && len(pos.Marks) == 0 {
			continue
		}
		filtered = append(filtered, pos)
	}
	index.Inputs = filtered
	index.Total = len(index.Inputs)

	encoded, err := json.Marshal(index)
	if err != nil {
		return raw
	}
	return encoded
}

func isHighlightHistoricalDecision(rec db.InteractionRecord) bool {
	if rec.Interaction.FoldedUnder != "" || rec.Interaction.FoldedSide != "" {
		return false
	}
	// Tool permission approvals are routine execution grants, not direction decisions.
	if rec.Interaction.Kind == proto.IxPermission {
		return false
	}
	resolved := rec.Status == "resolved" || (rec.Status == "expired" && rec.Resolution != nil && rec.Resolution.Late)
	if !resolved {
		return false
	}
	if res := rec.Resolution; res != nil {
		if res.Remembered || res.Pending {
			return false
		}
		if res.Dismiss {
			switch res.Reason {
			case proto.DismissedWithdrawn, proto.DismissedCleared, proto.DismissedExpired:
				return false
			}
		}
	}
	return true
}

func (s *Service) openTaskPlansForSession(ctx context.Context, session string) []time.Time {
	seen := map[string]bool{}
	var out []time.Time
	s.tasks.mu.Lock()
	for _, p := range s.tasks.plans {
		if p != nil && p.Conversation == session && p.State == "open" {
			seen[p.ID] = true
			out = append(out, p.CreatedAt)
		}
	}
	s.tasks.mu.Unlock()
	if pst, ok := s.store().(highlightPlansStore); ok {
		if rows, err := pst.TaskPlans(ctx, session); err == nil {
			for _, row := range rows {
				if row.State == "open" && !seen[row.ID] {
					seen[row.ID] = true
					out = append(out, row.CreatedAt)
				}
			}
		}
	}
	return out
}

func (s *Service) pendingReviewTodosForSession(session string) []time.Time {
	var out []time.Time
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t == nil || t.DoneAt != nil || t.Origin != session || t.Supervision == nil || t.Supervision.State != reviewPending {
			continue
		}
		at := t.UpdatedAt
		if t.Supervision.PendingSince != nil && !t.Supervision.PendingSince.IsZero() {
			at = *t.Supervision.PendingSince
		} else if !t.Supervision.UpdatedAt.IsZero() {
			at = t.Supervision.UpdatedAt
		}
		out = append(out, at)
	}
	s.todos.mu.RUnlock()
	return out
}

func (s *Service) loadHighlightItemMeta(ctx context.Context, machine, session, history string, inputs []proto.UserInputPosition, stars []saved.Star) map[string]db.ConversationItemSummary {
	st := s.historyDB(ctx)
	if st == nil {
		return nil
	}
	// Resolve logical conversations across their visible segments if present.
	if lst, ok := s.store().(logicalConversationStore); ok {
		if c, err := lst.LogicalConversation(ctx, machine, session); err == nil && c != nil && len(visibleSegments(c)) > 0 {
			return s.loadLogicalHighlightItemMeta(ctx, st, c, inputs, stars)
		}
	}
	return loadPhysicalHighlightItemMeta(ctx, st, machine, session, history, collectMetaIDs(inputs, stars))
}

func (s *Service) loadLogicalHighlightItemMeta(ctx context.Context, st conversationHistoryStore, c *db.LogicalConversation, inputs []proto.UserInputPosition, stars []saved.Star) map[string]db.ConversationItemSummary {
	ids := collectMetaIDs(inputs, stars)
	if len(ids) == 0 {
		return nil
	}
	out := map[string]db.ConversationItemSummary{}
	for _, seg := range visibleSegments(c) {
		h, err := st.ConversationHistory(ctx, seg.MachineID, seg.SessionID)
		if err != nil || h == nil || h.History == "" {
			continue
		}
		var segIDs []string
		rawToPublic := map[string]string{}
		for _, id := range ids {
			segID, itemID, ok := proto.ParseSegmentItemID(id)
			if seg.Ordinal <= 1 {
				if !ok {
					segIDs = append(segIDs, id)
					rawToPublic[id] = id
				}
			} else if ok && segID == seg.ID && seg.ItemID(itemID) == id {
				segIDs = append(segIDs, itemID)
				rawToPublic[itemID] = id
			}
		}
		if len(segIDs) == 0 {
			continue
		}
		found := loadPhysicalHighlightItemMeta(ctx, st, seg.MachineID, seg.SessionID, h.History, segIDs)
		for rawID, summary := range found {
			pubSeq, err := seg.Seq(summary.Seq)
			if err != nil {
				continue
			}
			summary.Seq = pubSeq
			out[rawToPublic[rawID]] = summary
		}
	}
	return out
}

func loadPhysicalHighlightItemMeta(ctx context.Context, st conversationHistoryStore, machine, session, history string, ids []string) map[string]db.ConversationItemSummary {
	if len(ids) == 0 {
		return nil
	}
	if history == "" {
		h, err := st.ConversationHistory(ctx, machine, session)
		if err != nil || h == nil || h.History == "" {
			return nil
		}
		history = h.History
	}
	if ms, ok := st.(highlightItemMetaStore); ok {
		if m, err := ms.ConversationItemMeta(ctx, machine, session, history, ids); err == nil {
			return m
		}
	}
	// Fallback for lightweight in-memory stores in unit tests.
	out := make(map[string]db.ConversationItemSummary, len(ids))
	for _, id := range ids {
		row, err := st.ConversationItem(ctx, machine, session, history, id)
		if err == nil && row != nil {
			out[id] = db.ConversationItemSummary{
				Seq:               row.Item.Seq,
				TS:                row.Item.TS,
				SourceFingerprint: row.Item.SourceFingerprint,
			}
		}
	}
	return out
}

func collectMetaIDs(inputs []proto.UserInputPosition, stars []saved.Star) []string {
	seen := make(map[string]bool, len(inputs)+len(stars))
	out := make([]string, 0, len(inputs)+len(stars))
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, pos := range inputs {
		add(pos.ID)
	}
	for _, star := range stars {
		add(star.Item)
	}
	return out
}
