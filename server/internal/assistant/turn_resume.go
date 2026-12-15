package assistant

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	turnResumeScanEvery = 15 * time.Second
	turnResumeMinAge    = 8 * time.Second
	turnResumeClaimTTL  = 2 * time.Minute
	turnResumeBatch     = 50
)

// turnResumeLoop is active-only and deliberately slow: a live model request is
// reported running by assistant.execution and is never claimed. The durable
// ledger prevents overlapping managers from sending the same continuation.
func (s *Service) turnResumeLoop(ctx context.Context) {
	if s.turnLedger() == nil {
		return
	}
	started := time.Now()
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if !s.hello(ctx).Assistant.Standby {
			s.turnResumeSweep(ctx, started)
		}
		timer.Reset(turnResumeScanEvery)
	}
}

func (s *Service) turnResumeSweep(ctx context.Context, started time.Time) {
	ledger := s.turnLedger()
	if ledger == nil || ctx.Err() != nil {
		return
	}
	rows, err := ledger.RecoverableTurns(ctx, "", "", turnResumeBatch)
	if err != nil {
		s.logf("turn resume: scan: %v", err)
		return
	}
	for i := range rows {
		if ctx.Err() != nil {
			return
		}
		t := rows[i]
		// This startup worker only recovers inputs admitted by an earlier manager
		// incarnation. A normal empty answer from the current process belongs to
		// the existing missing-reply path, not a restart recovery.
		if t.CreatedAt.After(started) {
			continue
		}
		if time.Since(t.UpdatedAt) < turnResumeMinAge {
			continue
		}
		s.recoverOneTurn(ctx, t)
	}
}

type turnResumePage struct {
	Items   []proto.Item `json:"items"`
	HasMore bool         `json:"has_more"`
}

// turnResumeScopePages bounds how many exchange pages the recovery reads to find the owner's
// interrupted input after Persona-generated rounds (supervisor reports, context snapshots) that
// were inserted after the kill.
const turnResumeScopePages = 6

// fetchTurnResumeScope reads exchange pages from the tail until the owner's delivery id (or its
// hash-verified text) is in scope or the page history is exhausted. A single turns:1 page can be
// entirely an inserted supervisor round and hide the interrupted owner turn.
func (s *Service) fetchTurnResumeScope(ctx context.Context, machineID, physicalSession string) ([]proto.Item, bool, bool) {
	var merged []proto.Item
	seenID := map[string]bool{}
	beforeSeq := 0
	for range turnResumeScopePages {
		params := map[string]any{
			"session_id": physicalSession, "turns": 3, "lazy_images": true, "fold_work": false,
		}
		if beforeSeq > 0 {
			params["before_seq"] = beforeSeq
		}
		raw, err := s.logicalPhysical(readOnlyPhysical(ctx), machineID, DeviceSessionItems, params)
		if err != nil {
			return nil, false, false
		}
		var page turnResumePage
		if json.Unmarshal(raw, &page) != nil || len(page.Items) == 0 {
			return nil, false, false
		}
		for _, it := range page.Items {
			key := it.ID
			if key == "" {
				key = fmt.Sprintf("%d:%s:%s", it.Seq, it.Kind, it.ToolUseID)
			}
			if seenID[key] {
				continue
			}
			seenID[key] = true
			merged = append(merged, it)
		}
		if !page.HasMore {
			sort.SliceStable(merged, func(i, j int) bool { return merged[i].Seq < merged[j].Seq })
			return merged, false, true
		}
		oldest := page.Items[0].Seq
		if oldest <= 0 || (beforeSeq > 0 && oldest >= beforeSeq) {
			sort.SliceStable(merged, func(i, j int) bool { return merged[i].Seq < merged[j].Seq })
			return merged, true, true
		}
		beforeSeq = oldest
	}
	sort.SliceStable(merged, func(i, j int) bool { return merged[i].Seq < merged[j].Seq })
	return merged, true, true
}

func (s *Service) recoverOneTurn(ctx context.Context, t db.TurnExecution) {
	ledger := s.turnLedger()
	if ledger == nil {
		return
	}
	st, ok := s.store().(logicalConversationStore)
	if !ok {
		return
	}
	c, err := st.LogicalConversation(ctx, t.Machine, t.Session)
	if err != nil || c == nil || c.Deleted || c.Epoch != t.Epoch {
		return
	}
	if ownerGen, stopGen, latest, cerr := ledger.ConversationTurnControls(ctx, t.Machine, t.Session); cerr == nil {
		if latest != t.ClientMsgID || ownerGen != t.OwnerGeneration {
			_, _ = ledger.FinishTurnExecution(ctx, t.Machine, t.Session, t.ClientMsgID, t.ClaimToken, db.TurnCancelled, db.TurnClaimNewInput)
			return
		}
		if stopGen != t.StopGeneration {
			_, _ = ledger.FinishTurnExecution(ctx, t.Machine, t.Session, t.ClientMsgID, t.ClaimToken, db.TurnCancelled, db.TurnClaimStop)
			return
		}
	} else {
		return
	}
	active, ok := c.Active()
	if !ok || active.ID != t.SegmentID || active.MachineID != t.SegmentMachine || active.SessionID != t.SegmentSession {
		_, _ = ledger.FinishTurnExecution(ctx, t.Machine, t.Session, t.ClientMsgID, t.ClaimToken, db.TurnCancelled, db.TurnClaimEpoch)
		return
	}
	if len(t.ConfigFingerprint) == 32 && string(t.ConfigFingerprint) != string(turnConfigFingerprint(c)) {
		s.turnManual(ctx, t, "execution configuration changed since the interrupted turn")
		return
	}
	if active.Engine != "claude" && active.Launcher != "claude" {
		s.turnManual(ctx, t, "only Claude transcripts are supported")
		return
	}
	var execution proto.AssistantExecution
	raw, err := s.logicalPhysical(readOnlyPhysical(ctx), active.MachineID, "assistant.execution", map[string]any{"session_id": active.SessionID})
	if err != nil || json.Unmarshal(raw, &execution) != nil {
		return // unknown liveness: do not start a second runtime
	}
	if t.State != db.TurnResuming {
		switch execution.State {
		case proto.ExecutionRunning, proto.ExecutionStarting, proto.ExecutionUnknown:
			return
		case proto.ExecutionStopped, proto.ExecutionOffline:
		default:
			return
		}
	}
	pageItems, hasMore, pageOK := s.fetchTurnResumeScope(ctx, active.MachineID, active.SessionID)
	if !pageOK {
		return
	}
	var boundary transcript.TurnResumeBoundary
	var reason transcript.TurnResumeReason
	if t.State == db.TurnResuming {
		boundary, reason = transcript.AssessTurnResumeSettled(pageItems, t.ClientMsgID, int(t.CheckpointSeq), t.OwnerTextHash)
	} else {
		boundary, reason = transcript.AssessTurnResume(pageItems, hasMore, t.ClientMsgID, t.OwnerTextHash)
	}
	switch reason {
	case transcript.TurnResumeAlreadyAnswered:
		_, _ = ledger.FinishTurnExecution(ctx, t.Machine, t.Session, t.ClientMsgID, t.ClaimToken, db.TurnDone, "final answer observed")
		return
	case transcript.TurnResumeNewInput:
		_, _ = ledger.FinishTurnExecution(ctx, t.Machine, t.Session, t.ClientMsgID, "", db.TurnCancelled, string(reason))
		return
	case transcript.TurnResumeEligible:
		if t.State == db.TurnResuming {
			if time.Since(t.UpdatedAt) > 30*time.Second {
				s.turnManual(ctx, t, "continuation ended without a final answer")
			}
			return
		}
	case transcript.TurnResumeUnsafeTool,
		transcript.TurnResumeNoOwner, transcript.TurnResumeBadBoundary, transcript.TurnResumeStopped:
		s.turnManual(ctx, t, string(reason))
		return
	default:
		return // truncated/cut page or an unclassified state: retry on the next scan, do not burn the budget
	}
	if boundary.LastItemID() == "" || boundary.LastSeq() <= 0 {
		s.turnManual(ctx, t, "missing checkpoint identity")
		return
	}
	publicLastItemID := active.ItemID(boundary.LastItemID())
	ref := fmt.Sprintf("%s#%d", publicLastItemID, boundary.LastSeq())
	changed, err := ledger.MarkTurnCheckpoint(ctx, t, int64(boundary.LastSeq()), ref, db.TurnRecoverable, "")
	if err != nil || !changed {
		return
	}
	t.CheckpointSeq, t.CheckpointRef, t.State = int64(boundary.LastSeq()), ref, db.TurnRecoverable
	ownerGen, stopGen, latest, err := ledger.ConversationTurnControls(ctx, t.Machine, t.Session)
	if err != nil || latest != t.ClientMsgID {
		return
	}
	fence := db.TurnResumeFence{
		Machine: t.Machine, Session: t.Session, ClientMsgID: t.ClientMsgID,
		Epoch: t.Epoch, SegmentID: t.SegmentID, SegmentMachine: t.SegmentMachine, SegmentSession: t.SegmentSession, OwnerGeneration: ownerGen,
		StopGeneration: stopGen, CheckpointSeq: t.CheckpointSeq, CheckpointRef: ref,
	}
	token := randomTurnToken()
	claim, err := ledger.ClaimTurnResume(ctx, fence, token, turnResumeClaimTTL)
	if err != nil || claim == nil || claim.Reason != db.TurnClaimOK {
		return
	}
	ctx = context.WithValue(ctx, turnResumeDispatchKey{}, &turnResumeDispatch{fence: fence, token: token})
	dangling := make([]prompts.AssistantAnswerAgainDangling, 0, len(boundary.DanglingCalls()))
	for _, call := range boundary.DanglingCalls() {
		dangling = append(dangling, prompts.AssistantAnswerAgainDangling{Name: call.Name(), Summary: call.Summary()})
	}
	resumeText := prompts.RenderAssistantAnswerAgain(prompts.AssistantAnswerAgain{
		Language:    s.lang(ctx).Name(),
		Interrupted: true,
		Dangling:    dangling,
	})
	params := map[string]any{
		"session_id":          t.Session,
		"text":                resumeText,
		"is_main":             false,
		"answer_again_after":  publicLastItemID,
		"owner_client_msg_id": t.ClientMsgID,
		"owner_text_hash":     t.OwnerTextHash,
		"checkpoint_seq":      boundary.LastSeq(),
		"claim_token":         token,
		"once_id":             "turn-resume-" + token,
		"resume_kind":         "interrupted",
	}
	if active.Launcher != "" {
		params["launcher"] = active.Launcher
	}
	if active.PermissionMode != "" {
		params["permission_mode"] = active.PermissionMode
	}
	if active.Model != "" {
		params["model"] = active.Model
		params["effort"] = active.Effort
	}
	callErr := s.call(ctx, t.Machine, assistantwire.DeviceAssistantResumeTurn, params, nil)
	if callErr != nil {
		// An uncertain transport error may still have reached the node. The claim
		// is never retried automatically; terminal reconciliation decides whether
		// the continuation produced an answer.
		s.logf("turn resume %s: dispatch failed: %v", short(t.Session), callErr)
		return
	}
	s.logf("turn resume %s: dispatched one continuation after %d verified tool calls", short(t.Session), boundary.ToolCalls())
}

func (s *Service) settleLedgerTurn(ctx context.Context, machine, physicalSession string, failed bool) {
	ledger := s.turnLedger()
	st, ok := s.store().(logicalConversationStore)
	if ledger == nil || !ok {
		return
	}
	roots, err := st.LogicalConversations(ctx)
	if err != nil {
		return
	}
	for _, c := range roots {
		if c.Deleted {
			continue
		}
		active, ok := c.Active()
		if !ok || !s.physicalSameMachine(active.MachineID, machine) || active.SessionID != physicalSession {
			continue
		}
		rows, err := ledger.RecoverableTurns(ctx, c.MachineID, c.SessionID, 10)
		if err != nil {
			return
		}
		for _, t := range rows {
			if t.State != db.TurnResuming {
				state, reason := db.TurnDone, "runtime turn settled"
				if failed {
					state, reason = db.TurnNeedsManual, "runtime turn failed; not an orphaned request"
				}
				_, _ = ledger.FinishTurnExecution(ctx, c.MachineID, c.SessionID, t.ClientMsgID, "", state, reason)
				continue
			}
			if failed {
				s.turnManual(ctx, t, "continuation failed without a verified final answer")
				continue
			}
			s.recoverOneTurn(ctx, t)
		}
		return
	}
}

func (s *Service) turnManual(ctx context.Context, t db.TurnExecution, reason string) {
	if t.State == db.TurnNeedsManual {
		return
	}
	if _, err := s.turnLedger().FinishTurnExecution(ctx, t.Machine, t.Session, t.ClientMsgID, t.ClaimToken, db.TurnNeedsManual, reason); err != nil {
		s.logf("turn resume %s: mark needs_manual: %v", short(t.Session), err)
		return
	}
	s.logf("turn resume %s: needs manual continuation: %s", short(t.Session), reason)
}

func randomTurnToken() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

type turnResumeDispatchKey struct{}

type turnResumeDispatch struct {
	fence db.TurnResumeFence
	token string
}

func turnResumeDispatchFrom(ctx context.Context) *turnResumeDispatch {
	d, _ := ctx.Value(turnResumeDispatchKey{}).(*turnResumeDispatch)
	return d
}

func turnConfigFingerprint(c *db.LogicalConversation) []byte {
	a, ok := c.Active()
	if !ok {
		return nil
	}
	route := c.Route(a.ID)
	raw := a.Engine + "\x00" + a.Launcher + "\x00" + a.Model + "\x00" + a.Effort + "\x00" + a.PermissionMode + "\x00" + route.Runtime + "\x00" + route.Channel
	digest := sha256.Sum256([]byte(raw))
	return digest[:]
}
