package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/conversationtopics/conversationtopicsadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	conversationTopicHistoryPages       = 8
	conversationTopicPageSize           = 200
	conversationTopicInputRunes         = 24000
	conversationTopicItemRunes          = 2000
	conversationTopicSendResultRunes    = 300
	conversationTopicMaxTokens          = 4000
	conversationTopicContinuationPasses = 8
	conversationTopicErrorBackoffBase   = 30 * time.Second
	conversationTopicErrorBackoffMax    = 15 * time.Minute
)

type conversationTopicJSONModel interface {
	JSONRequest(context.Context, ai.Request, any) error
}

type conversationTopicBackoff struct {
	signature string
	failures  int
	until     time.Time
}

type conversationTopicWorkerBook struct {
	mu      sync.Mutex
	now     func() time.Time
	running map[string]bool
	dirty   map[string]bool
	force   map[string]bool
	backoff map[string]conversationTopicBackoff
}

type conversationTopicJob struct {
	machine string
	id      string
	force   bool
}

func conversationTopicJobKey(key db.AssistantConversationTopicKey) string {
	return key.MachineID + "\x00" + key.LogicalConversationID
}

func (s *Service) conversationTopicsNow() time.Time {
	b := &s.conversationTopicWorkers
	b.mu.Lock()
	nowFn := b.now
	b.mu.Unlock()
	if nowFn != nil {
		return nowFn()
	}
	return time.Now()
}

func conversationTopicBackoffDelay(failures int) time.Duration {
	if failures <= 1 {
		return conversationTopicErrorBackoffBase
	}
	delay := conversationTopicErrorBackoffBase
	for i := 1; i < failures && delay < conversationTopicErrorBackoffMax; i++ {
		delay *= 2
		if delay > conversationTopicErrorBackoffMax {
			return conversationTopicErrorBackoffMax
		}
	}
	return delay
}

func conversationTopicFailureSignature(resolved conversationTopicResolved, snapshot *db.AssistantConversationTopicSnapshot) string {
	coveredSeq, coveredID := 0, ""
	if snapshot != nil {
		coveredSeq = snapshot.Board.CoveredThroughSeq
		coveredID = snapshot.Board.CoveredThroughItemID
	}
	return fmt.Sprintf("%s\x00%d\x00%d\x00%d\x00%s",
		resolved.logical.History, resolved.logical.Epoch, resolved.logical.ProjectionVersion, coveredSeq, coveredID)
}

func (s *Service) conversationTopicsBackoffActive(key db.AssistantConversationTopicKey, signature string, snapshot *db.AssistantConversationTopicSnapshot, force bool) bool {
	jobKey := conversationTopicJobKey(key)
	b := &s.conversationTopicWorkers
	if force {
		b.mu.Lock()
		delete(b.backoff, jobKey)
		b.mu.Unlock()
		return false
	}
	if snapshot == nil || snapshot.Board.Freshness != "error" {
		return false
	}
	now := s.conversationTopicsNow()
	b.mu.Lock()
	entry, ok := b.backoff[jobKey]
	b.mu.Unlock()
	return ok && entry.failures > 0 && entry.signature == signature && now.Before(entry.until)
}

func (s *Service) conversationTopicsRecordError(key db.AssistantConversationTopicKey, signature string) time.Duration {
	jobKey := conversationTopicJobKey(key)
	now := s.conversationTopicsNow()
	b := &s.conversationTopicWorkers
	b.mu.Lock()
	if b.backoff == nil {
		b.backoff = map[string]conversationTopicBackoff{}
	}
	entry := b.backoff[jobKey]
	if entry.signature == signature {
		entry.failures++
	} else {
		entry.signature = signature
		entry.failures = 1
	}
	delay := conversationTopicBackoffDelay(entry.failures)
	entry.until = now.Add(delay)
	b.backoff[jobKey] = entry
	b.mu.Unlock()
	return delay
}

func (s *Service) conversationTopicsClearBackoff(key db.AssistantConversationTopicKey) {
	jobKey := conversationTopicJobKey(key)
	b := &s.conversationTopicWorkers
	b.mu.Lock()
	delete(b.backoff, jobKey)
	b.mu.Unlock()
}

func (s *Service) scheduleConversationTopics(resolved conversationTopicResolved) {
	s.enqueueConversationTopicJob(conversationTopicJob{machine: resolved.key.MachineID, id: resolved.key.LogicalConversationID})
}

func (s *Service) refreshConversationTopics(resolved conversationTopicResolved) {
	s.conversationTopicsClearBackoff(resolved.key)
	s.enqueueConversationTopicJob(conversationTopicJob{machine: resolved.key.MachineID, id: resolved.key.LogicalConversationID, force: true})
}

func (s *Service) enqueueConversationTopicJob(job conversationTopicJob) {
	key := job.machine + "\x00" + job.id
	b := &s.conversationTopicWorkers
	b.mu.Lock()
	if b.running[key] {
		b.dirty[key] = true
		if job.force {
			if b.force == nil {
				b.force = map[string]bool{}
			}
			b.force[key] = true
		}
		b.mu.Unlock()
		return
	}
	if b.running == nil {
		b.running = map[string]bool{}
	}
	if b.dirty == nil {
		b.dirty = map[string]bool{}
	}
	if b.force == nil {
		b.force = map[string]bool{}
	}
	b.running[key] = true
	b.mu.Unlock()
	go s.runConversationTopicJob(job)
}

func (s *Service) conversationTopicsDirty(key db.AssistantConversationTopicKey) {
	id := conversationTopicJobKey(key)
	b := &s.conversationTopicWorkers
	b.mu.Lock()
	if b.running[id] {
		b.dirty[id] = true
	}
	b.mu.Unlock()
}

func (s *Service) runConversationTopicJob(job conversationTopicJob) {
	key := job.machine + "\x00" + job.id
	force := job.force
	continuations := 0
	for {
		if runCtx := s.runCtx(); runCtx.Err() != nil {
			b := &s.conversationTopicWorkers
			b.mu.Lock()
			delete(b.running, key)
			delete(b.dirty, key)
			delete(b.force, key)
			b.mu.Unlock()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		resolved, err := s.resolveConversationTopics(ctx, job.machine, job.id)
		continued := false
		if err == nil {
			continued, err = s.organizeConversationTopicsWithOptions(ctx, resolved, force)
		}
		cancel()
		if err != nil && !errors.Is(err, context.Canceled) {
			s.logf("conversation topics: organization attempt did not commit for %s: %v", short(job.id), err)
		}
		b := &s.conversationTopicWorkers
		b.mu.Lock()
		if b.dirty[key] {
			delete(b.dirty, key)
			force = b.force[key]
			delete(b.force, key)
			continuations = 0
			b.mu.Unlock()
			continue
		}
		if err == nil && continued && continuations < conversationTopicContinuationPasses {
			continuations++
			force = false
			b.mu.Unlock()
			continue
		}
		delete(b.running, key)
		delete(b.force, key)
		b.mu.Unlock()
		return
	}
}

func (s *Service) conversationTopicsTurnSettled(ctx context.Context, machine, sid string) {
	if !s.historyEligible(ctx, machine, sid) {
		return
	}
	resolved, err := s.resolveConversationTopicsEnsuringLogical(ctx, machine, sid)
	if err != nil {
		s.logf("conversation topics: skip %s on %s: %v", short(sid), short(machine), err)
		return
	}
	s.scheduleConversationTopics(resolved)
}

type conversationTopicMaterial struct {
	ItemID string `json:"item_id"`
	Seq    int    `json:"seq"`
	Role   string `json:"role"`
	Kind   string `json:"kind"`
	Text   string `json:"text"`
}

type conversationTopicHistory struct {
	items       []proto.Item
	materials   []conversationTopicMaterial
	throughID   string
	throughSeq  int
	previousSeq int
	incomplete  bool
	hasMoreTail bool
}

func conversationTopicClip(raw string, limit int) (string, bool) {
	if utf8.RuneCountInString(raw) <= limit {
		return raw, false
	}
	runes := []rune(raw)
	return string(runes[:limit]), true
}

func conversationTopicMaterials(items []proto.Item) ([]conversationTopicMaterial, bool, int) {
	if len(items) == 0 || transcript.CompletedSilentSupervisionRound(items) {
		return nil, false, 0
	}
	toolResults := map[string]proto.Item{}
	for _, item := range items {
		if item.Kind == proto.KindToolResult && item.ToolUseID != "" && (item.Stored == nil || item.Stored.Complete) {
			toolResults[item.ToolUseID] = item
		}
	}
	out := []conversationTopicMaterial{}
	used, truncated, budgetCutoff := 0, false, 0
	for _, item := range items {
		if item.Stored != nil && !item.Stored.Complete {
			truncated = true
			continue
		}
		var role, kind, text string
		switch item.Kind {
		case proto.KindText:
			if item.Role != "user" && item.Role != "assistant" {
				continue
			}
			role, kind = item.Role, item.Kind
			text = strings.TrimSpace(transcript.StripInjected(item.Text))
		case proto.KindToolUse:
			role, kind = "assistant", item.Kind
			input, clipped := conversationTopicClip(string(item.ToolInput), 500)
			truncated = truncated || clipped
			text = strings.TrimSpace(item.ToolName + " " + input)
			if conversationSendTool(item.ToolName) && item.ToolUseID != "" {
				if res, ok := toolResults[item.ToolUseID]; ok {
					resText := strings.TrimSpace(res.Text)
					if resText != "" {
						resText, resClipped := conversationTopicClip(resText, conversationTopicSendResultRunes)
						truncated = truncated || resClipped
						if res.IsError {
							text += "\nresult(error): " + resText
						} else {
							text += "\nresult: " + resText
						}
					}
				}
			}
		default:
			continue
		}
		if text == "" {
			continue
		}
		text, clipped := conversationTopicClip(text, conversationTopicItemRunes)
		truncated = truncated || clipped || item.FullSize > len(item.Text)
		if used+utf8.RuneCountInString(text) > conversationTopicInputRunes {
			truncated = true
			budgetCutoff = item.Seq
			break
		}
		used += utf8.RuneCountInString(text)
		out = append(out, conversationTopicMaterial{ItemID: item.ID, Seq: item.Seq, Role: role, Kind: kind, Text: text})
	}
	return out, truncated, budgetCutoff
}

func (h *conversationTopicHistory) excludeFrom(seq int, previousID string, previousSeq int) {
	h.throughID, h.throughSeq = previousID, previousSeq
	items := make([]proto.Item, 0, len(h.items))
	materials := make([]conversationTopicMaterial, 0, len(h.materials))
	for _, item := range h.items {
		if item.Seq >= seq {
			continue
		}
		items = append(items, item)
		if item.Seq > h.throughSeq {
			h.throughID, h.throughSeq = item.ID, item.Seq
		}
	}
	for _, material := range h.materials {
		if material.Seq < seq {
			materials = append(materials, material)
		}
	}
	h.items, h.materials = items, materials
}

func (s *Service) conversationTopicAnchorIntact(ctx context.Context, resolved conversationTopicResolved, seq int, itemID string) (bool, error) {
	if seq <= 0 || itemID == "" {
		return false, nil
	}
	from, through := seq, seq
	anchor, err := s.logicalHistoryPage(ctx, resolved.store, resolved.logical, historyParams{
		SessionID: resolved.logical.SessionID, From: &from, Through: &through, LazyImages: true,
	})
	if err != nil {
		return false, err
	}
	if anchor.Partial || anchor.ToSeq == nil || *anchor.ToSeq < seq {
		return false, nil
	}
	for _, item := range anchor.Items {
		if item.Seq == seq && item.ID == itemID {
			return true, nil
		}
	}
	return false, nil
}

func (s *Service) readConversationTopicHistory(ctx context.Context, resolved conversationTopicResolved,
	snapshot *db.AssistantConversationTopicSnapshot) (conversationTopicHistory, error) {
	return s.readConversationTopicHistoryResolved(ctx, &resolved, snapshot)
}

func (s *Service) readConversationTopicHistoryResolved(ctx context.Context, resolved *conversationTopicResolved,
	snapshot *db.AssistantConversationTopicSnapshot) (conversationTopicHistory, error) {
	var out conversationTopicHistory
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		out, err = s.readConversationTopicHistoryOnce(ctx, *resolved, snapshot)
		if !errors.Is(err, db.ErrConversationHistoryChanged) || attempt == 2 {
			return out, err
		}
		latest, reloadErr := resolved.store.LogicalConversation(ctx, resolved.logical.MachineID, resolved.logical.SessionID)
		if reloadErr != nil {
			return out, reloadErr
		}
		if latest == nil || latest.Deleted {
			return out, db.ErrConversationDeleted
		}
		resolved.logical = latest
	}
	return out, err
}

func (s *Service) readConversationTopicHistoryOnce(ctx context.Context, resolved conversationTopicResolved,
	snapshot *db.AssistantConversationTopicSnapshot) (conversationTopicHistory, error) {
	out := conversationTopicHistory{}
	after := 0
	if snapshot != nil && snapshot.Board.CoveredThroughSeq > 0 && snapshot.Board.CoveredThroughItemID != "" {
		sameGeneration := snapshot.Board.History == resolved.logical.History &&
			snapshot.Board.Epoch == resolved.logical.Epoch &&
			snapshot.Board.ProjectionVersion == resolved.logical.ProjectionVersion
		if sameGeneration {
			after = snapshot.Board.CoveredThroughSeq
			out.throughID = snapshot.Board.CoveredThroughItemID
			out.throughSeq = after
		} else {
			intact, err := s.conversationTopicAnchorIntact(ctx, resolved, snapshot.Board.CoveredThroughSeq, snapshot.Board.CoveredThroughItemID)
			if err != nil {
				return out, err
			}
			if intact {
				after = snapshot.Board.CoveredThroughSeq
				out.throughID = snapshot.Board.CoveredThroughItemID
				out.throughSeq = after
			}
		}
	}
	previousID, previousSeq := out.throughID, out.throughSeq
	out.previousSeq = previousSeq
	for pageIndex := 0; pageIndex < conversationTopicHistoryPages; pageIndex++ {
		cursor := after
		page, err := s.logicalHistoryPage(ctx, resolved.store, resolved.logical, historyParams{
			SessionID: resolved.logical.SessionID, After: &cursor, Limit: conversationTopicPageSize, LazyImages: true,
		})
		if err != nil {
			return out, err
		}
		out.incomplete = out.incomplete || page.Partial
		out.items = append(out.items, page.Items...)
		for _, item := range page.Items {
			if item.Seq > out.throughSeq {
				out.throughID, out.throughSeq = item.ID, item.Seq
			}
		}
		next := after
		if page.ToSeq != nil {
			next = *page.ToSeq
		}
		if !page.MoreAfter {
			break
		}
		if next <= after || pageIndex == conversationTopicHistoryPages-1 {
			out.incomplete = true
			if next > after {
				out.hasMoreTail = true
			}
			break
		}
		after = next
	}
	materials, clipped, budgetCutoff := conversationTopicMaterials(out.items)
	out.materials = materials
	out.incomplete = out.incomplete || clipped
	if budgetCutoff > 0 {
		// Only the prefix actually offered to the model advances the cursor. The excluded tail is read again next time.
		out.hasMoreTail = true
		out.excludeFrom(budgetCutoff, previousID, previousSeq)
	}
	return out, nil
}

type conversationTopicModelInput struct {
	Current []conversationTopicModelTopic `json:"current_topics"`
	New     []conversationTopicMaterial   `json:"new_history"`
}

type conversationTopicModelTopic struct {
	ID                   string `json:"id"`
	Title                string `json:"title"`
	Status               string `json:"status"`
	Resolution           string `json:"resolution,omitempty"`
	TodoID               string `json:"todo_id,omitempty"`
	TargetConversationID string `json:"target_conversation_id,omitempty"`
	SourceItemID         string `json:"source_item_id,omitempty"`
	UserOverride         bool   `json:"user_override"`
}

type conversationTopicModelResult struct {
	Goal   string                        `json:"goal"`
	Topics []conversationTopicModelTopic `json:"topics"`
}

func conversationTopicModelRows(rows []db.AssistantConversationTopicRow) []conversationTopicModelTopic {
	out := []conversationTopicModelTopic{}
	for _, row := range rows {
		if row.DeletedAt != nil {
			continue
		}
		out = append(out, conversationTopicModelTopic{ID: row.ID, Title: row.Title, Status: row.Status, Resolution: row.Resolution,
			TodoID: row.TodoID, TargetConversationID: row.TargetConversationID, SourceItemID: row.SourceItemID, UserOverride: row.UserOverride})
	}
	return out
}

func conversationTopicDeterministicID(conversation, source, title string) string {
	digest := sha256.Sum256([]byte(conversation + "\x00" + source + "\x00" + strings.TrimSpace(title)))
	return "topic_" + hex.EncodeToString(digest[:8])
}

func conversationTopicModelFailure(err error) assistantwire.ConversationTopicFailure {
	if errors.Is(err, ai.ErrTruncated) {
		return assistantwire.ConversationTopicModelTruncated
	}
	return assistantwire.ConversationTopicModelError
}

func (s *Service) conversationTopicModel() conversationTopicJSONModel {
	if s.conversationTopicJSON != nil {
		return s.conversationTopicJSON
	}
	return s.purposeModel("kb")
}

func (s *Service) organizeConversationTopics(ctx context.Context, resolved conversationTopicResolved) error {
	_, err := s.organizeConversationTopicsWithOptions(ctx, resolved, false)
	return err
}

func (s *Service) organizeConversationTopicsWithOptions(ctx context.Context, resolved conversationTopicResolved, force bool) (bool, error) {
	snapshot, err := resolved.store.AssistantConversationTopics(ctx, resolved.key)
	if err != nil {
		return false, err
	}
	if s.conversationTopicsBackoffActive(resolved.key, conversationTopicFailureSignature(resolved, snapshot), snapshot, force) {
		return false, nil
	}
	history, err := s.readConversationTopicHistoryResolved(ctx, &resolved, snapshot)
	if err != nil {
		return false, s.commitConversationTopicFailure(ctx, resolved, snapshot, assistantwire.ConversationTopicReadHistoryFailed, err)
	}
	if s.conversationTopicsBackoffActive(resolved.key, conversationTopicFailureSignature(resolved, snapshot), snapshot, force) {
		return false, nil
	}
	if len(history.items) == 0 && snapshot == nil {
		return false, nil
	}
	if len(history.items) == 0 && snapshot != nil && snapshot.Board.Freshness == "fresh" &&
		snapshot.Board.History == resolved.logical.History && snapshot.Board.Epoch == resolved.logical.Epoch &&
		snapshot.Board.ProjectionVersion == resolved.logical.ProjectionVersion {
		return false, nil
	}
	if len(history.materials) == 0 && snapshot == nil {
		return false, nil // greetings and silent supervision do not create an empty board
	}
	expected := int64(0)
	goal := ""
	var current []db.AssistantConversationTopicRow
	if snapshot != nil {
		expected, goal, current = snapshot.Board.Version, snapshot.Board.Goal, snapshot.Topics
	}
	proposed := []db.AssistantConversationTopicRow{}
	if len(history.materials) > 0 {
		input, err := json.Marshal(conversationTopicModelInput{Current: conversationTopicModelRows(current), New: history.materials})
		if err != nil {
			return false, err
		}
		var result conversationTopicModelResult
		system := prompts.RenderConversationTopicOrganization(prompts.ConversationTopicOrganization{Language: answerLanguage(s.hello(ctx).Locale)})
		req := ai.Request{
			System:          system,
			Messages:        []ai.Message{{Role: ai.RoleUser, Content: string(input)}},
			MaxTokens:       conversationTopicMaxTokens,
			DisableThinking: true,
			BoundOutput:     true,
		}
		if err := s.conversationTopicModel().JSONRequest(ctx, req, &result); err != nil {
			return false, s.commitConversationTopicFailure(ctx, resolved, snapshot, conversationTopicModelFailure(err), err)
		}
		if strings.TrimSpace(result.Goal) != "" {
			goal = strings.TrimSpace(result.Goal)
		}
		if snapshot == nil && len(result.Topics) == 0 {
			return false, nil
		}
		sourceIDs := map[string]bool{}
		for _, item := range history.items {
			sourceIDs[item.ID] = true
		}
		currentSources := map[string]string{}
		for _, row := range current {
			currentSources[row.ID] = row.SourceItemID
		}
		now := time.Now().UTC()
		for _, candidate := range result.Topics {
			if candidate.ID == "" && candidate.SourceItemID != "" {
				for _, existing := range current {
					if existing.SourceItemID == candidate.SourceItemID {
						candidate.ID = existing.ID
						break
					}
				}
			}
			if candidate.ID == "" {
				candidate.ID = conversationTopicDeterministicID(resolved.key.LogicalConversationID, candidate.SourceItemID, candidate.Title)
			}
			if candidate.SourceItemID == "" {
				candidate.SourceItemID = currentSources[candidate.ID]
			}
			if candidate.SourceItemID == "" || !sourceIDs[candidate.SourceItemID] && currentSources[candidate.ID] != candidate.SourceItemID {
				return false, s.commitConversationTopicFailure(ctx, resolved, snapshot, assistantwire.ConversationTopicInvalidSource,
					fmt.Errorf("topic %q referenced unknown source_item_id %q", candidate.ID, candidate.SourceItemID))
			}
			if candidate.Status == "" {
				candidate.Status = "needs_action"
			}
			targetID := s.normalizeConversationTopicTarget(ctx, resolved, candidate.TargetConversationID, candidate.SourceItemID, history.items)
			proposed = append(proposed, db.AssistantConversationTopicRow{LogicalConversationID: resolved.key.LogicalConversationID,
				ID: candidate.ID, Title: candidate.Title, Status: candidate.Status, Resolution: candidate.Resolution,
				TodoID: candidate.TodoID, TargetConversationID: targetID, SourceItemID: candidate.SourceItemID, UpdatedAt: now})
		}
	}
	evidence := map[string]string{}
	for _, candidate := range proposed {
		evidence[candidate.ID] = s.conversationTopicProofFromItems(ctx, resolved, snapshot, candidate, history.items)
	}
	merged, err := reconcileConversationTopics(current, proposed, evidence)
	if err != nil {
		return false, s.commitConversationTopicFailure(ctx, resolved, snapshot, assistantwire.ConversationTopicReconcileFailed, err)
	}
	freshness, err := conversationtopicsadapt.OrganizationFreshness("complete")
	if history.throughID == "" || history.throughSeq <= 0 {
		freshness, err = conversationtopicsadapt.OrganizationFreshness("incomplete")
	} else if history.incomplete {
		freshness, err = conversationtopicsadapt.OrganizationFreshness("incomplete")
	}
	if err != nil {
		return false, err
	}
	now := time.Now().UTC()
	board := db.AssistantConversationTopicBoardRow{LogicalConversationID: resolved.key.LogicalConversationID,
		MachineID: resolved.key.MachineID, Space: resolved.key.Space, Goal: goal, CoveredThroughItemID: history.throughID,
		CoveredThroughSeq: history.throughSeq, History: resolved.logical.History, Epoch: resolved.logical.Epoch,
		ProjectionVersion: resolved.logical.ProjectionVersion, Freshness: freshness.Freshness, UpdatedAt: now}
	if err := conversationtopicsadapt.AutomaticBoard(conversationtopicsadapt.Record{MachineID: board.MachineID, Space: board.Space,
		LogicalConversationID: board.LogicalConversationID, Goal: board.Goal, CoveredThroughItemID: board.CoveredThroughItemID,
		CoveredThroughSeq: board.CoveredThroughSeq, History: board.History, Epoch: board.Epoch, ProjectionVersion: board.ProjectionVersion,
		Freshness: board.Freshness, UpdatedAt: board.UpdatedAt}); err != nil {
		return false, s.commitConversationTopicFailure(ctx, resolved, snapshot, assistantwire.ConversationTopicBoardInvalid, err)
	}
	updated, err := resolved.store.ApplyAssistantConversationTopicsAutomatic(ctx, resolved.key, expected, board, merged)
	if errors.Is(err, db.ErrAssistantConversationTopicVersion) {
		s.conversationTopicsDirty(resolved.key)
		return false, nil
	}
	if err != nil {
		return false, err
	}
	s.conversationTopicsClearBackoff(resolved.key)
	s.conversationTopicsChanged(resolved.key, updated.Board.Version)
	return freshness.Freshness == "incomplete" && history.hasMoreTail && history.throughSeq > history.previousSeq, nil
}

func (s *Service) commitConversationTopicFailure(ctx context.Context, resolved conversationTopicResolved,
	snapshot *db.AssistantConversationTopicSnapshot, code assistantwire.ConversationTopicFailure, cause error) error {
	if code == "" {
		code = assistantwire.ConversationTopicOrganizationFailed
	}
	delay := s.conversationTopicsRecordError(resolved.key, conversationTopicFailureSignature(resolved, snapshot))
	s.logf("conversation topics: %s failed for %s (backoff %s): %v", code, short(resolved.key.LogicalConversationID), delay, cause)
	expected := int64(0)
	board := db.AssistantConversationTopicBoardRow{LogicalConversationID: resolved.key.LogicalConversationID,
		MachineID: resolved.key.MachineID, Space: resolved.key.Space, History: resolved.logical.History,
		Epoch: resolved.logical.Epoch, ProjectionVersion: resolved.logical.ProjectionVersion,
		Freshness: "error", LastError: string(code), UpdatedAt: time.Now().UTC()}
	if snapshot != nil {
		expected = snapshot.Board.Version
		board.Goal = snapshot.Board.Goal
		board.CoveredThroughItemID = snapshot.Board.CoveredThroughItemID
		board.CoveredThroughSeq = snapshot.Board.CoveredThroughSeq
		board.History = snapshot.Board.History
		board.Epoch = snapshot.Board.Epoch
		board.ProjectionVersion = snapshot.Board.ProjectionVersion
	}
	updated, err := resolved.store.ApplyAssistantConversationTopicsAutomatic(ctx, resolved.key, expected, board, nil)
	if errors.Is(err, db.ErrAssistantConversationTopicVersion) {
		s.conversationTopicsDirty(resolved.key)
		return nil
	}
	if err == nil {
		s.conversationTopicsChanged(resolved.key, updated.Board.Version)
	}
	return err
}
