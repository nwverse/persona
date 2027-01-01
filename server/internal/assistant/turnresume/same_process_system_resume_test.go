package turnresume

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

type sameProcessRelayFixture struct {
	started   time.Time
	store     *fakeTurnStore
	host      *fakeTurnHost
	comp      *Component
	relayKey  string
	relayText string
	queued    int
	later     []proto.Item // what the history shows after a block
}

func newSameProcessRelayFixture(t *testing.T, opts ...Option) *sameProcessRelayFixture {
	t.Helper()
	started := time.Now().Add(-10 * time.Minute)
	conv := &db.LogicalConversation{
		MachineID: "m1",
		SessionID: "agy-target",
		Epoch:     1,
		Segments: []logwire.Segment{{
			ID:             "seg-1",
			MachineID:      "m1",
			SessionID:      "agy-target",
			State:          "active",
			Engine:         "agy|runtime:antigravity",
			Launcher:       "agy",
			PermissionMode: proto.ModeDefault,
		}},
	}
	store := newFakeTurnStore(conv)
	host := &fakeTurnHost{
		store:     store,
		execution: proto.AssistantExecution{State: proto.ExecutionStopped, Source: "runtime", Harness: "agy", RuntimeConnected: true},
		historyOK: true,
		historyRow: proto.Session{
			SessionID:        "agy-target",
			Assistant:        true,
			Agent:            "agy",
			SourceKind:       proto.SourceRuntime,
			SourceInstanceID: "antigravity",
			Launcher:         "agy",
			Status:           proto.StatusIdle,
		},
	}
	f := &sameProcessRelayFixture{
		started: started,
		store:   store,
		host:    host,
	}
	allOpts := append([]Option{
		WithFinishRestart(host.FinishRestart),
		WithQueuedFor(func(string) int { return f.queued }),
	}, opts...)
	f.comp = New(host, allOpts...)

	f.relayText = prompts.RelayMessageText(
		"Please investigate the build log and reply to the originating conversation.",
		&proto.MessageSource{
			Kind:           proto.SourceConversation,
			ConversationID: "conv-origin",
			Title:          "Origin",
			OwnerQuoted:    true,
		},
		"relay-handover-1",
	)
	f.comp.RecordManagerCall(context.Background(), "m1", assistantwire.DeviceAssistantSend, map[string]any{
		"session_id": "agy-target",
		"text":       f.relayText,
		"once_id":    "relay-handover-1",
		"launcher":   "agy",
	}, nil, true)
	f.relayKey = transcript.SystemTurnClientIDPrefix + "relay-handover-1"
	row := store.rows[f.relayKey]
	if row == nil {
		t.Fatalf("expected system relay turn %q in ledger", f.relayKey)
	}
	// Created after manager start (same-process turn).
	row.CreatedAt = started.Add(5 * time.Minute)
	row.UpdatedAt = started.Add(5 * time.Minute)

	now := time.Now()
	host.items = []proto.Item{
		{ID: "u1#0", Seq: 10, TS: now.Add(-time.Minute), Role: "user", Kind: proto.KindText, Text: f.relayText},
		{ID: "t1#0", Seq: 11, TS: now.Add(-50 * time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c1", ToolName: "Read"},
		{ID: "r1#0", Seq: 12, TS: now.Add(-45 * time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "log contents"},
	}
	return f
}

// age makes the row old enough for the next sweep.
func (f *sameProcessRelayFixture) age() {
	f.store.rows[f.relayKey].UpdatedAt = time.Now().Add(-turnResumeScanEvery)
}

func (f *sameProcessRelayFixture) row() db.TurnExecution {
	return *f.store.rows[f.relayKey]
}

func TestSameProcessSystemRelayRecoveryTrustedEvidenceAndStatus(t *testing.T) {
	const restartNotice = "[Notice] All your subagents and background tasks have been stopped due to server restart."
	for _, tc := range []struct {
		name  string
		setup func(*sameProcessRelayFixture, *proto.Session)
	}{
		{
			name: "StopCause=restart on idle end event",
			setup: func(_ *sameProcessRelayFixture, end *proto.Session) {
				end.Status = proto.StatusIdle
				end.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopRestart}
			},
		},
		{
			name: "StopCause=restart on done end event",
			setup: func(_ *sameProcessRelayFixture, end *proto.Session) {
				end.Status = proto.StatusDone
				end.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopRestart}
			},
		},
		{
			name: "StopCause=restart on interrupted end event with stopped kind",
			setup: func(_ *sameProcessRelayFixture, end *proto.Session) {
				end.Status = proto.StatusInterrupted
				end.TurnErrorKind = proto.TurnErrorStopped
				end.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopRestart}
			},
		},
		{
			name: "StopCause=restart only in assistant.execution with InterruptedNotice",
			setup: func(f *sameProcessRelayFixture, end *proto.Session) {
				end.Status = proto.StatusIdle
				f.host.execution.StopCause = proto.StopRestart
				f.host.items = append(f.host.items, proto.Item{
					ID: "int#0", Seq: 13, TS: time.Now().Add(-10 * time.Second),
					Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice,
				})
			},
		},
		{
			name: "runtime server-restart notice in transcript after opening input",
			setup: func(f *sameProcessRelayFixture, end *proto.Session) {
				end.Status = proto.StatusIdle
				f.host.items = append(f.host.items, proto.Item{
					ID: "sr#0", Seq: 13, TS: time.Now().Add(-10 * time.Second),
					Role: "system", Kind: proto.KindNotice, Text: restartNotice,
				})
			},
		},
		{
			name: "agy acp exited SIGTERM with stopped kind",
			setup: func(f *sameProcessRelayFixture, end *proto.Session) {
				end.Status = proto.StatusIdle
				end.TurnError = "agy acp exited (SIGTERM)"
				end.TurnErrorKind = proto.TurnErrorStopped
				f.host.items = append(f.host.items, proto.Item{
					ID: "err#0", Seq: 13, TS: time.Now().Add(-10 * time.Second),
					Role: "system", Kind: proto.KindNotice, Text: "API Error: agy acp exited (SIGTERM)",
				})
			},
		},
		{
			name: "agy acp exited SIGKILL with empty kind and whitespace",
			setup: func(_ *sameProcessRelayFixture, end *proto.Session) {
				end.Status = proto.StatusDone
				end.TurnError = "  agy acp exited (SIGKILL)  "
			},
		},
		{
			name: "a round woken after turn_duration and then cut off by the restart",
			setup: func(f *sameProcessRelayFixture, _ *proto.Session) {
				f.host.items = append(f.host.items, wokenRound(proto.Item{Role: "system", Kind: proto.KindNotice})...)
				f.host.items = append(f.host.items, proto.Item{
					ID: "sr#0", Seq: 20, TS: time.Now().Add(-5 * time.Second), Role: "system", Kind: proto.KindNotice, Text: restartNotice,
				})
			},
		},
		{
			name: "a round woken by a user line after turn_duration and then cut off by the restart",
			setup: func(f *sameProcessRelayFixture, _ *proto.Session) {
				f.host.items = append(f.host.items, wokenRound(proto.Item{Role: "user", Kind: proto.KindText})...)
				f.host.items = append(f.host.items, proto.Item{
					ID: "sr#0", Seq: 20, TS: time.Now().Add(-5 * time.Second), Role: "system", Kind: proto.KindNotice, Text: restartNotice,
				})
			},
		},
		{
			name: "tool work after turn_duration and a neutral notice, then cut off by another restart",
			setup: func(f *sameProcessRelayFixture, _ *proto.Session) {
				at := time.Now().Add(-40 * time.Second)
				f.host.items = append(f.host.items,
					proto.Item{ID: "dur#0", Seq: 13, TS: at, Role: "system", Kind: "turn_duration"},
					proto.Item{ID: "sr1#0", Seq: 14, TS: at, Role: "system", Kind: proto.KindNotice, Text: restartNotice},
					proto.Item{ID: "t2#0", Seq: 15, TS: at, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c2", ToolName: "Read"},
					proto.Item{ID: "sr2#0", Seq: 16, TS: at, Role: "system", Kind: proto.KindNotice, Text: restartNotice},
				)
			},
		},
		{
			name: "offline connected runtime with server-restart notice",
			setup: func(f *sameProcessRelayFixture, end *proto.Session) {
				end.Status = proto.StatusIdle
				f.host.execution = proto.AssistantExecution{State: proto.ExecutionOffline, Source: "runtime", Harness: "agy", RuntimeConnected: true}
				f.host.items = append(f.host.items, proto.Item{
					ID: "sr#0", Seq: 13, TS: time.Now().Add(-10 * time.Second),
					Role: "system", Kind: proto.KindNotice, Text: restartNotice,
				})
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSameProcessRelayFixture(t)
			end := proto.Session{SessionID: "agy-target", Assistant: true, Status: proto.StatusIdle}
			tc.setup(f, &end)

			// Repeated end events must send at most one continuation.
			for range 3 {
				f.comp.SettleLedger(t.Context(), "m1", end)
			}
			row := f.row()
			if row.State != db.TurnResuming || row.AutoResumeCount != 1 {
				t.Fatalf("state=%q auto_resume_count=%d reason=%q, want resuming/1", row.State, row.AutoResumeCount, row.Reason)
			}
			if !slices.Equal(f.host.sentMethods, []string{assistantwire.DeviceSessionSendOnce}) || f.store.claimCalls != 1 {
				t.Fatalf("sends=%v claims=%d, want 1 DeviceSessionSendOnce", f.host.sentMethods, f.store.claimCalls)
			}
			gotID, _ := f.host.sentParams[0]["client_msg_id"].(string)
			if !transcript.IsAutoResumeContinuationID(gotID) {
				t.Fatalf("continuation client_msg_id=%q, want turn-resume: prefix", gotID)
			}
			if len(f.host.restartNotices) != 0 {
				t.Fatalf("system turn must not emit owner restart notices, got %d", len(f.host.restartNotices))
			}
		})
	}
}

// wokenRound closes the fixture's turn and opens another round with wake, which reads a file.
func wokenRound(wake proto.Item) []proto.Item {
	at := time.Now().Add(-30 * time.Second)
	wake.ID, wake.Seq, wake.TS, wake.Wake, wake.Text = "w#0", 14, at, true, "Background command finished"
	return []proto.Item{
		{ID: "dur#0", Seq: 13, TS: at, Role: "system", Kind: "turn_duration"},
		wake,
		{ID: "t2#0", Seq: 15, TS: at, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c2", ToolName: "Read"},
		{ID: "r2#0", Seq: 16, TS: at, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c2", Text: "output"},
	}
}

func TestSameProcessSystemTurnWithoutRestartEvidenceIsNotResumed(t *testing.T) {
	const restartNotice = "[Notice] All your subagents and background tasks have been stopped due to server restart."
	for _, tc := range []struct {
		name  string
		setup func(*sameProcessRelayFixture, *proto.Session)
	}{
		{
			name: "normal idle zero-output system turn",
			setup: func(_ *sameProcessRelayFixture, end *proto.Session) {
				end.Status = proto.StatusIdle
			},
		},
		{
			name: "normal done zero-output system turn",
			setup: func(_ *sameProcessRelayFixture, end *proto.Session) {
				end.Status = proto.StatusDone
			},
		},
		{
			name: "successful Write tool without restart evidence",
			setup: func(f *sameProcessRelayFixture, end *proto.Session) {
				end.Status = proto.StatusIdle
				f.host.items[1].ToolName = "Write"
				f.host.items[2].Text = "file written"
			},
		},
		{
			name: "successful conversation_send tool without restart evidence",
			setup: func(f *sameProcessRelayFixture, end *proto.Session) {
				end.Status = proto.StatusDone
				f.host.items[1].ToolName = "mcp__persona__conversation_send"
				f.host.items[2].Text = `{"sent":true}`
			},
		},
		{
			name: "successful external write tool without restart evidence",
			setup: func(f *sameProcessRelayFixture, end *proto.Session) {
				end.Status = proto.StatusIdle
				f.host.items[1].ToolName = "mcp__external__create_ticket"
				f.host.items[2].Text = `{"id":"EXT-1"}`
			},
		},
		{
			name: "stale server-restart notice before opening input does not count",
			setup: func(f *sameProcessRelayFixture, end *proto.Session) {
				end.Status = proto.StatusIdle
				f.host.items = append([]proto.Item{{
					ID: "old-sr#0", Seq: 5, TS: time.Now().Add(-5 * time.Minute),
					Role: "system", Kind: proto.KindNotice, Text: restartNotice,
				}}, f.host.items...)
			},
		},
		{
			name: "neutral server-restart notice after turn_duration with no background work",
			setup: func(f *sameProcessRelayFixture, end *proto.Session) {
				end.Status = proto.StatusIdle
				now := time.Now()
				f.host.items[1].ToolName = "Write"
				f.host.items[2].Text = "file written"
				f.host.items = append(f.host.items,
					proto.Item{ID: "dur#0", Seq: 13, TS: now.Add(-20 * time.Second), Role: "system", Kind: "turn_duration"},
					proto.Item{ID: "sr#0", Seq: 14, TS: now.Add(-10 * time.Second), Role: "system", Kind: proto.KindNotice, Text: restartNotice},
				)
			},
		},
		{
			name: "neutral server-restart notice after a woken round closed too",
			setup: func(f *sameProcessRelayFixture, _ *proto.Session) {
				now := time.Now()
				f.host.items = append(f.host.items, wokenRound(proto.Item{Role: "system", Kind: proto.KindNotice})...)
				f.host.items = append(f.host.items,
					proto.Item{ID: "dur2#0", Seq: 17, TS: now.Add(-20 * time.Second), Role: "system", Kind: "turn_duration"},
					proto.Item{ID: "sr#0", Seq: 18, TS: now.Add(-10 * time.Second), Role: "system", Kind: proto.KindNotice, Text: restartNotice},
				)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSameProcessRelayFixture(t)
			end := proto.Session{SessionID: "agy-target", Assistant: true, Status: proto.StatusIdle}
			tc.setup(f, &end)

			f.comp.SettleLedger(t.Context(), "m1", end)
			reads := f.host.reads
			f.age()
			f.comp.Sweep(t.Context(), f.started)
			if f.host.reads != reads {
				t.Fatalf("the sweep read a turn without evidence %d times", f.host.reads-reads)
			}
			if len(f.host.sentMethods) != 0 || f.store.claimCalls != 0 || len(f.host.restartNotices) != 0 {
				t.Fatalf("unexpected recovery without restart evidence: sends=%v claims=%d notices=%d",
					f.host.sentMethods, f.store.claimCalls, len(f.host.restartNotices))
			}
			if row := f.row(); row.State != db.TurnPending {
				t.Fatalf("state=%q, want pending", row.State)
			}
		})
	}
}

func TestSameProcessSystemRelaySafetyGates(t *testing.T) {
	for _, tc := range []struct {
		name      string
		setup     func(*sameProcessRelayFixture, *proto.Session)
		wantState string
	}{
		{
			name: "already answered settles done",
			setup: func(f *sameProcessRelayFixture, end *proto.Session) {
				end.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopRestart}
				f.host.items = append(f.host.items, proto.Item{
					ID: "a1#0", Seq: 13, Role: "assistant", Kind: proto.KindText, Text: "Handover complete.",
				})
			},
			wantState: db.TurnDone,
		},
		{
			name: "already reached user via notify_user settles done",
			setup: func(f *sameProcessRelayFixture, end *proto.Session) {
				end.TurnError = "agy acp exited (SIGTERM)"
				end.TurnErrorKind = proto.TurnErrorStopped
				f.host.items[1].ToolName = "mcp__persona__notify_user"
				f.host.items[2].Text = "Sent"
			},
			wantState: db.TurnDone,
		},
		{
			name: "a round woken by a user line that answered settles done",
			setup: func(f *sameProcessRelayFixture, end *proto.Session) {
				end.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopRestart}
				f.host.items = append(f.host.items, wokenRound(proto.Item{Role: "user", Kind: proto.KindText})...)
				f.host.items = append(f.host.items, proto.Item{
					ID: "a1#0", Seq: 17, TS: time.Now(), Role: "assistant", Kind: proto.KindText, Text: "Handover complete.",
				})
			},
			wantState: db.TurnDone,
		},
		{
			name: "completed silent supervision_finish settles done",
			setup: func(f *sameProcessRelayFixture, end *proto.Session) {
				end.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopRestart}
				f.host.items = append(f.host.items,
					proto.Item{ID: "sf#0", Seq: 13, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "sf", ToolName: "mcp__persona__supervision_finish"},
					proto.Item{ID: "sfr#0", Seq: 14, Role: "user", Kind: proto.KindToolResult, ToolUseID: "sf", Text: `{"visibility":"silent"}`},
				)
			},
			wantState: db.TurnDone,
		},
		{
			name: "user stop generation cancels",
			setup: func(f *sameProcessRelayFixture, end *proto.Session) {
				end.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopRestart}
				f.store.stopGen++
			},
			wantState: db.TurnCancelled,
		},
		{
			name: "StopUser on end cancels",
			setup: func(_ *sameProcessRelayFixture, end *proto.Session) {
				end.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopUser}
			},
			wantState: db.TurnCancelled,
		},
		{
			name: "StopUser on assistant.execution cancels",
			setup: func(f *sameProcessRelayFixture, end *proto.Session) {
				end.TurnError = "agy acp exited (SIGTERM)"
				end.TurnErrorKind = proto.TurnErrorStopped
				f.host.execution.StopCause = proto.StopUser
			},
			wantState: db.TurnCancelled,
		},
		{
			name: "InterruptedNotice without restart stop cause cancels",
			setup: func(f *sameProcessRelayFixture, end *proto.Session) {
				end.TurnError = "agy acp exited (SIGTERM)"
				end.TurnErrorKind = proto.TurnErrorStopped
				f.host.items = append(f.host.items, proto.Item{
					ID: "int#0", Seq: 13, Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice,
				})
			},
			wantState: db.TurnCancelled,
		},
		{
			name: "interrupt in a process that lives on cancels",
			setup: func(f *sameProcessRelayFixture, _ *proto.Session) {
				f.host.execution.State = proto.ExecutionRunning
				f.host.items = append(f.host.items, proto.Item{
					ID: "int#0", Seq: 13, Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice,
				})
			},
			wantState: db.TurnCancelled,
		},
		{
			name: "system StopTimeout blocks resume",
			setup: func(_ *sameProcessRelayFixture, end *proto.Session) {
				end.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopTimeout}
			},
			wantState: db.TurnPending,
		},
		{
			name: "stopped kind without worker-kill text or restart stop cause blocks",
			setup: func(_ *sameProcessRelayFixture, end *proto.Session) {
				end.TurnErrorKind = proto.TurnErrorStopped
			},
			wantState: db.TurnPending,
		},
		{
			name: "agy acp exited 0 is not worker-kill evidence",
			setup: func(_ *sameProcessRelayFixture, end *proto.Session) {
				end.TurnError = "agy acp exited (0)"
				end.TurnErrorKind = proto.TurnErrorStopped
			},
			wantState: db.TurnPending,
		},
		{
			name: "agy acp exited 1 is not worker-kill evidence",
			setup: func(_ *sameProcessRelayFixture, end *proto.Session) {
				end.TurnError = "agy acp exited (1)"
				end.TurnErrorKind = proto.TurnErrorStopped
			},
			wantState: db.TurnPending,
		},
		{
			name: "agy SIGTERM with transient error kind is disallowed",
			setup: func(_ *sameProcessRelayFixture, end *proto.Session) {
				end.TurnError = "agy acp exited (SIGTERM)"
				end.TurnErrorKind = proto.TurnErrorTransient
			},
			wantState: db.TurnPending,
		},
		{
			name: "unrelated model error in session even with StopRestart blocks",
			setup: func(_ *sameProcessRelayFixture, end *proto.Session) {
				end.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopRestart}
				end.TurnError = "API Error: 503 upstream unavailable"
				end.TurnErrorKind = proto.TurnErrorTransient
			},
			wantState: db.TurnPending,
		},
		{
			name: "unrelated model error matching transcript settles needs_manual without owner notice",
			setup: func(f *sameProcessRelayFixture, end *proto.Session) {
				end.TurnError = "You've hit your session limit"
				end.TurnErrorKind = proto.TurnErrorUsageLimit
				f.host.items = append(f.host.items, proto.Item{
					ID: "err#0", Seq: 13, Role: "assistant", Kind: proto.KindText, IsError: true, Text: "You've hit your session limit",
				})
			},
			wantState: db.TurnNeedsManual,
		},
		{
			name: "unrelated model error item in transcript with StopRestart blocks",
			setup: func(f *sameProcessRelayFixture, end *proto.Session) {
				end.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopRestart}
				f.host.items = append(f.host.items, proto.Item{
					ID: "err#0", Seq: 13, Role: "assistant", Kind: proto.KindText, IsError: true, Text: "API Error: 500 internal error",
				})
			},
			wantState: db.TurnPending,
		},
		{
			name: "runtime queued input blocks resume",
			setup: func(_ *sameProcessRelayFixture, end *proto.Session) {
				end.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopRestart}
				end.Queued = []string{"follow-up input"}
			},
			wantState: db.TurnPending,
		},
		{
			name: "manager relay queue blocks resume",
			setup: func(f *sameProcessRelayFixture, end *proto.Session) {
				end.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopRestart}
				f.queued = 1
			},
			wantState: db.TurnPending,
		},
		{
			name: "background working flag blocks resume",
			setup: func(_ *sameProcessRelayFixture, end *proto.Session) {
				end.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopRestart}
				end.BackgroundWorking = true
			},
			wantState: db.TurnPending,
		},
		{
			name: "blocking background task blocks resume",
			setup: func(_ *sameProcessRelayFixture, end *proto.Session) {
				end.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopRestart}
				end.Background = []proto.BackgroundTask{{Kind: proto.BackgroundTaskKindShell}}
			},
			wantState: db.TurnPending,
		},
		{
			name: "running subagent blocks resume",
			setup: func(_ *sameProcessRelayFixture, end *proto.Session) {
				end.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopRestart}
				end.Subagents = []proto.Subagent{{ID: "sub-1", Running: true}}
			},
			wantState: db.TurnPending,
		},
		{
			name: "live execution running blocks resume",
			setup: func(f *sameProcessRelayFixture, end *proto.Session) {
				end.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopRestart}
				f.host.execution.State = proto.ExecutionRunning
			},
			wantState: db.TurnPending,
		},
		{
			name: "disconnected offline runtime blocks resume",
			setup: func(f *sameProcessRelayFixture, end *proto.Session) {
				end.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopRestart}
				f.host.execution = proto.AssistantExecution{State: proto.ExecutionOffline, Source: "runtime", RuntimeConnected: false}
			},
			wantState: db.TurnPending,
		},
		{
			name: "working session status blocks resume",
			setup: func(_ *sameProcessRelayFixture, end *proto.Session) {
				end.Status = proto.StatusWorking
				end.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopRestart}
			},
			wantState: db.TurnPending,
		},
		{
			name: "unsafe dangling write tool with restart settles needs_manual without owner notice",
			setup: func(f *sameProcessRelayFixture, end *proto.Session) {
				end.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopRestart}
				f.host.items = append(f.host.items, proto.Item{
					ID: "w#0", Seq: 13, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "w1", ToolName: "Write",
				})
			},
			wantState: db.TurnNeedsManual,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSameProcessRelayFixture(t)
			end := proto.Session{SessionID: "agy-target", Assistant: true, Status: proto.StatusIdle}
			tc.setup(f, &end)

			f.comp.SettleLedger(t.Context(), "m1", end)
			if len(f.host.sentMethods) != 0 || f.store.claimCalls != 0 {
				t.Fatalf("gate failed to block continuation: sends=%v claims=%d", f.host.sentMethods, f.store.claimCalls)
			}
			if row := f.row(); row.State != tc.wantState {
				t.Fatalf("state=%q (reason=%q), want %q", row.State, row.Reason, tc.wantState)
			}
			if len(f.host.restartNotices) != 0 {
				t.Fatalf("system turn must never write owner restart notices, got %d", len(f.host.restartNotices))
			}
		})
	}
}

func TestCurrentProcessResumingSystemTurnSettlesManualAfterClaimExpiry(t *testing.T) {
	f := newSameProcessRelayFixture(t)
	end := proto.Session{
		SessionID:    "agy-target",
		Assistant:    true,
		Status:       proto.StatusIdle,
		Capabilities: &proto.SessionCapabilities{StopCause: proto.StopRestart},
	}
	f.comp.SettleLedger(t.Context(), "m1", end)
	if row := f.row(); row.State != db.TurnResuming || len(f.host.sentMethods) != 1 {
		t.Fatalf("initial same-process resume: state=%q sends=%d", row.State, len(f.host.sentMethods))
	}

	// Before claim expiry, periodic sweep in the same process does not touch the row.
	f.comp.Sweep(t.Context(), f.started)
	if row := f.row(); row.State != db.TurnResuming || len(f.host.sentMethods) != 1 || len(f.host.restartNotices) != 0 {
		t.Fatalf("before claim expiry: state=%q sends=%d notices=%d", row.State, len(f.host.sentMethods), len(f.host.restartNotices))
	}

	// Simulate the continuation being interrupted without a final answer and its claim expiring.
	contID, _ := f.host.sentParams[0]["client_msg_id"].(string)
	contText, _ := f.host.sentParams[0]["text"].(string)
	f.host.items = append(f.host.items,
		proto.Item{ID: "cont#0", Seq: 13, TS: time.Now().Add(-2 * time.Minute), Role: "user", Kind: proto.KindText, ClientMsgID: contID, Text: contText},
		proto.Item{ID: "th#0", Seq: 14, TS: time.Now().Add(-90 * time.Second), Role: "assistant", Kind: proto.KindThinking, Text: "checking"},
	)
	expired := time.Now().Add(-time.Minute)
	f.store.rows[f.relayKey].ClaimExpiresAt = &expired
	f.store.rows[f.relayKey].UpdatedAt = time.Now().Add(-3 * time.Minute)

	// While execution is still live, even an expired claim must wait.
	f.host.execution.State = proto.ExecutionRunning
	f.comp.Sweep(t.Context(), f.started)
	if row := f.row(); row.State != db.TurnResuming {
		t.Fatalf("live continuation was settled prematurely: state=%q", row.State)
	}

	// Once execution stops, periodic sweep observes the current-process resuming row and closes it to needs_manual
	// without emitting an owner-facing restart notice or dispatching a second continuation.
	f.host.execution.State = proto.ExecutionStopped
	for range 2 {
		f.comp.Sweep(t.Context(), f.started)
	}
	row := f.row()
	if row.State != db.TurnNeedsManual {
		t.Fatalf("after claim expiry sweep: state=%q reason=%q, want %q", row.State, row.Reason, db.TurnNeedsManual)
	}
	if len(f.host.sentMethods) != 1 {
		t.Fatalf("sends=%d, want 1 (no second continuation)", len(f.host.sentMethods))
	}
	if len(f.host.restartNotices) != 0 {
		t.Fatalf("system turn manual settlement must not write owner restart notices, got %d", len(f.host.restartNotices))
	}
}

func TestSameProcessSystemRelayRefusedContinuationRetriesOnSweep(t *testing.T) {
	for name, refusal := range map[string]error{
		"launchers pending":   launcherPending,
		"preparation timeout": refusedSend(devicewire.CodeDeadline, `{"delivered":"none","retryable":true,"stage":"preparation_timeout"}`),
		"conversation busy":   refusedSend(assistantwire.CodeConversationBusy, `{"delivered":"none","reason":"turn"}`),
	} {
		t.Run(name, func(t *testing.T) {
			f := newSameProcessRelayFixture(t)
			f.host.sendErr = refusal
			end := proto.Session{
				SessionID:    "agy-target",
				Assistant:    true,
				Status:       proto.StatusIdle,
				Capabilities: &proto.SessionCapabilities{StopCause: proto.StopRestart},
			}
			f.comp.SettleLedger(t.Context(), "m1", end)
			if row := f.row(); row.State != db.TurnRecoverable || row.Reason != db.TurnResumeRefused || len(f.host.sentMethods) != 1 {
				t.Fatalf("after first refusal: state=%q reason=%q sends=%d, want recoverable/refused/1",
					row.State, row.Reason, len(f.host.sentMethods))
			}

			// Age UpdatedAt past turnResumeMinAge as on the next periodic sweep tick.
			f.store.rows[f.relayKey].UpdatedAt = time.Now().Add(-turnResumeScanEvery)
			f.host.sendErr = nil

			// Safety gates must still hold on the sweep retry: manager relay queue, runtime queue,
			// and background work each defer the second attempt without settling or resending.
			f.queued = 1
			f.comp.Sweep(t.Context(), f.started)
			f.queued = 0
			f.host.historyRow.Queued = []string{"pending-input"}
			f.comp.Sweep(t.Context(), f.started)
			f.host.historyRow.Queued = nil
			f.host.historyRow.BackgroundWorking = true
			f.comp.Sweep(t.Context(), f.started)
			f.host.historyRow.BackgroundWorking = false
			if row := f.row(); row.State != db.TurnRecoverable || len(f.host.sentMethods) != 1 {
				t.Fatalf("blocked sweep should keep recoverable with 1 send, got state=%q sends=%d", row.State, len(f.host.sentMethods))
			}

			// Once gates are clear, periodic sweep in the same process retries once with a fresh delivery ID.
			f.comp.Sweep(t.Context(), f.started)
			f.comp.Sweep(t.Context(), f.started)
			row := f.row()
			if row.State != db.TurnResuming || len(f.host.sentMethods) != 2 || len(f.host.restartNotices) != 0 {
				t.Fatalf("after sweep retry: state=%q sends=%d notices=%d, want resuming/2/0",
					row.State, len(f.host.sentMethods), len(f.host.restartNotices))
			}
			if f.host.sentParams[0]["client_msg_id"] == f.host.sentParams[1]["client_msg_id"] {
				t.Fatal("second attempt reused the refused delivery id")
			}
		})
	}

	t.Run("refused twice settles needs_manual without owner notice", func(t *testing.T) {
		f := newSameProcessRelayFixture(t)
		f.host.sendErr = launcherPending
		end := proto.Session{
			SessionID:    "agy-target",
			Assistant:    true,
			Status:       proto.StatusIdle,
			Capabilities: &proto.SessionCapabilities{StopCause: proto.StopRestart},
		}
		f.comp.SettleLedger(t.Context(), "m1", end)
		f.store.rows[f.relayKey].UpdatedAt = time.Now().Add(-turnResumeScanEvery)
		f.comp.Sweep(t.Context(), f.started)
		if row := f.row(); row.State != db.TurnNeedsManual || len(f.host.sentMethods) != 2 || len(f.host.restartNotices) != 0 {
			t.Fatalf("refused twice: state=%q sends=%d notices=%d, want needs_manual/2/0",
				row.State, len(f.host.sentMethods), len(f.host.restartNotices))
		}
	})
}

// An end event comes once. What keeps an interrupted turn from continuing at that moment must not strand it: the sweep
// continues it after the block has passed, even when the listed row has lost the restart by then.
func TestSameProcessSystemRelayContinuesAfterATemporaryBlock(t *testing.T) {
	failed := errors.New("unavailable")
	attempted := failed
	for name, tc := range map[string]struct {
		block, unblock func(*sameProcessRelayFixture, *proto.Session)
	}{
		"execution unknown while the node loads": {
			func(f *sameProcessRelayFixture, _ *proto.Session) { f.host.execution.State = proto.ExecutionUnknown },
			func(f *sameProcessRelayFixture, _ *proto.Session) { f.host.execution.State = proto.ExecutionStopped },
		},
		"execution probe failed": {
			func(f *sameProcessRelayFixture, _ *proto.Session) {
				f.host.readErr = map[string]error{"assistant.execution": failed}
			},
			func(f *sameProcessRelayFixture, _ *proto.Session) { f.host.readErr = nil },
		},
		"runtime not connected": {
			func(f *sameProcessRelayFixture, _ *proto.Session) {
				f.host.execution = proto.AssistantExecution{State: proto.ExecutionOffline, Source: "runtime"}
			},
			func(f *sameProcessRelayFixture, _ *proto.Session) {
				f.host.execution = proto.AssistantExecution{State: proto.ExecutionStopped, Source: "runtime", RuntimeConnected: true}
			},
		},
		"process still shutting down": {
			func(f *sameProcessRelayFixture, _ *proto.Session) { f.host.execution.State = proto.ExecutionRunning },
			func(f *sameProcessRelayFixture, _ *proto.Session) { f.host.execution.State = proto.ExecutionStopped },
		},
		"history unreadable": {
			func(f *sameProcessRelayFixture, _ *proto.Session) {
				f.host.readErr = map[string]error{assistantwire.DeviceSessionItems: failed}
			},
			func(f *sameProcessRelayFixture, _ *proto.Session) { f.host.readErr = nil },
		},
		"input not in the history yet": {
			func(f *sameProcessRelayFixture, _ *proto.Session) {
				f.later, f.host.items = f.host.items, []proto.Item{}
			},
			func(f *sameProcessRelayFixture, _ *proto.Session) { f.host.items = f.later },
		},
		"background flag not cleared": {
			func(f *sameProcessRelayFixture, end *proto.Session) {
				end.BackgroundWorking, f.host.historyRow.BackgroundWorking = true, true
			},
			func(f *sameProcessRelayFixture, _ *proto.Session) { f.host.historyRow.BackgroundWorking = false },
		},
		"runtime queue": {
			func(f *sameProcessRelayFixture, end *proto.Session) {
				end.Queued, f.host.historyRow.Queued = []string{"next"}, []string{"next"}
			},
			func(f *sameProcessRelayFixture, _ *proto.Session) { f.host.historyRow.Queued = nil },
		},
		"manager relay queue": {
			func(f *sameProcessRelayFixture, _ *proto.Session) { f.queued = 1 },
			func(f *sameProcessRelayFixture, _ *proto.Session) { f.queued = 0 },
		},
		"reply ledger unreadable": {
			func(*sameProcessRelayFixture, *proto.Session) { attempted = failed },
			func(*sameProcessRelayFixture, *proto.Session) { attempted = nil },
		},
	} {
		for mode, settle := range map[string]func(*Component, context.Context, string, proto.Session){
			"turn end":           (*Component).SettleLedger,
			"reconnect or error": (*Component).SettleSameProcessSystemTurn,
		} {
			t.Run(name+"/"+mode, func(t *testing.T) {
				attempted = nil
				f := newSameProcessRelayFixture(t, WithReplyAttempted(func(context.Context, db.TurnExecution) (bool, error) {
					return false, attempted
				}))
				end := proto.Session{
					SessionID: "agy-target", Assistant: true, Status: proto.StatusInterrupted,
					Capabilities: &proto.SessionCapabilities{StopCause: proto.StopRestart},
				}
				tc.block(f, &end)
				settle(f.comp, t.Context(), "m1", end)
				f.age()
				f.comp.Sweep(t.Context(), f.started)
				if row := f.row(); row.State != db.TurnPending || len(f.host.sentMethods) != 0 {
					t.Fatalf("while blocked: state=%q reason=%q sends=%d, want pending/0", row.State, row.Reason, len(f.host.sentMethods))
				}
				tc.unblock(f, &end)
				f.age()
				for range 3 {
					f.comp.Sweep(t.Context(), f.started)
				}
				if row := f.row(); row.State != db.TurnResuming || len(f.host.sentMethods) != 1 || len(f.host.restartNotices) != 0 {
					t.Fatalf("after the block passed: state=%q reason=%q sends=%d notices=%d, want resuming/1/0",
						row.State, row.Reason, len(f.host.sentMethods), len(f.host.restartNotices))
				}
			})
		}
	}
}

// A source that could not be read at the end event is read once more. Its evidence continues the turn, and without any
// the turn leaves the sweep for good.
func TestSameProcessSystemTurnUnreadAtItsEndIsJudgedByTheSweep(t *testing.T) {
	for _, tc := range []struct {
		name  string
		items []proto.Item
		sends int
		state string
	}{
		{"restart notice found", []proto.Item{{
			ID: "sr#0", Seq: 13, TS: time.Now(), Role: "system", Kind: proto.KindNotice,
			Text: "[Notice] All your subagents and background tasks have been stopped due to server restart.",
		}}, 1, db.TurnResuming},
		{"answer found", []proto.Item{{ID: "a#0", Seq: 13, TS: time.Now(), Role: "assistant", Kind: proto.KindText, Text: "Done."}}, 0, db.TurnDone},
		{"nothing found", nil, 0, db.TurnPending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSameProcessRelayFixture(t)
			f.host.items = append(f.host.items, tc.items...)
			f.host.execution.State = proto.ExecutionUnknown
			f.comp.SettleSameProcessSystemTurn(t.Context(), "m1", proto.Session{SessionID: "agy-target", Assistant: true, Status: proto.StatusIdle})
			f.host.execution.State = proto.ExecutionStopped
			f.age()
			f.comp.Sweep(t.Context(), f.started)
			if row := f.row(); row.State != tc.state || len(f.host.sentMethods) != tc.sends {
				t.Fatalf("state=%q reason=%q sends=%d, want %q/%d", row.State, row.Reason, len(f.host.sentMethods), tc.state, tc.sends)
			}
			reads := f.host.reads
			f.age()
			f.comp.Sweep(t.Context(), f.started)
			if tc.state == db.TurnPending && (f.row().Reason != "" || f.host.reads != reads) {
				t.Fatalf("a turn without evidence stays in the sweep: reason=%q reads=%d", f.row().Reason, f.host.reads-reads)
			}
		})
	}
}

// A held turn that works again is judged by its own end, not by the interruption before.
func TestSameProcessHeldTurnThatWorksAgainIsNotContinued(t *testing.T) {
	f := newSameProcessRelayFixture(t)
	f.host.execution.State = proto.ExecutionRunning
	f.comp.SettleSameProcessSystemTurn(t.Context(), "m1", proto.Session{
		SessionID: "agy-target", Assistant: true, Status: proto.StatusIdle,
		Capabilities: &proto.SessionCapabilities{StopCause: proto.StopRestart},
	})
	if f.row().Reason != heldByRestart {
		t.Fatalf("reason=%q, want the turn held", f.row().Reason)
	}
	f.age()
	f.host.historyRow.Status = proto.StatusWorking
	reads := f.host.reads
	f.comp.Sweep(t.Context(), f.started)
	if f.row().Reason != "" || f.host.reads != reads {
		t.Fatalf("reason=%q reads=%d, want the turn released without asking the node", f.row().Reason, f.host.reads-reads)
	}
	f.host.historyRow.Status, f.host.execution.State = proto.StatusIdle, proto.ExecutionStopped
	f.comp.SettleLedger(t.Context(), "m1", proto.Session{SessionID: "agy-target", Assistant: true, Status: proto.StatusIdle})
	f.age()
	f.comp.Sweep(t.Context(), f.started)
	if row := f.row(); row.State != db.TurnPending || row.Reason != "" || len(f.host.sentMethods) != 0 {
		t.Fatalf("state=%q reason=%q sends=%d, want pending and nothing sent", row.State, row.Reason, len(f.host.sentMethods))
	}
}

// The wait for a block ends with the time in which the turn may still be continued.
func TestSameProcessHeldTurnDoesNotWaitForever(t *testing.T) {
	end := proto.Session{
		SessionID: "agy-target", Assistant: true, Status: proto.StatusIdle,
		Capabilities: &proto.SessionCapabilities{StopCause: proto.StopRestart},
	}
	t.Run("blocked by queued input", func(t *testing.T) {
		f := newSameProcessRelayFixture(t)
		f.queued = 1
		f.comp.SettleLedger(t.Context(), "m1", end)
		f.store.rows[f.relayKey].CreatedAt = f.started.Add(-time.Hour)
		for i := range f.host.items {
			f.host.items[i].TS = time.Now().Add(-turnResumeMaxIdle - time.Minute)
		}
		f.age()
		f.comp.Sweep(t.Context(), f.started.Add(-2*time.Hour))
		if row := f.row(); row.State != db.TurnNeedsManual || len(f.host.sentMethods) != 0 || len(f.host.restartNotices) != 0 {
			t.Fatalf("state=%q sends=%d notices=%d, want needs_manual/0/0", row.State, len(f.host.sentMethods), len(f.host.restartNotices))
		}
	})
	t.Run("node out of reach", func(t *testing.T) {
		f := newSameProcessRelayFixture(t)
		f.host.execution.State = proto.ExecutionUnknown
		f.comp.SettleLedger(t.Context(), "m1", end)
		f.store.rows[f.relayKey].UpdatedAt = time.Now().Add(-turnResumeMaxIdle - time.Minute)
		f.comp.Sweep(t.Context(), f.started)
		if row := f.row(); row.State != db.TurnPending || row.Reason != "" {
			t.Fatalf("state=%q reason=%q, want pending and released", row.State, row.Reason)
		}
	})
}

// Two settlements judge the same pending row. The first one's continuation is refused before the second one writes its
// checkpoint: the second must not erase the refusal, which is what allows the one retry.
func TestSameProcessStaleSettlementKeepsARefusal(t *testing.T) {
	f := newSameProcessRelayFixture(t)
	f.host.sendErr = launcherPending
	end := proto.Session{
		SessionID: "agy-target", Assistant: true, Status: proto.StatusIdle,
		Capabilities: &proto.SessionCapabilities{StopCause: proto.StopRestart},
	}
	f.store.beforeCheckpoint = func() { f.comp.SettleLedger(t.Context(), "m1", end) }
	f.comp.SettleLedger(t.Context(), "m1", end)
	if row := f.row(); row.State != db.TurnRecoverable || row.Reason != db.TurnResumeRefused || len(f.host.sentMethods) != 1 {
		t.Fatalf("state=%q reason=%q sends=%d, want recoverable/refused/1", row.State, row.Reason, len(f.host.sentMethods))
	}
	f.host.sendErr = nil
	f.age()
	f.comp.Sweep(t.Context(), f.started)
	if row := f.row(); row.State != db.TurnResuming || len(f.host.sentMethods) != 2 {
		t.Fatalf("state=%q reason=%q sends=%d, want the retry sent", row.State, row.Reason, len(f.host.sentMethods))
	}
}
