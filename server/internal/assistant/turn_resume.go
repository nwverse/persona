package assistant

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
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
	raw, err = s.logicalPhysical(readOnlyPhysical(ctx), active.MachineID, DeviceSessionItems, map[string]any{
		"session_id": active.SessionID, "turns": 1, "lazy_images": true, "fold_work": false,
	})
	if err != nil {
		return
	}
	var page turnResumePage
	if json.Unmarshal(raw, &page) != nil {
		return
	}
	var boundary transcript.TurnResumeBoundary
	var reason transcript.TurnResumeReason
	if t.State == db.TurnResuming {
		boundary, reason = transcript.AssessTurnResumeSettled(page.Items, t.ClientMsgID, int(t.CheckpointSeq), t.OwnerTextHash)
	} else {
		boundary, reason = transcript.AssessTurnResume(page.Items, page.HasMore, t.ClientMsgID, t.OwnerTextHash)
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
	case transcript.TurnResumeDanglingTool, transcript.TurnResumeUnsafeTool,
		transcript.TurnResumeNoOwner, transcript.TurnResumeBadBoundary, transcript.TurnResumeStopped:
		s.turnManual(ctx, t, string(reason))
		return
	default:
		return // newer input, already answered or a cut page: let normal settle finish/supersede it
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
	params := map[string]any{
		"session_id":          t.Session,
		"text":                prompts.RenderAssistantAnswerAgain(prompts.AssistantAnswerAgain{Language: s.lang(ctx).Name()}),
		"is_main":             false,
		"answer_again_after":  publicLastItemID,
		"owner_client_msg_id": t.ClientMsgID,
		"owner_text_hash":     t.OwnerTextHash,
		"checkpoint_seq":      boundary.LastSeq(),
		"claim_token":         token,
		"once_id":             "turn-resume-" + token,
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
