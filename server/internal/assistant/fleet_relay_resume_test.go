//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/turnresume"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// fleetTurnLedgerStore wraps fleetMem with an in-memory durable turn-execution ledger so fleet
// reconnect, StatusInterrupted, and away offline->idle transitions exercise the real Service
// production path end-to-end without requiring an external Postgres instance.
type fleetTurnLedgerStore struct {
	*fleetMem
	mu       sync.Mutex
	reads    int // conversation reads
	conv     *db.LogicalConversation
	ownerGen int64
	stopGen  int64
	latest   string
	rows     map[string]*db.TurnExecution
	held     chan struct{} // gets a value when a settlement holds a row for the sweep
}

var (
	_ turnresume.Ledger       = (*fleetTurnLedgerStore)(nil)
	_ turnresume.LogicalStore = (*fleetTurnLedgerStore)(nil)
)

func newFleetTurnLedgerStore(machine, session string) *fleetTurnLedgerStore {
	return &fleetTurnLedgerStore{
		fleetMem: newFleetMem(),
		conv: &db.LogicalConversation{
			MachineID: machine,
			SessionID: session,
			Epoch:     1,
			Segments: []logwire.Segment{{
				ID:             "seg-1",
				MachineID:      machine,
				SessionID:      session,
				State:          "active",
				Engine:         "agy|runtime:antigravity",
				Launcher:       "agy",
				PermissionMode: proto.ModeDefault,
			}},
		},
		rows: map[string]*db.TurnExecution{},
		held: make(chan struct{}, 1),
	}
}

func (s *fleetTurnLedgerStore) LogicalConversation(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if s.conv != nil && s.conv.MachineID == machine && s.conv.SessionID == session {
		cp := *s.conv
		cp.Segments = append([]logwire.Segment(nil), s.conv.Segments...)
		return &cp, nil
	}
	return nil, nil
}

func (s *fleetTurnLedgerStore) LogicalConversations(_ context.Context) ([]db.LogicalConversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if s.conv == nil {
		return nil, nil
	}
	cp := *s.conv
	cp.Segments = append([]logwire.Segment(nil), s.conv.Segments...)
	return []db.LogicalConversation{cp}, nil
}

func (s *fleetTurnLedgerStore) LogicalConversationForPhysicalSession(ctx context.Context, machine, session string) (*db.LogicalConversation, error) {
	return s.LogicalConversation(ctx, machine, session)
}

func (s *fleetTurnLedgerStore) RecordFirstOwnerTurnInput(ctx context.Context, machine, session, id string, epoch int64, hash, fp []byte, cfg *db.TurnExecutionConfig) error {
	return s.RecordOwnerTurnInput(ctx, machine, session, id, epoch, hash, fp, cfg)
}

func (s *fleetTurnLedgerStore) RecordOwnerTurnInput(_ context.Context, machine, session, id string, epoch int64, hash, fp []byte, cfg *db.TurnExecutionConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ownerGen++
	s.latest = id
	seg, _ := s.conv.Active()
	now := time.Now()
	s.rows[id] = &db.TurnExecution{
		Machine: machine, Session: session, ClientMsgID: id, Epoch: epoch,
		SegmentID: seg.ID, SegmentMachine: seg.MachineID, SegmentSession: seg.SessionID,
		OwnerGeneration: s.ownerGen, StopGeneration: s.stopGen, OwnerTextHash: hash,
		ConfigFingerprint: fp, ExecutionConfig: cfg, State: db.TurnPending,
		CreatedAt: now, UpdatedAt: now,
	}
	return nil
}

func (s *fleetTurnLedgerStore) RecordSystemTurnInput(ctx context.Context, machine, session, id string, epoch int64, hash, fp []byte, cfg *db.TurnExecutionConfig) error {
	return s.RecordOwnerTurnInput(ctx, machine, session, id, epoch, hash, fp, cfg)
}

func (s *fleetTurnLedgerStore) RecordTurnStop(_ context.Context, _, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopGen++
	return nil
}

func (s *fleetTurnLedgerStore) RecoverableTurns(_ context.Context, _, _ string, _ int) ([]db.TurnExecution, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TurnExecution
	for _, r := range s.rows {
		switch r.State {
		case db.TurnPending, db.TurnRunning, db.TurnRecoverable, db.TurnResuming:
			out = append(out, *r)
		}
	}
	return out, nil
}

func (s *fleetTurnLedgerStore) InterruptedTurns(ctx context.Context, started time.Time, after db.TurnExecution, limit int) ([]db.TurnExecution, error) {
	rows, err := s.RecoverableTurns(ctx, "", "", limit)
	key := func(a, b db.TurnExecution) int {
		return cmp.Or(a.UpdatedAt.Compare(b.UpdatedAt), cmp.Compare(a.ClientMsgID, b.ClientMsgID))
	}
	now := time.Now()
	rows = slices.DeleteFunc(rows, func(t db.TurnExecution) bool {
		expiredResuming := t.State == db.TurnResuming && t.ClaimExpiresAt != nil && !t.ClaimExpiresAt.After(now)
		held := t.State != db.TurnResuming && t.Reason != ""
		return (!t.CreatedAt.Before(started) && t.State != db.TurnRecoverable && !held && !expiredResuming) || after.ClientMsgID != "" && key(t, after) <= 0
	})
	slices.SortFunc(rows, key)
	return rows[:min(limit, len(rows))], err
}

func (s *fleetTurnLedgerStore) StartTurnHistoryWait(context.Context, db.TurnExecution) error {
	return nil
}
func (s *fleetTurnLedgerStore) HoldTurn(_ context.Context, t db.TurnExecution, reason string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rows[t.ClientMsgID]
	if r == nil || r.State != db.TurnPending && r.State != db.TurnRunning && r.State != db.TurnRecoverable || r.Reason != t.Reason || r.Reason == reason {
		return false, nil
	}
	r.Reason, r.UpdatedAt = reason, time.Now()
	if reason != "" {
		select {
		case s.held <- struct{}{}:
		default:
		}
	}
	return true, nil
}

func (s *fleetTurnLedgerStore) ConversationTurnControls(_ context.Context, _, _ string) (int64, int64, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ownerGen, s.stopGen, s.latest, nil
}

func (s *fleetTurnLedgerStore) MarkTurnCheckpoint(_ context.Context, t db.TurnExecution, seq int64, ref, state, reason string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rows[t.ClientMsgID]
	if r == nil || r.State != db.TurnPending && r.State != db.TurnRunning && r.State != db.TurnRecoverable ||
		r.State != t.State || r.Reason != t.Reason || r.Attempt != t.Attempt {
		return false, nil
	}
	r.CheckpointSeq, r.CheckpointRef, r.State, r.Reason = seq, ref, state, reason
	return true, nil
}

func (s *fleetTurnLedgerStore) ClaimTurnResume(_ context.Context, f db.TurnResumeFence, token string, ttl time.Duration) (*db.TurnResumeClaim, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rows[f.ClientMsgID]
	if r == nil || r.State == db.TurnResuming || r.ResumeSpent() {
		return &db.TurnResumeClaim{Reason: db.TurnClaimBudget}, nil
	}
	r.Attempt++
	r.State, r.Reason, r.AutoResumeCount, r.ClaimToken = db.TurnResuming, "", 1, token
	exp := time.Now().Add(ttl)
	r.ClaimExpiresAt = &exp
	cp := *r
	return &db.TurnResumeClaim{Turn: &cp}, nil
}

func (s *fleetTurnLedgerStore) ReopenRefusedTurn(_ context.Context, t db.TurnExecution) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rows[t.ClientMsgID]
	if r == nil || r.State != db.TurnResuming || r.ClaimToken != t.ClaimToken {
		return false, nil
	}
	r.State, r.Reason, r.ClaimToken, r.ClaimExpiresAt = db.TurnRecoverable, db.TurnResumeRefused, "", nil
	return true, nil
}

func (s *fleetTurnLedgerStore) TurnResumeDispatchCurrent(_ context.Context, f db.TurnResumeFence, token string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rows[f.ClientMsgID]
	return r != nil && r.ClaimToken == token && s.latest == f.ClientMsgID && s.ownerGen == f.OwnerGeneration && s.stopGen == f.StopGeneration, nil
}

func (s *fleetTurnLedgerStore) TurnResumeCheckByToken(_ context.Context, _, _, id, token string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rows[id]
	return r != nil && r.ClaimToken == token, nil
}

func (s *fleetTurnLedgerStore) FinishTurnExecution(_ context.Context, _, _, id, token, state, reason string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rows[id]
	if r == nil || r.ClaimToken != token || r.State == db.TurnDone || r.State == db.TurnCancelled || r.State == db.TurnNeedsManual {
		return false, nil
	}
	r.State, r.Reason = state, reason
	return true, nil
}

// waitHeld waits for a settlement to hold the row for the sweep, and makes it old enough for one.
func (s *fleetTurnLedgerStore) waitHeld(t *testing.T, id string) {
	t.Helper()
	select {
	case <-s.held:
	case <-time.After(5 * time.Second):
		t.Fatalf("turn %s was not held for the sweep (state=%q)", id, s.rowState(id))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows[id].UpdatedAt = time.Now().Add(-time.Minute)
}

func (s *fleetTurnLedgerStore) rowState(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.rows[id]; r != nil {
		return r.State
	}
	return ""
}

// End-to-end production fleet-path tests for Issue #52755: verifies that same-process interrupted
// cross-conversation relay turns recover through real sessions.changed fleet updates across:
//   - node reconnect with unclosed transcript (reconnectedTurnEnd rejected branch, without NotifyDone),
//   - working -> StatusInterrupted (which fleetstate.TurnEnded does not match),
//   - companion away disconnect (working -> StatusOffline -> StatusIdle),
//
// while a still-running turn across reconnect is never falsely settled or resumed.
func TestFleetSameProcessSystemRelayRecoveryEndToEnd(t *testing.T) {
	const (
		machine       = "mac"
		sessionID     = "agy-relay"
		relayID       = "relay-fleet-1"
		ledgerID      = transcript.SystemTurnClientIDPrefix + relayID
		restartNotice = "[Notice] All your subagents and background tasks have been stopped due to server restart."
	)
	relayText := prompts.RelayMessageText(
		"Investigate the upgrade logs and report back.",
		&proto.MessageSource{
			Kind:           proto.SourceConversation,
			ConversationID: "conv-origin",
			Title:          "Origin",
			OwnerQuoted:    true,
		},
		relayID,
	)

	for _, tc := range []struct {
		name       string
		ownerTurn  bool
		execState  string
		thenState  string // what the node answers once it has loaded, for the sweep
		extraItems []proto.Item
		drive      func(t *testing.T, ft *fleetTest, work proto.Session)
		wantSends  int
		wantState  string
	}{
		{
			name:      "node reconnect unclosed transcript resumes system relay without NotifyDone",
			execState: proto.ExecutionStopped,
			drive: func(_ *testing.T, ft *fleetTest, work proto.Session) {
				ft.d.mu.Lock()
				ft.d.machines[machine].connected = time.Now().Add(-time.Hour)
				ft.d.mu.Unlock()
				ft.sessions(machine, work)
				ft.d.mu.Lock()
				ft.d.machines[machine].connected = time.Now()
				ft.d.mu.Unlock()
				stopped := work
				stopped.Status = proto.StatusIdle
				stopped.Rev = 2
				stopped.TurnError = "agy acp exited (SIGTERM)"
				stopped.TurnErrorKind = proto.TurnErrorStopped
				ft.sessions(machine, stopped)
			},
			wantSends: 1,
			wantState: db.TurnResuming,
		},
		{
			name:      "node reconnect while the node still loads resumes system relay on the sweep",
			execState: proto.ExecutionUnknown,
			thenState: proto.ExecutionStopped,
			drive: func(_ *testing.T, ft *fleetTest, work proto.Session) {
				ft.d.mu.Lock()
				ft.d.machines[machine].connected = time.Now().Add(-time.Hour)
				ft.d.mu.Unlock()
				ft.sessions(machine, work)
				ft.d.mu.Lock()
				ft.d.machines[machine].connected = time.Now()
				ft.d.mu.Unlock()
				stopped := work
				stopped.Status = proto.StatusIdle
				stopped.Rev = 2
				stopped.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopRestart}
				ft.sessions(machine, stopped)
			},
			wantSends: 1,
			wantState: db.TurnResuming,
		},
		{
			name:      "working to StatusInterrupted resumes system relay on same connection",
			execState: proto.ExecutionStopped,
			drive: func(_ *testing.T, ft *fleetTest, work proto.Session) {
				ft.sessions(machine, work)
				interrupted := work
				interrupted.Status = proto.StatusInterrupted
				interrupted.Rev = 2
				interrupted.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopRestart}
				ft.sessions(machine, interrupted)
			},
			wantSends: 1,
			wantState: db.TurnResuming,
		},
		{
			name:       "companion away working to offline to idle resumes system relay",
			execState:  proto.ExecutionStopped,
			extraItems: []proto.Item{{ID: "sr#0", Seq: 13, TS: time.Now().Add(-10 * time.Second), Role: "system", Kind: proto.KindNotice, Text: restartNotice}},
			drive: func(_ *testing.T, ft *fleetTest, work proto.Session) {
				ft.sessions(machine, work)
				away := work
				away.Status = proto.StatusOffline
				away.Rev = 2
				ft.sessions(machine, away)
				back := work
				back.Status = proto.StatusIdle
				back.Rev = 3
				ft.sessions(machine, back)
			},
			wantSends: 1,
			wantState: db.TurnResuming,
		},
		{
			name:      "still-running system turn across reconnect is neither settled nor resumed",
			execState: proto.ExecutionRunning,
			extraItems: []proto.Item{
				{ID: "mid#0", Seq: 13, TS: time.Now().Add(-5 * time.Second), Role: "assistant", Kind: proto.KindThinking, Text: "still investigating"},
			},
			drive: func(_ *testing.T, ft *fleetTest, work proto.Session) {
				ft.d.mu.Lock()
				ft.d.machines[machine].connected = time.Now().Add(-time.Hour)
				ft.d.mu.Unlock()
				ft.sessions(machine, work)
				ft.d.mu.Lock()
				ft.d.machines[machine].connected = time.Now()
				ft.d.mu.Unlock()
				stopped := work
				stopped.Status = proto.StatusDone
				stopped.Rev = 2
				stopped.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopRestart}
				ft.sessions(machine, stopped)
			},
			wantSends: 0,
			wantState: db.TurnPending,
		},
		{
			name:      "owner turn across reconnect unclosed transcript is left untouched",
			ownerTurn: true,
			execState: proto.ExecutionStopped,
			drive: func(_ *testing.T, ft *fleetTest, work proto.Session) {
				ft.d.mu.Lock()
				ft.d.machines[machine].connected = time.Now().Add(-time.Hour)
				ft.d.mu.Unlock()
				ft.sessions(machine, work)
				ft.d.mu.Lock()
				ft.d.machines[machine].connected = time.Now()
				ft.d.mu.Unlock()
				stopped := work
				stopped.Status = proto.StatusDone
				stopped.Rev = 2
				stopped.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopRestart}
				ft.sessions(machine, stopped)
			},
			wantSends: 0,
			wantState: db.TurnPending,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHub()
			d := newFleetDevs()
			d.add(machine, "Mac")
			st := newFleetTurnLedgerStore(machine, sessionID)
			s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t), Devices: d})
			ft := &fleetTest{t: t, s: s, d: d, f: f, st: st.fleetMem}
			fastDone(ft)
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() {
				defer close(done)
				s.Run(ctx)
			}()
			t.Cleanup(func() {
				cancel()
				<-done
			})

			now := time.Now()
			items := []proto.Item{
				{ID: "u1#0", Seq: 10, TS: now.Add(-time.Minute), Role: "user", Kind: proto.KindText, Text: relayText},
				{ID: "t1#0", Seq: 11, TS: now.Add(-50 * time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c1", ToolName: "Read"},
				{ID: "r1#0", Seq: 12, TS: now.Add(-45 * time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "ok"},
			}
			rowKey := ledgerID
			if tc.ownerTurn {
				rowKey = "owner-msg-1"
				items[0] = proto.Item{ID: "u1#0", Seq: 10, TS: now.Add(-time.Minute), Role: "user", Kind: proto.KindText, ClientMsgID: rowKey, Text: "check logs"}
				if err := st.RecordOwnerTurnInput(t.Context(), machine, sessionID, rowKey, 1, nil, nil, nil); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := st.RecordSystemTurnInput(t.Context(), machine, sessionID, ledgerID, 1, nil, nil, nil); err != nil {
					t.Fatal(err)
				}
			}
			items = append(items, tc.extraItems...)

			var sendMu sync.Mutex
			var sentIDs []string
			execState := tc.execState
			sentCh := make(chan string, 4)
			handleCall := func(method string, raw json.RawMessage) (any, error) {
				switch method {
				case DeviceSessionItems:
					return map[string]any{"items": items, "has_more": false}, nil
				case "assistant.execution":
					sendMu.Lock()
					defer sendMu.Unlock()
					return proto.AssistantExecution{
						State:            execState,
						Source:           "runtime",
						Harness:          "agy",
						RuntimeConnected: true,
					}, nil
				case assistantwire.DeviceSessionSendOnce:
					var p map[string]any
					_ = json.Unmarshal(raw, &p)
					if id, _ := p["client_msg_id"].(string); id != "" {
						sendMu.Lock()
						sentIDs = append(sentIDs, id)
						sendMu.Unlock()
						select {
						case sentCh <- id:
						default:
						}
					}
					return map[string]any{"ok": true}, nil
				default:
					return nil, nil
				}
			}
			f.setSessions(machine)
			f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
				return handleCall(DeviceSessionItems, raw)
			})
			f.answerNode("assistant.execution", func(_ string, raw json.RawMessage) (any, error) {
				return handleCall("assistant.execution", raw)
			})
			f.answerNode(assistantwire.DeviceSessionSendOnce, func(_ string, raw json.RawMessage) (any, error) {
				return handleCall(assistantwire.DeviceSessionSendOnce, raw)
			})
			d.mu.Lock()
			d.machines[machine].call = func(method string, raw json.RawMessage) (any, error) {
				if method == DeviceSessionsList {
					d.mu.Lock()
					list := append([]proto.Session(nil), d.machines[machine].sessions...)
					d.mu.Unlock()
					return map[string]any{"sessions": list}, nil
				}
				return handleCall(method, raw)
			}
			d.mu.Unlock()

			work := proto.Session{
				SessionID:        sessionID,
				MachineID:        machine,
				Assistant:        true,
				Agent:            "agy",
				SourceKind:       proto.SourceRuntime,
				SourceInstanceID: "antigravity",
				Launcher:         "agy",
				Status:           proto.StatusWorking,
				UpdatedAt:        now,
				Rev:              1,
			}
			tc.drive(t, ft, work)
			if tc.thenState != "" {
				st.waitHeld(t, rowKey)
				sendMu.Lock()
				execState = tc.thenState
				sendMu.Unlock()
				s.turnResumeComponent().Sweep(t.Context(), s.born)
			}

			wait := time.NewTimer(2 * time.Second)
			if tc.wantSends == 0 {
				wait.Reset(250 * time.Millisecond)
			}
			defer wait.Stop()
			for received := 0; received < tc.wantSends || tc.wantSends == 0; {
				select {
				case <-sentCh:
					received++
					if tc.wantSends == 0 {
						break
					}
					continue
				case <-wait.C:
				}
				break
			}

			sendMu.Lock()
			gotSends := append([]string(nil), sentIDs...)
			sendMu.Unlock()
			if len(gotSends) != tc.wantSends {
				t.Fatalf("DeviceSessionSendOnce calls = %v (%d), want %d (state=%q)", gotSends, len(gotSends), tc.wantSends, st.rowState(rowKey))
			}
			if tc.wantSends == 1 && !transcript.IsAutoResumeContinuationID(gotSends[0]) {
				t.Fatalf("continuation client_msg_id = %q, want turn-resume: prefix", gotSends[0])
			}
			if gotState := st.rowState(rowKey); gotState != tc.wantState {
				t.Fatalf("ledger state = %q, want %q", gotState, tc.wantState)
			}
			if pushes := ft.pushesOf(assistantwire.NotifyDone, 1, 150*time.Millisecond); len(pushes) != 0 {
				t.Fatalf("unexpected NotifyDone push on interrupted/unclosed reconnect: %+v", pushes)
			}
		})
	}
}

// A node that lists an unchanged stopped conversation again starts no settlement, whatever error it rests with. Each one
// reads the conversations. An error that appears without a new revision does start one.
func TestFleetUnchangedStoppedRowsStartNoSettlement(t *testing.T) {
	synctest.Test(t, testFleetUnchangedStoppedRows)
}

func testFleetUnchangedStoppedRows(t *testing.T) {
	const machine = "mac"
	d := newFleetDevs()
	d.add(machine, "Mac")
	st := newFleetTurnLedgerStore(machine, "agy-relay")
	f := newFakeHub()
	s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t), Devices: d})
	ft := &fleetTest{t: t, s: s, d: d, f: f, st: st.fleetMem}
	reads := func() int {
		synctest.Wait() // the settlements in flight
		st.mu.Lock()
		defer st.mu.Unlock()
		return st.reads
	}
	var rows []proto.Session
	for i := range 10 {
		rows = append(rows, proto.Session{
			SessionID: fmt.Sprintf("agy-idle-%d", i), MachineID: machine, Assistant: true, Agent: "agy", Launcher: "agy",
			Status: proto.StatusIdle, UpdatedAt: time.Now(), Rev: 1,
		})
	}
	push := func() int {
		before := reads()
		ft.sessions(machine, slices.Clone(rows)...)
		return reads() - before
	}
	push()
	quiet := push()
	for i := range rows {
		rows[i].TurnError, rows[i].TurnErrorKind = "agy acp exited (SIGTERM)", proto.TurnErrorStopped
	}
	if changed := push(); changed <= quiet {
		t.Fatalf("the new error read the conversations %d times, the unchanged rows %d: no settlement started", changed, quiet)
	}
	for range 20 {
		if again := push(); again > quiet {
			t.Fatalf("unchanged rows with an error read the conversations %d times, without one %d", again, quiet)
		}
	}
}
