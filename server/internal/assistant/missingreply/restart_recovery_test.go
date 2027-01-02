package missingreply

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/assistant/turnresume"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// recoveryFixture wires both recoveries to one real ledger and one fake node, as the assistant root does.
type recoveryFixture struct {
	t       *testing.T
	d       *db.DB
	sql     *pgx.Conn
	h       *fakeHost
	proc    string // what assistant.execution answers
	sends   int    // automatic continuations
	asks    int    // ordinary "answer again"
	onRead  func() // runs right after the scan read ReplyAttempted
	status  string // the session status the node lists; "" lists none
	turns   *turnresume.Component
	replies *Component
	started time.Time
}

const (
	testMachine = "server"
	testChat    = "chat"
	testInput   = "owner-1"
)

// newRecovery records one owner input admitted age before now, for a manager that started at started.
func newRecovery(t *testing.T, age time.Duration, started time.Time, items ...proto.Item) *recoveryFixture {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	url, cleanup, err := dbtest.Own(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	d, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	sql, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sql.Close(context.Background()) })
	f := &recoveryFixture{t: t, d: d, sql: sql, proc: proto.ExecutionStopped, h: &fakeHost{FakeBase: platformtest.NewBase(t)}}
	f.h.SetStore(d)
	f.h.SetHello(assistantwire.Hello{Locale: "en"})
	f.h.page = items
	if err := d.AdoptConversation(ctx, testMachine, testChat, "segment-1", "claude", "source-one"); err != nil {
		t.Fatal(err)
	}
	if err := d.RecordOwnerTurnInput(ctx, testMachine, testChat, testInput, 1, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE conversation_turn_executions SET created_at=$1,updated_at=$1`, time.Now().Add(-age))
	f.h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		switch method {
		case assistantwire.DeviceSessionSendOnce:
			f.sends++
		case assistantwire.DeviceAssistantAnswerAgain:
			if f.proc != proto.ExecutionRunning { // node/turnresume/answeragain.go: no live process
				return nil, errors.New("the conversation process is unavailable for a follow-up")
			}
			f.asks++
		}
		return nil, nil
	})
	f.restart(started)
	return f
}

func (f *recoveryFixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.sql.Exec(f.t.Context(), q, args...); err != nil {
		f.t.Fatal(err)
	}
}

// restart builds both components as the manager that started at started does.
func (f *recoveryFixture) restart(started time.Time) {
	f.started = started
	h, d := f.h, f.d
	attempted := ReplyAttempted(h)
	turnHost := turnresume.NewHost(h,
		turnresume.WithReadOnlyPhysical(func(_ context.Context, _, method string, _ any) (json.RawMessage, error) {
			if method == "assistant.execution" {
				return json.Marshal(proto.AssistantExecution{State: f.proc, Source: "native"})
			}
			return json.Marshal(map[string]any{"items": h.page, "has_more": false})
		}),
		turnresume.WithSameMachine(func(a, b string) bool { return a == b }),
		turnresume.WithHistorySession(func(context.Context, string, string) (proto.Session, bool) {
			return proto.Session{SessionID: testChat, Assistant: true, Status: f.status}, f.status != ""
		}),
		turnresume.WithFinishRestart(RestartNotice(h, nil)),
		turnresume.WithReplyAttempted(func(ctx context.Context, t db.TurnExecution) (bool, error) {
			ok, err := attempted(ctx, t)
			if f.onRead != nil {
				f.onRead()
			}
			return ok, err
		}))
	f.turns = turnresume.New(turnHost)
	f.replies = NewWired(h, h, WithProcessLive(turnresume.ProcessRunning(turnHost)), WithManagerStart(started), WithHistorySource(h.HistorySource), WithQueuedFor(h.QueuedFor),
		WithHeldBy(h.HeldBy), WithSendParams(h.SendParams), WithClaimReply(h.ClaimReply),
		WithAppendFeedOnce(func(ctx context.Context, id, conv, kind, ref string, body any) (bool, error) {
			raw, err := json.Marshal(body)
			if err != nil {
				return false, err
			}
			return true, d.AppendFeed(ctx, db.FeedRow{ID: id, Conversation: conv, At: time.Now().UTC(), Kind: kind, Ref: ref, Body: raw})
		}))
}

// ended is what assistantTurnSettled does with an end event, in its order.
func (f *recoveryFixture) ended() {
	sess := proto.Session{SessionID: testChat, Assistant: true, Status: proto.StatusIdle}
	f.turns.SettleLedger(f.t.Context(), testMachine, sess)
	f.replies.RecoverSettled(f.t.Context(), testMachine, sess)
}

func (f *recoveryFixture) sweep() { f.turns.Sweep(f.t.Context(), f.started) }

func (f *recoveryFixture) state() (state, reason string, notices int) {
	f.t.Helper()
	if err := f.sql.QueryRow(f.t.Context(), `SELECT state,reason,(SELECT count(*) FROM assistant_feed WHERE kind='notice')
	 FROM conversation_turn_executions WHERE client_msg_id=$1`, testInput).Scan(&state, &reason, &notices); err != nil {
		f.t.Fatal(err)
	}
	return state, reason, notices
}

// visible fails when the user got neither an answer attempt nor a notice.
func (f *recoveryFixture) visible(what string) {
	f.t.Helper()
	state, reason, notices := f.state()
	f.t.Logf("%s: state=%s reason=%q continuations=%d follow-ups=%d notices=%d", what, state, reason, f.sends, f.asks, notices)
	if f.sends+f.asks+notices != 1 {
		f.t.Errorf("%s: want exactly one continuation, follow-up or notice", what)
	}
}

func ownerItem(at time.Time) proto.Item {
	return proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: testInput, Text: "check the logs", TS: at}
}
func useItem(id, name string, at time.Time) proto.Item {
	return proto.Item{ID: id + "#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: id, ToolName: name, TS: at}
}
func resultItem(id, text string, at time.Time) proto.Item {
	return proto.Item{ID: id + "r#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: id, Text: text, TS: at}
}

// Only the hub restarted; the resident node's process went on and ended the turn without an answer.
func TestRestartOfHubAloneAsksWhenTurnEndsSilent(t *testing.T) {
	now := time.Now()
	items := []proto.Item{ownerItem(now.Add(-5 * time.Minute)), useItem("t1", "Read", now.Add(-4*time.Minute)), resultItem("t1", "ok", now.Add(-time.Minute)),
		{ID: "a4#0", Seq: 4, Role: "assistant", Kind: proto.KindThinking, Text: "No response requested.", TS: now}}
	run := func(t *testing.T, started time.Time) {
		f := newRecovery(t, 5*time.Minute, started, items...)
		f.status = proto.StatusIdle
		f.proc = proto.ExecutionRunning // node/assistant_execution.go: a live process reads running, idle or not
		f.replies.RememberInput(t.Context(), testMachine, testChat, testInput, now.Add(-5*time.Minute))
		f.ended()
		for range 4 {
			f.sweep()
		}
		f.visible("turn ended, process idle but alive")
		f.proc, f.status = proto.ExecutionStopped, proto.StatusOffline // node/assistant_reap.go: let go after 20 idle minutes
		f.sweep()
		t.Logf("after the idle process was let go: continuations=%d", f.sends)
	}
	t.Run("no restart", func(t *testing.T) { run(t, now.Add(-time.Hour)) })
	t.Run("hub restarted during the turn", func(t *testing.T) { run(t, now.Add(-2*time.Minute)) })
}

// The recheck after the first inventory runs between the scan's budget read and its claim.
func TestRestartRecheckDoesNotRaceScan(t *testing.T) {
	now := time.Now()
	f := newRecovery(t, 5*time.Minute, now.Add(-time.Minute), ownerItem(now.Add(-5*time.Minute)), useItem("t1", "Read", now.Add(-4*time.Minute)), resultItem("t1", "ok", now.Add(-3*time.Minute)))
	f.replies.RememberInput(t.Context(), testMachine, testChat, testInput, now.Add(-5*time.Minute))
	f.h.SetSessions(testMachine, proto.Session{SessionID: testChat, Assistant: true, Status: proto.StatusOffline})
	f.onRead = func() { f.replies.RecheckSession(t.Context(), testMachine, testChat) }
	f.sweep()
	state, _, notices := f.state()
	t.Logf("state=%s continuations=%d notices=%d", state, f.sends, notices)
	if f.sends > 0 && notices > 0 {
		t.Errorf("the owner was told to resend (%d notice) while %d continuation is answering", notices, f.sends)
	}
}

// A system message still queued for the conversation cancels the owner's recovery for good.
func TestRestartWaitsForQueuedRelay(t *testing.T) {
	now := time.Now()
	run := func(t *testing.T, relay bool) {
		f := newRecovery(t, 5*time.Minute, now.Add(-time.Minute), ownerItem(now.Add(-5*time.Minute)), useItem("t1", "Read", now.Add(-4*time.Minute)), resultItem("t1", "ok", now.Add(-3*time.Minute)))
		if relay {
			if err := f.d.EnqueueConversationInput(t.Context(), testMachine, testChat, proto.SegmentOnceIDPrefix+"relay-1", 1, json.RawMessage(`{"method":"session.send","params":{"text":"report"}}`)); err != nil {
				t.Fatal(err)
			}
		}
		f.sweep()
		f.exec(`UPDATE conversation_inputs SET state='accepted'`) // the relay is delivered later
		f.exec(`UPDATE conversation_turn_executions SET updated_at=updated_at-interval '1 minute'`)
		if relay { // its round is now the last exchange; the recheck 60 s after the first inventory sees that
			f.h.page = append(f.h.page, proto.Item{ID: "u9#0", Seq: 9, Role: "user", Kind: proto.KindText, From: "other-chat", Text: "report"},
				proto.Item{ID: "a10#0", Seq: 10, Role: "assistant", Kind: proto.KindText, Text: "Noted the report."})
		}
		f.replies.RememberInput(t.Context(), testMachine, testChat, testInput, now.Add(-5*time.Minute))
		f.h.SetSessions(testMachine, proto.Session{SessionID: testChat, Assistant: true, Status: proto.StatusIdle})
		if relay {
			f.replies.RecheckSession(t.Context(), testMachine, testChat)
		}
		f.sweep()
		f.visible("scan with a queued relay, then after its delivery")
	}
	t.Run("nothing queued", func(t *testing.T) { run(t, false) })
	t.Run("relay queued", func(t *testing.T) { run(t, true) })
}

// A turn that reached the owner through notify_user ended normally; a later deploy must not run it again.
func TestRestartLeavesTurnFinishedByNotify(t *testing.T) {
	now := time.Now()
	f := newRecovery(t, 5*time.Minute, now.Add(-time.Hour), ownerItem(now.Add(-5*time.Minute)), useItem("t1", "mcp__persona__notify_user", now.Add(-4*time.Minute)), resultItem("t1", `{"ok":true}`, now.Add(-4*time.Minute)))
	f.replies.RememberInput(t.Context(), testMachine, testChat, testInput, now.Add(-5*time.Minute))
	if !transcript.HasUserVisibleAction(f.h.page) {
		t.Fatal("the fixture is not a user-visible action")
	}
	f.ended()
	state, _, notices := f.state()
	t.Logf("after the normal end: state=%s follow-ups=%d notices=%d", state, f.asks, notices)
	f.restart(now) // an unrelated deploy four minutes later
	f.sweep()
	state, _, notices = f.state()
	t.Logf("after the deploy: state=%s continuations=%d notices=%d", state, f.sends, notices)
	if f.sends+notices > 0 {
		t.Errorf("a finished turn was recovered again: continuations=%d notices=%d", f.sends, notices)
	}
}

// The transcript is readable and does not hold the input, which was admitted over 30 minutes before the start.
func TestRestartReportsLostInput(t *testing.T) {
	now := time.Now()
	earlier := proto.Item{ID: "u0#0", Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: "owner-0", Text: "start the long job", TS: now.Add(-time.Hour)}
	run := func(t *testing.T, age time.Duration) {
		f := newRecovery(t, age, now, earlier, useItem("t1", "Bash", now.Add(-50*time.Minute)))
		for _, row := range [][3]string{{testMachine, testChat, "original words"}, {testMachine, "other", "wrong chat"}, {"other", testChat, "wrong machine"}} {
			if !sharedelegation.RecordAssistantOwnerText(t.Context(), f.d, row[0], row[1], testInput, row[2]) {
				t.Fatal("failed to record input")
			}
		}
		f.sweep()
		if _, _, count := f.state(); count != 0 {
			t.Fatal("reported loss before the grace period")
		}
		f.exec(`UPDATE conversation_turn_executions SET updated_at=updated_at-interval '4 minutes'`)
		for range 3 {
			f.sweep()
		}
		f.visible("scans before and after the wait")
		var text string
		if err := f.sql.QueryRow(t.Context(), `SELECT body->>'text' FROM assistant_feed WHERE kind='notice'`).Scan(&text); err != nil || !strings.Contains(text, "didn’t reach") || !strings.HasSuffix(text, "\noriginal words") || strings.Contains(text, "wrong") {
			t.Fatalf("undelivered input notice %q: %v", text, err)
		}
	}
	t.Run("sent 10 minutes before", func(t *testing.T) { run(t, 10*time.Minute) })
	t.Run("sent 40 minutes before", func(t *testing.T) { run(t, 40*time.Minute) })
}

// A turn idle for over 30 minutes is not continued, but its owner still hears about it.
func TestRestartReportsTurnIdleBeforeIt(t *testing.T) {
	now := time.Now()
	t.Run("one tool ran 31 minutes until the restart", func(t *testing.T) {
		f := newRecovery(t, 32*time.Minute, now, ownerItem(now.Add(-32*time.Minute)), useItem("t1", "Bash", now.Add(-31*time.Minute)))
		f.sweep()
		f.visible("long tool")
	})
	t.Run("one tool ran 29 minutes until the restart", func(t *testing.T) {
		f := newRecovery(t, 30*time.Minute, now, ownerItem(now.Add(-30*time.Minute)), useItem("t1", "Bash", now.Add(-29*time.Minute)))
		f.sweep()
		f.visible("shorter tool")
	})
	t.Run("the machine was off for 31 minutes", func(t *testing.T) {
		f := newRecovery(t, 33*time.Minute, now, ownerItem(now.Add(-33*time.Minute)), useItem("t1", "Read", now.Add(-32*time.Minute)), resultItem("t1", "ok", now.Add(-31*time.Minute)))
		f.sweep()
		f.visible("downtime")
	})
	t.Run("node offline after the first restart, second restart 40 minutes later", func(t *testing.T) {
		f := newRecovery(t, 42*time.Minute, now.Add(-40*time.Minute), ownerItem(now.Add(-42*time.Minute)), useItem("t1", "Read", now.Add(-41*time.Minute)), resultItem("t1", "ok", now.Add(-41*time.Minute)))
		f.proc = proto.ExecutionUnknown
		f.sweep()
		f.proc = proto.ExecutionStopped
		f.restart(now)
		f.sweep()
		f.visible("second restart")
	})
}

// A supervisor's report delivered into the conversation after the kill carries Persona's own once-only id
// (logical_calls.go: "segment-once:" + once_id). It is not a newer message of the owner.
func TestRestartIgnoresDeliveredRelay(t *testing.T) {
	now := time.Now()
	run := func(t *testing.T, relayID string) {
		f := newRecovery(t, 5*time.Minute, now.Add(-2*time.Minute), ownerItem(now.Add(-5*time.Minute)), useItem("t1", "Read", now.Add(-4*time.Minute)), resultItem("t1", "ok", now.Add(-3*time.Minute)),
			proto.Item{ID: "u9#0", Seq: 9, Role: "user", Kind: proto.KindText, ClientMsgID: relayID, Text: "Task report: the build finished.", TS: now.Add(-time.Minute)},
			proto.Item{ID: "a10#0", Seq: 10, Role: "assistant", Kind: proto.KindText, Text: "Noted the report.", TS: now})
		f.replies.RememberInput(t.Context(), testMachine, testChat, testInput, now.Add(-5*time.Minute))
		f.h.SetSessions(testMachine, proto.Session{SessionID: testChat, Assistant: true, Status: proto.StatusIdle})
		f.ended()
		f.replies.RecheckSession(t.Context(), testMachine, testChat)
		f.sweep()
		f.visible("a report was delivered before the scan")
	}
	t.Run("report without an id", func(t *testing.T) { run(t, "") })
	t.Run("report with its once-only id", func(t *testing.T) { run(t, proto.SegmentOnceIDPrefix+"relay-1") })
}

// Concurrent settlement of an interrupted same-process cross-conversation relay turn against a real
// Postgres ledger sends at most one continuation, leaves missingreply passive, and lets the periodic
// sweep close an expired current-process resuming row to needs_manual without an owner restart notice.
func TestPostgresSameProcessRelayConcurrentSettleAndExpirySweep(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	url, cleanup, err := dbtest.Own(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	d, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	sql, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sql.Close(context.Background()) })

	started := time.Now().Add(-10 * time.Minute)
	now := time.Now()
	relayID := "relay-pg-1"
	ledgerID := transcript.SystemTurnClientIDPrefix + relayID
	relayText := prompts.RelayMessageText(
		"Investigate the failure and send the result back.",
		&proto.MessageSource{
			Kind:           proto.SourceConversation,
			ConversationID: "conv-origin",
			Title:          "Origin",
			OwnerQuoted:    true,
		},
		relayID,
	)
	items := []proto.Item{
		{ID: "u1#0", Seq: 1, TS: now.Add(-time.Minute), Role: "user", Kind: proto.KindText, Text: relayText},
		{ID: "t2#0", Seq: 2, TS: now.Add(-50 * time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "Read"},
		{ID: "r3#0", Seq: 3, TS: now.Add(-45 * time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "ok"},
	}

	h := &fakeHost{FakeBase: platformtest.NewBase(t), page: items}
	h.SetStore(d)
	h.SetHello(assistantwire.Hello{Locale: "en"})
	if err := d.AdoptConversation(ctx, testMachine, testChat, "segment-1", "agy|runtime:antigravity", "agy"); err != nil {
		t.Fatal(err)
	}
	if err := d.RecordSystemTurnInput(ctx, testMachine, testChat, ledgerID, 1, nil, nil, nil); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var sends, asks atomic.Int64
	var sentContID, sentContText string
	h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
		switch method {
		case assistantwire.DeviceSessionSendOnce:
			sends.Add(1)
			if p, ok := params.(map[string]any); ok {
				mu.Lock()
				sentContID, _ = p["client_msg_id"].(string)
				sentContText, _ = p["text"].(string)
				mu.Unlock()
			}
		case assistantwire.DeviceAssistantAnswerAgain:
			asks.Add(1)
		}
		return nil, nil
	})

	var pageMu sync.RWMutex
	readItems := func() []proto.Item {
		pageMu.RLock()
		defer pageMu.RUnlock()
		return append([]proto.Item(nil), h.page...)
	}

	turnHost := turnresume.NewHost(h,
		turnresume.WithReadOnlyPhysical(func(_ context.Context, _, method string, _ any) (json.RawMessage, error) {
			if method == "assistant.execution" {
				return json.Marshal(proto.AssistantExecution{
					State:            proto.ExecutionStopped,
					Source:           "runtime",
					Harness:          "agy",
					RuntimeConnected: true,
				})
			}
			return json.Marshal(map[string]any{"items": readItems(), "has_more": false})
		}),
		turnresume.WithSameMachine(func(a, b string) bool { return a == b }),
		turnresume.WithHistorySession(func(context.Context, string, string) (proto.Session, bool) {
			return proto.Session{
				SessionID:     testChat,
				Assistant:     true,
				Agent:         "agy",
				Status:        proto.StatusIdle,
				TurnError:     "agy acp exited (SIGTERM)",
				TurnErrorKind: proto.TurnErrorStopped,
			}, true
		}),
		turnresume.WithFinishRestart(RestartNotice(h, nil)),
		turnresume.WithReplyAttempted(ReplyAttempted(h)),
		turnresume.WithQueuedFor(h.QueuedFor),
	)
	turns := turnresume.New(turnHost)
	replies := NewWired(h, h,
		WithProcessLive(turnresume.ProcessRunning(turnHost)),
		WithManagerStart(started),
		WithHistorySource(h.HistorySource),
		WithQueuedFor(h.QueuedFor),
		WithHeldBy(h.HeldBy),
		WithSendParams(h.SendParams),
		WithClaimReply(h.ClaimReply),
		WithAppendFeedOnce(func(ctx context.Context, id, conv, kind, ref string, body any) (bool, error) {
			raw, err := json.Marshal(body)
			if err != nil {
				return false, err
			}
			return true, d.AppendFeed(ctx, db.FeedRow{ID: id, Conversation: conv, At: time.Now().UTC(), Kind: kind, Ref: ref, Body: raw})
		}),
	)

	end := proto.Session{
		SessionID:     testChat,
		Assistant:     true,
		Status:        proto.StatusIdle,
		TurnError:     "agy acp exited (SIGTERM)",
		TurnErrorKind: proto.TurnErrorStopped,
	}

	// Race 8 concurrent settlement calls against the real Postgres ledger.
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			<-start
			turns.SettleLedger(ctx, testMachine, end)
		})
	}
	close(start)
	wg.Wait()

	// Ordinary missingreply path must not act on sourced relay input.
	replies.RecoverSettled(ctx, testMachine, proto.Session{SessionID: testChat, Assistant: true, Status: proto.StatusIdle})

	readState := func() (state string, autoResume, attempt, notices int) {
		t.Helper()
		if err := sql.QueryRow(ctx, `SELECT state, auto_resume_count, attempt,
		  (SELECT count(*) FROM assistant_feed WHERE kind='notice')
		  FROM conversation_turn_executions WHERE client_msg_id=$1`, ledgerID).
			Scan(&state, &autoResume, &attempt, &notices); err != nil {
			t.Fatal(err)
		}
		return
	}

	state, autoResume, attempt, notices := readState()
	if sends.Load() != 1 || asks.Load() != 0 || state != db.TurnResuming || autoResume != 1 || attempt != 1 || notices != 0 {
		t.Fatalf("after concurrent settle: sends=%d asks=%d state=%q auto=%d attempt=%d notices=%d",
			sends.Load(), asks.Load(), state, autoResume, attempt, notices)
	}
	if !transcript.IsAutoResumeContinuationID(sentContID) {
		t.Fatalf("continuation client_msg_id=%q, want turn-resume: prefix", sentContID)
	}

	// Before claim expiry, periodic sweep in the same process does not settle the row.
	turns.Sweep(ctx, started)
	state, _, _, notices = readState()
	if state != db.TurnResuming || sends.Load() != 1 || notices != 0 {
		t.Fatalf("before claim expiry: state=%q sends=%d notices=%d", state, sends.Load(), notices)
	}

	// Simulate the continuation stalling/exiting without a final answer and its claim expiring.
	pageMu.Lock()
	h.page = append(h.page,
		proto.Item{ID: "cont#0", Seq: 4, TS: now.Add(-2 * time.Minute), Role: "user", Kind: proto.KindText, ClientMsgID: sentContID, Text: sentContText},
	)
	pageMu.Unlock()
	if _, err := sql.Exec(ctx, `UPDATE conversation_turn_executions
	  SET claim_expires_at = now() - interval '1 minute', updated_at = now() - interval '3 minutes'
	  WHERE client_msg_id = $1`, ledgerID); err != nil {
		t.Fatal(err)
	}

	// Periodic sweep in the same process must observe the expired resuming row and close it
	// to needs_manual without writing any owner-facing restart notice.
	for range 2 {
		turns.Sweep(ctx, started)
	}
	state, _, _, notices = readState()
	if state != db.TurnNeedsManual || sends.Load() != 1 || asks.Load() != 0 || notices != 0 {
		t.Fatalf("after claim expiry sweep: state=%q sends=%d asks=%d notices=%d",
			state, sends.Load(), asks.Load(), notices)
	}
}

// A same-process system relay whose end event finds the node still loading is continued by the sweep, and
// one whose first continuation is temporarily refused by the node reopens to recoverable in Postgres and is retried once by the same-process periodic sweep
// once queue blockers clear, never stranding the row.
func TestPostgresSameProcessRelayRefusedReopensAndResumesOnSweep(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	url, cleanup, err := dbtest.Own(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	d, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	sql, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sql.Close(context.Background()) })

	started := time.Now().Add(-10 * time.Minute)
	now := time.Now()
	relayID := "relay-pg-refused-1"
	ledgerID := transcript.SystemTurnClientIDPrefix + relayID
	relayText := prompts.RelayMessageText(
		"Check deployment health and report back.",
		&proto.MessageSource{
			Kind:           proto.SourceConversation,
			ConversationID: "conv-origin",
			Title:          "Origin",
			OwnerQuoted:    true,
		},
		relayID,
	)
	items := []proto.Item{
		{ID: "u1#0", Seq: 1, TS: now.Add(-time.Minute), Role: "user", Kind: proto.KindText, Text: relayText},
		{ID: "t2#0", Seq: 2, TS: now.Add(-50 * time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "Read"},
		{ID: "r3#0", Seq: 3, TS: now.Add(-45 * time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "ok"},
	}

	h := &fakeHost{FakeBase: platformtest.NewBase(t), page: items}
	h.SetStore(d)
	h.SetHello(assistantwire.Hello{Locale: "en"})
	if err := d.AdoptConversation(ctx, testMachine, testChat, "segment-1", "agy|runtime:antigravity", "agy"); err != nil {
		t.Fatal(err)
	}
	if err := d.RecordSystemTurnInput(ctx, testMachine, testChat, ledgerID, 1, nil, nil, nil); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var sentIDs []string
	var failFirst, loading atomic.Bool
	failFirst.Store(true)
	loading.Store(true)
	h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
		if method != assistantwire.DeviceSessionSendOnce {
			return nil, nil
		}
		if p, ok := params.(map[string]any); ok {
			if id, ok := p["client_msg_id"].(string); ok {
				mu.Lock()
				sentIDs = append(sentIDs, id)
				mu.Unlock()
			}
		}
		if failFirst.Swap(false) {
			return nil, &rpc.Error{
				Code:    assistantwire.CodeConversationBusy,
				Message: "refused",
				Data:    json.RawMessage(`{"delivered":"none","retryable":true,"reason":"turn"}`),
			}
		}
		return nil, nil
	})

	turnHost := turnresume.NewHost(h,
		turnresume.WithReadOnlyPhysical(func(_ context.Context, _, method string, _ any) (json.RawMessage, error) {
			if method == "assistant.execution" {
				if loading.Load() {
					return json.Marshal(proto.AssistantExecution{State: proto.ExecutionUnknown})
				}
				return json.Marshal(proto.AssistantExecution{
					State:            proto.ExecutionStopped,
					Source:           "runtime",
					Harness:          "agy",
					RuntimeConnected: true,
				})
			}
			return json.Marshal(map[string]any{"items": items, "has_more": false})
		}),
		turnresume.WithSameMachine(func(a, b string) bool { return a == b }),
		turnresume.WithHistorySession(func(context.Context, string, string) (proto.Session, bool) {
			return proto.Session{SessionID: testChat, Assistant: true, Agent: "agy", Status: proto.StatusIdle}, true
		}),
		turnresume.WithFinishRestart(RestartNotice(h, nil)),
		turnresume.WithReplyAttempted(ReplyAttempted(h)),
		turnresume.WithQueuedFor(h.QueuedFor),
	)
	turns := turnresume.New(turnHost)

	// The only end event comes while the restarted node is still loading its state.
	turns.SettleLedger(ctx, testMachine, proto.Session{
		SessionID:    testChat,
		Assistant:    true,
		Status:       proto.StatusIdle,
		Capabilities: &proto.SessionCapabilities{StopCause: proto.StopRestart},
	})
	age := func() {
		t.Helper()
		if _, err := sql.Exec(ctx, `UPDATE conversation_turn_executions
		  SET updated_at = now() - interval '20 seconds' WHERE client_msg_id = $1`, ledgerID); err != nil {
			t.Fatal(err)
		}
	}
	age()
	turns.Sweep(ctx, started)

	readState := func() (state, reason string, attempt, notices int) {
		t.Helper()
		if err := sql.QueryRow(ctx, `SELECT state, reason, attempt,
		  (SELECT count(*) FROM assistant_feed WHERE kind='notice')
		  FROM conversation_turn_executions WHERE client_msg_id=$1`, ledgerID).
			Scan(&state, &reason, &attempt, &notices); err != nil {
			t.Fatal(err)
		}
		return
	}

	state, reason, attempt, notices := readState()
	if state != db.TurnPending || attempt != 0 || len(sentIDs) != 0 {
		t.Fatalf("while the node loads: state=%q reason=%q attempt=%d sends=%d", state, reason, attempt, len(sentIDs))
	}
	loading.Store(false)
	turns.Sweep(ctx, started)
	state, reason, attempt, notices = readState()
	if state != db.TurnRecoverable || reason != db.TurnResumeRefused || attempt != 1 || notices != 0 {
		t.Fatalf("after first refusal: state=%q reason=%q attempt=%d notices=%d", state, reason, attempt, notices)
	}

	// Age updated_at past turnResumeMinAge as on the next periodic sweep.
	age()

	// While a manager relay is queued, the sweep must respect the gate and keep the row recoverable.
	h.queued = 1
	turns.Sweep(ctx, started)
	state, _, _, _ = readState()
	if state != db.TurnRecoverable || len(sentIDs) != 1 {
		t.Fatalf("sweep with queued relay: state=%q sends=%d, want recoverable/1", state, len(sentIDs))
	}

	// Once cleared, periodic sweep in the same process delivers the second attempt with a new id.
	h.queued = 0
	for range 2 {
		turns.Sweep(ctx, started)
	}
	state, _, attempt, notices = readState()
	if state != db.TurnResuming || attempt != 2 || notices != 0 || len(sentIDs) != 2 {
		t.Fatalf("after sweep retry: state=%q attempt=%d notices=%d sends=%d, want resuming/2/0/2",
			state, attempt, notices, len(sentIDs))
	}
	if sentIDs[0] == sentIDs[1] {
		t.Fatalf("retry reused delivery id %q", sentIDs[0])
	}
}
