package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

var (
	pgTemplateOnce sync.Once
	pgTemplateName string
	pgTemplateErr  error
)

func openSafetyHoldPG(t *testing.T) *db.DB {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := context.Background()
	pgTemplateOnce.Do(func() {
		tplURL, err := dbtest.Template(ctx, base)
		if err != nil {
			pgTemplateErr = err
			return
		}
		d, err := db.Open(ctx, tplURL, db.AllSets)
		if err != nil {
			pgTemplateErr = err
			return
		}
		d.Close()
		parsed, err := url.Parse(tplURL)
		if err != nil {
			pgTemplateErr = err
			return
		}
		pgTemplateName = strings.TrimPrefix(parsed.Path, "/")
	})
	if pgTemplateErr != nil {
		t.Fatalf("dbtest.Template: %v", pgTemplateErr)
	}
	copyURL, err := dbtest.Copy(ctx, base, pgTemplateName)
	if err != nil {
		t.Fatalf("dbtest.Copy: %v", err)
	}
	d, err := db.Open(ctx, copyURL, db.AllSets)
	if err != nil {
		_ = dbtest.Return(ctx, base, copyURL)
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() {
		d.Close()
		_ = dbtest.Return(context.Background(), base, copyURL)
	})
	return d
}

func seedPGSetting(t *testing.T, d *db.DB, key string, value any) {
	t.Helper()
	if err := d.PutSetting(context.Background(), key, value); err != nil {
		t.Fatalf("PutSetting(%q): %v", key, err)
	}
}

func pgQueueLen(t *testing.T, d *db.DB, conv string) int {
	t.Helper()
	var doc struct {
		Queue map[string][]json.RawMessage `json:"queue"`
	}
	if _, err := d.Setting(context.Background(), relaySettingKey, &doc); err != nil {
		t.Fatalf("read relay setting: %v", err)
	}
	return len(doc.Queue[conv])
}

func (h *setupTestHub) cloneSessions() []proto.Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]proto.Session(nil), h.sessions...)
}

func (h *setupTestHub) replaceSessions(next []proto.Session) []proto.Session {
	h.mu.Lock()
	h.sessions = append([]proto.Session(nil), next...)
	out := append([]proto.Session(nil), h.sessions...)
	h.mu.Unlock()
	return out
}

func postResumeUpdates(svc *assistant.Service, convID string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/"+convID+"/relays/deliver", nil)
	req.Header.Set(assistant.RoleHeader, "full")
	out := httptest.NewRecorder()
	svc.ServeHTTP(out, req)
	return out
}

func makeTenAutomaticMessages(now time.Time) []map[string]any {
	var queued []map[string]any
	for i := range 10 {
		at := now.Add(time.Duration(i-10) * time.Second)
		switch i % 3 {
		case 0:
			queued = append(queued, map[string]any{
				"from": "supervise", "from_title": "Supervision", "tool": "supervise",
				"text": fmt.Sprintf("supervision update %d", i), "at": at, "queued_at": at,
			})
		case 1:
			queued = append(queued, map[string]any{
				"from": "conv_main", "from_title": "Main", "tool": "conversation_send",
				"text": fmt.Sprintf("relayed message %d", i), "at": at, "queued_at": at,
			})
		default:
			queued = append(queued, map[string]any{
				"from": fmt.Sprintf("todo_%d", i), "from_title": "Task", "tool": "task_notice",
				"state": "done", "text": fmt.Sprintf("task notice %d", i), "at": at, "queued_at": at,
			})
		}
	}
	return queued
}

// TestSafetyRefusalHoldsTenAutomaticMessagesPostgres verifies that once a conversation's latest turn ended in a
// provider safety refusal, ten automatic messages (supervision, conversation relays, and notices) start zero turns
// and notify the owner at most once. This test fails on the merge base before safety-refusal holding is implemented.
func TestSafetyRefusalHoldsTenAutomaticMessagesPostgres(t *testing.T) {
	pg := openSafetyHoldPG(t)
	clock := newFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	seedPGSetting(t, pg, "assistant", map[string]any{"machine_id": "server", "main": "conv_main"})

	hub := newSetupTestHub(clock)
	hub.sessions = []proto.Session{
		{SessionID: "conv_main", MachineID: "server", Assistant: true, Cwd: "/home/u/.persona/assistant", Status: proto.StatusIdle, Title: "Main"},
		{
			SessionID: "conv_refused",
			MachineID: "server",
			Assistant: true,
			Cwd:       "/home/u/.persona/assistant",
			Status:    proto.StatusDone,
			State:     proto.StateIdle,
			Title:     "Refused Chat",
			TurnError: "The model's safeguards flagged this request.",
			UpdatedAt: clock.Now(),
			Rev:       10,
		},
	}
	seedPGSetting(t, pg, relaySettingKey, map[string]any{
		"queue": map[string]any{"conv_refused": makeTenAutomaticMessages(clock.Now())},
	})

	svc := assistant.New(assistant.Options{
		Hub:      hub,
		Store:    func() assistant.Store { return pg },
		Modules:  []modapi.Module{},
		RelayNow: clock.Now,
		Logf:     func(string, ...any) {},
	})
	t.Cleanup(func() { svc.Close() })

	// Repeated session updates with raw node rows (Assistant unset, as nodes report them) must never wake the held
	// conversation or send repeat owner alerts.
	for range 3 {
		rows := hub.cloneSessions()
		for i := range rows {
			rows[i].Assistant = false
		}
		svc.SessionsChanged(context.Background(), assistant.DeviceSessions{MachineID: "server", Sessions: rows})
	}
	waitUntil(t, "owner notified once", func() bool { return len(hub.pushSnapshot()) == 1 })

	if got := hub.attemptCount("conv_refused"); got != 0 {
		t.Fatalf("expected 0 turns started on safety-refused conversation after 10 automatic messages, got %d", got)
	}
	if qLen := pgQueueLen(t, pg, "conv_refused"); qLen != 10 {
		t.Fatalf("expected all 10 automatic messages to stay queued in Postgres, got %d", qLen)
	}
	if pushes := hub.pushSnapshot(); len(pushes) != 1 {
		t.Fatalf("expected owner notified once per hold, got %d pushes: %+v", len(pushes), pushes)
	}
}

// TestSafetyRefusalOwnerMessageAlwaysGoesThroughAndNormalTurnReleasesPostgres verifies:
// - owner messages always go through during a hold (SendParams succeeds without refusal hold blocking),
// - completing a later turn normally releases the hold and folds the queued backlog into one digest.
func TestSafetyRefusalOwnerMessageAlwaysGoesThroughAndNormalTurnReleasesPostgres(t *testing.T) {
	pg := openSafetyHoldPG(t)
	clock := newFakeClock(time.Now().UTC())
	seedPGSetting(t, pg, "assistant", map[string]any{"machine_id": "server", "main": "conv_main"})

	hub := newSetupTestHub(clock)
	hub.sessions = []proto.Session{
		{SessionID: "conv_main", MachineID: "server", Assistant: true, Cwd: "/home/u/.persona/assistant", Status: proto.StatusIdle, Title: "Main"},
		{
			SessionID: "conv_refused",
			MachineID: "server",
			Assistant: true,
			Cwd:       "/home/u/.persona/assistant",
			Status:    proto.StatusDone,
			State:     proto.StateIdle,
			Title:     "Refused Chat",
			TurnError: "The model's safeguards flagged this request.",
			UpdatedAt: clock.Now(),
			Rev:       10,
		},
	}
	seedPGSetting(t, pg, relaySettingKey, map[string]any{
		"queue": map[string]any{"conv_refused": []map[string]any{
			{"from": "conv_main", "from_title": "Main", "tool": "conversation_send", "text": "update alpha", "at": clock.Now().Add(-3 * time.Second), "queued_at": clock.Now().Add(-3 * time.Second)},
			{"from": "todo_1", "from_title": "Task 1", "tool": "task_notice", "state": "done", "text": "update beta", "at": clock.Now().Add(-2 * time.Second), "queued_at": clock.Now().Add(-2 * time.Second)},
			{"from": "todo_2", "from_title": "Task 2", "tool": "task_notice", "state": "done", "text": "update gamma", "at": clock.Now().Add(-1 * time.Second), "queued_at": clock.Now().Add(-1 * time.Second)},
		}},
	})

	svc := assistant.New(assistant.Options{
		Hub:      hub,
		Store:    func() assistant.Store { return pg },
		Modules:  []modapi.Module{},
		RelayNow: clock.Now,
		Logf:     func(string, ...any) {},
	})
	t.Cleanup(func() { svc.Close() })

	ctx := context.Background()
	svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.cloneSessions()})
	waitUntil(t, "hold observed", func() bool { return len(hub.pushSnapshot()) == 1 })
	if got := hub.attemptCount("conv_refused"); got != 0 {
		t.Fatalf("expected 0 automatic turns while held, got %d", got)
	}

	// Owner sends a message during the hold: SendParams must succeed cleanly.
	params, err := svc.SendParams(ctx, assistant.SendParams{
		MachineID: "server",
		SessionID: "conv_refused",
		Human:     true,
		Params:    map[string]any{"text": "Let's try a different topic."},
	})
	if err != nil {
		t.Fatalf("owner SendParams must always go through during a hold, got err: %v", err)
	}
	if params["text"] == nil || !strings.Contains(fmt.Sprint(params["text"]), "Let's try a different topic.") {
		t.Fatalf("unexpected owner SendParams: %+v", params)
	}
	svc.UserSpokeMessage(ctx, assistant.SessionRef{MachineID: "server", SessionID: "conv_refused"}, "Let's try a different topic.", "owner-msg-1", true)

	// Observe the owner's turn running, then completing normally (TurnError cleared, Rev incremented).
	running := hub.cloneSessions()
	running[1].Status = proto.StatusWorking
	running[1].UpdatedAt = clock.Advance(time.Second)
	svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.replaceSessions(running)})

	clock.Advance(3 * time.Minute)
	next := hub.cloneSessions()
	next[1].Status = proto.StatusDone
	next[1].TurnError = ""
	next[1].LastText = "Sure, happy to help with that."
	next[1].Rev = 11
	next[1].UpdatedAt = clock.Now()
	sessions := hub.replaceSessions(next)

	svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: sessions})
	waitUntil(t, "folded backlog delivered once after normal turn", func() bool {
		return hub.attemptCount("conv_refused") == 1 && pgQueueLen(t, pg, "conv_refused") == 0
	})
	attempts := hub.attemptsFor("conv_refused")
	if len(attempts) != 1 {
		t.Fatalf("expected 1 folded digest delivery, got %d", len(attempts))
	}
	for _, want := range []string{"update alpha", "update beta", "update gamma"} {
		if !strings.Contains(attempts[0].Text, want) {
			t.Fatalf("folded digest missing %q:\n%s", want, attempts[0].Text)
		}
	}
}

// TestSafetyRefusalReleaseByRewindPostgres verifies that rewinding a refused conversation clears the hold
// and delivers the folded backlog once.
func TestSafetyRefusalReleaseByRewindPostgres(t *testing.T) {
	pg := openSafetyHoldPG(t)
	clock := newFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	seedPGSetting(t, pg, "assistant", map[string]any{"machine_id": "server", "main": "conv_main"})

	hub := newSetupTestHub(clock)
	hub.sessions = []proto.Session{
		{SessionID: "conv_main", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
		{
			SessionID: "conv_refused",
			MachineID: "server",
			Assistant: true,
			Status:    proto.StatusDone,
			Title:     "Refused Chat",
			TurnError: "Claude Code can't help with this. Start a new session to continue.",
			UpdatedAt: clock.Now(),
			Rev:       10,
		},
	}
	seedPGSetting(t, pg, relaySettingKey, map[string]any{
		"queue": map[string]any{"conv_refused": []map[string]any{
			{"from": "conv_main", "from_title": "Main", "tool": "conversation_send", "text": "backlog item 1", "at": clock.Now().Add(-2 * time.Second), "queued_at": clock.Now().Add(-2 * time.Second)},
			{"from": "todo_9", "from_title": "Task 9", "tool": "task_notice", "state": "done", "text": "backlog item 2", "at": clock.Now().Add(-1 * time.Second), "queued_at": clock.Now().Add(-1 * time.Second)},
		}},
	})

	svc := assistant.New(assistant.Options{
		Hub:      hub,
		Store:    func() assistant.Store { return pg },
		Modules:  []modapi.Module{},
		RelayNow: clock.Now,
		Logf:     func(string, ...any) {},
	})
	t.Cleanup(func() { svc.Close() })

	ctx := context.Background()
	svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.cloneSessions()})
	waitUntil(t, "rewind test hold observed", func() bool { return len(hub.pushSnapshot()) == 1 })
	if got := hub.attemptCount("conv_refused"); got != 0 {
		t.Fatalf("expected 0 turns while held, got %d", got)
	}

	// Simulate rewind clearing the refused turn on the node and publishing the rewound session state.
	next := hub.cloneSessions()
	next[1].TurnError = ""
	next[1].Rev = 8 // rewound back before the refused turn
	next[1].UpdatedAt = clock.Advance(10 * time.Second)
	sessions := hub.replaceSessions(next)

	svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: sessions})
	waitUntil(t, "backlog delivered as one digest after rewind", func() bool {
		return hub.attemptCount("conv_refused") == 1 && pgQueueLen(t, pg, "conv_refused") == 0
	})
	attempts := hub.attemptsFor("conv_refused")
	if !strings.Contains(attempts[0].Text, "backlog item 1") || !strings.Contains(attempts[0].Text, "backlog item 2") {
		t.Fatalf("rewind digest missing queued entries:\n%s", attempts[0].Text)
	}
}

// TestSafetyRefusalResumeButtonAndRepeatedRefusalNoLoopPostgres verifies:
//   - clicking "Resume updates" (POST .../relays/deliver) releases ONE folded digest attempt,
//   - if that released digest is refused again, the conversation holds immediately after that single attempt
//     with no loop and no timed retry even as new automatic messages arrive.
func TestSafetyRefusalResumeButtonAndRepeatedRefusalNoLoopPostgres(t *testing.T) {
	pg := openSafetyHoldPG(t)
	clock := newFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	seedPGSetting(t, pg, "assistant", map[string]any{"machine_id": "server", "main": "conv_main"})

	hub := newSetupTestHub(clock)
	hub.sessions = []proto.Session{
		{SessionID: "conv_main", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
		{
			SessionID: "conv_refused",
			MachineID: "server",
			Assistant: true,
			Status:    proto.StatusDone,
			Title:     "Refused Chat",
			TurnError: "The model's safeguards flagged this request.",
			UpdatedAt: clock.Now(),
			Rev:       10,
		},
	}
	seedPGSetting(t, pg, relaySettingKey, map[string]any{
		"queue": map[string]any{"conv_refused": []map[string]any{
			{"from": "conv_main", "from_title": "Main", "tool": "conversation_send", "text": "batch one A", "at": clock.Now().Add(-2 * time.Second), "queued_at": clock.Now().Add(-2 * time.Second)},
			{"from": "todo_1", "from_title": "Task 1", "tool": "task_notice", "state": "done", "text": "batch one B", "at": clock.Now().Add(-1 * time.Second), "queued_at": clock.Now().Add(-1 * time.Second)},
		}},
	})

	svc := assistant.New(assistant.Options{
		Hub:      hub,
		Store:    func() assistant.Store { return pg },
		Modules:  []modapi.Module{},
		RelayNow: clock.Now,
		Logf:     func(string, ...any) {},
	})
	t.Cleanup(func() { svc.Close() })

	ctx := context.Background()
	svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.cloneSessions()})
	waitUntil(t, "resume test hold observed", func() bool { return len(hub.pushSnapshot()) == 1 })
	if got := hub.attemptCount("conv_refused"); got != 0 {
		t.Fatalf("expected 0 turns before Resume updates, got %d", got)
	}

	// Owner clicks "Resume updates".
	res := postResumeUpdates(svc, "conv_refused")
	if res.Code != http.StatusOK {
		t.Fatalf("Resume updates HTTP %d: %s", res.Code, res.Body.String())
	}
	var reply assistantwire.RelaysDeliverReply
	if err := json.Unmarshal(res.Body.Bytes(), &reply); err != nil {
		t.Fatalf("decode reply: %v", err)
	}
	if reply.QueuedCount < 2 {
		t.Fatalf("expected queued_count >= 2, got %d", reply.QueuedCount)
	}

	waitUntil(t, "single resumed digest sent", func() bool {
		return hub.attemptCount("conv_refused") == 1 && pgQueueLen(t, pg, "conv_refused") == 0
	})
	attempts := hub.attemptsFor("conv_refused")
	if !strings.Contains(attempts[0].Text, "batch one A") || !strings.Contains(attempts[0].Text, "batch one B") {
		t.Fatalf("resumed digest missing items:\n%s", attempts[0].Text)
	}

	// The resumed digest turn is REFUSED AGAIN.
	next := hub.cloneSessions()
	next[1].Rev = 11
	next[1].TurnError = "The model's safeguards flagged this request."
	next[1].UpdatedAt = clock.Advance(5 * time.Second)
	sessions := hub.replaceSessions(next)
	svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: sessions})

	// New automatic messages arrive after the repeated refusal.
	if _, err := svc.QueueWake(ctx, "conv_refused", "todo_2", "Task 2", "task_notice", "after_repeat", "batch two A", clock.Now()); err != nil {
		t.Fatalf("QueueWake: %v", err)
	}
	if _, err := svc.QueueWake(ctx, "conv_refused", "todo_3", "Task 3", "task_notice", "after_repeat_2", "batch two B", clock.Now()); err != nil {
		t.Fatalf("QueueWake: %v", err)
	}
	for range 3 {
		svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: sessions})
	}
	if got := hub.attemptCount("conv_refused"); got != 1 {
		t.Fatalf("repeated refusal must hold immediately after the single attempt with no loop; attempts=%d, want 1", got)
	}
	if qLen := pgQueueLen(t, pg, "conv_refused"); qLen != 2 {
		t.Fatalf("expected 2 new messages held after repeated refusal, got %d", qLen)
	}
	if pushes := len(hub.pushSnapshot()); pushes != 1 {
		t.Fatalf("owner must be alerted once until a turn completes normally; got %d pushes", pushes)
	}
}

// TestSafetyRefusalSurvivesServerRestartPostgres verifies that shutting down assistant.Service and starting a brand
// new Service against the same Postgres database preserves the hold (derived from recorded turn state), loses nothing,
// does not duplicate owner alerts, and delivers the folded backlog exactly once after recovery.
func TestSafetyRefusalSurvivesServerRestartPostgres(t *testing.T) {
	pg := openSafetyHoldPG(t)
	clock := newFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	seedPGSetting(t, pg, "assistant", map[string]any{"machine_id": "server", "main": "conv_main"})

	hub := newSetupTestHub(clock)
	hub.sessions = []proto.Session{
		{SessionID: "conv_main", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
		{
			SessionID: "conv_refused",
			MachineID: "server",
			Assistant: true,
			Status:    proto.StatusDone,
			Title:     "Refused Chat",
			TurnError: "This request has been flagged for possible cybersecurity risk.", // Codex refusal
			UpdatedAt: clock.Now(),
			Rev:       10,
		},
	}
	seedPGSetting(t, pg, relaySettingKey, map[string]any{
		"queue": map[string]any{"conv_refused": []map[string]any{
			{"from": "conv_main", "from_title": "Main", "tool": "conversation_send", "text": "before restart 1", "at": clock.Now().Add(-2 * time.Second), "queued_at": clock.Now().Add(-2 * time.Second)},
			{"from": "todo_5", "from_title": "Task 5", "tool": "task_notice", "state": "done", "text": "before restart 2", "at": clock.Now().Add(-1 * time.Second), "queued_at": clock.Now().Add(-1 * time.Second)},
		}},
	})

	ctx := context.Background()
	svc1 := assistant.New(assistant.Options{
		Hub:      hub,
		Store:    func() assistant.Store { return pg },
		Modules:  []modapi.Module{},
		RelayNow: clock.Now,
		Logf:     func(string, ...any) {},
	})
	svc1.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.cloneSessions()})
	waitUntil(t, "svc1 owner notified once", func() bool { return len(hub.pushSnapshot()) == 1 })
	if hub.attemptCount("conv_refused") != 0 {
		t.Fatalf("svc1 started a turn during hold")
	}
	if pushes := hub.pushSnapshot(); len(pushes) != 1 {
		t.Fatalf("svc1 owner pushes = %d, want 1", len(pushes))
	}
	svc1.Close()

	// Simulated server restart: fresh assistant.Service with empty in-memory state against the same Postgres DB.
	svc2 := assistant.New(assistant.Options{
		Hub:      hub,
		Store:    func() assistant.Store { return pg },
		Modules:  []modapi.Module{},
		RelayNow: clock.Now,
		Logf:     func(string, ...any) {},
	})
	t.Cleanup(func() { svc2.Close() })

	svc2.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.cloneSessions()})
	if hub.attemptCount("conv_refused") != 0 {
		t.Fatalf("restarted svc2 must keep holding based on recorded turn state; attempts=%d", hub.attemptCount("conv_refused"))
	}
	if pushes := hub.pushSnapshot(); len(pushes) != 1 {
		t.Fatalf("restarted svc2 must not re-notify owner for the same hold; pushes=%d, want 1", len(pushes))
	}
	if qLen := pgQueueLen(t, pg, "conv_refused"); qLen != 2 {
		t.Fatalf("restart lost queued messages: len=%d, want 2", qLen)
	}

	// Now recover after restart: backlog delivers ONCE, nothing lost, nothing duplicated.
	next := hub.cloneSessions()
	next[1].TurnError = ""
	next[1].Rev = 12
	next[1].UpdatedAt = clock.Advance(10 * time.Second)
	sessions := hub.replaceSessions(next)
	svc2.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: sessions})
	waitUntil(t, "post-restart recovery delivers folded digest once", func() bool {
		return hub.attemptCount("conv_refused") == 1 && pgQueueLen(t, pg, "conv_refused") == 0
	})
	// Additional session ticks must never re-deliver.
	svc2.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: sessions})
	if got := hub.attemptCount("conv_refused"); got != 1 {
		t.Fatalf("duplicate delivery after restart recovery: attempts=%d, want 1", got)
	}
	attempts := hub.attemptsFor("conv_refused")
	if !strings.Contains(attempts[0].Text, "before restart 1") || !strings.Contains(attempts[0].Text, "before restart 2") {
		t.Fatalf("post-restart digest lost content:\n%s", attempts[0].Text)
	}
}

// TestSafetyRefusalHeldLeaderEscalatesDecisionsToMainPostgres verifies that when a leader conversation is held on a
// safety refusal, decision-waiting supervision signals for its supervised tasks immediately escalate up the existing
// sigDecide (Unreachable) path to the main conversation without changing task ownership, while non-decision signals
// stay queued on the held leader.
func TestSafetyRefusalHeldLeaderEscalatesDecisionsToMainPostgres(t *testing.T) {
	pg := openSafetyHoldPG(t)
	clock := newFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	ctx := context.Background()

	seedPGSetting(t, pg, "assistant", map[string]any{
		"machine_id": "server",
		"main":       "conv_main",
		"leaders":    []string{"conv_lead"},
	})
	hub := newSetupTestHub(clock)
	now := clock.Now()
	hub.sessions = []proto.Session{
		{SessionID: "conv_main", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Persona"},
		{
			SessionID: "conv_lead",
			MachineID: "server",
			Assistant: true,
			Status:    proto.StatusDone,
			Title:     "Release Lead",
			TurnError: "The model's safeguards flagged this request.",
			UpdatedAt: now,
			Rev:       10,
		},
	}

	// Construct Service first so the DB todo state machine is configured before seeding supervision rows.
	svc := assistant.New(assistant.Options{
		Hub:      hub,
		Store:    func() assistant.Store { return pg },
		Modules:  []modapi.Module{},
		RelayNow: clock.Now,
		Logf:     func(string, ...any) {},
	})
	t.Cleanup(func() { svc.Close() })

	todo := db.TodoRow{
		ID:        "todo_lead_esc_1",
		Title:     "Deploy service",
		Notes:     "Verify decision escalation",
		Origin:    "conv_lead",
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := pg.CreateTodo(ctx, todo); err != nil {
		t.Fatalf("CreateTodo: %v", err)
	}
	if err := pg.PutTodoSupervision(ctx, db.TodoSupervisionRow{
		TodoID:           todo.ID,
		Supervisor:       "conv_lead",
		SupervisorSource: "plan",
		Criteria:         []db.TodoCriterion{{Criterion: "Deployed"}},
		UpdatedAt:        now,
	}); err != nil {
		t.Fatalf("PutTodoSupervision: %v", err)
	}

	// Seed a structured supervision digest queued on conv_lead with one decision-waiting question signal
	// and one informational progress signal.
	signalsRaw, err := json.Marshal([]map[string]any{
		{
			"Todo":   todo.ID,
			"Kind":   "report",
			"Report": "question",
			"Key":    "q-1",
			"Detail": "Should we roll back the canary or continue?",
			"At":     now.Add(-5 * time.Second),
		},
		{
			"Todo":   todo.ID,
			"Kind":   "report",
			"Report": "progress",
			"Key":    "p-1",
			"Detail": "Build step completed.",
			"At":     now.Add(-4 * time.Second),
		},
	})
	if err != nil {
		t.Fatalf("marshal signals: %v", err)
	}
	seedPGSetting(t, pg, relaySettingKey, map[string]any{
		"queue": map[string]any{
			"conv_lead": []map[string]any{{
				"from":       "supervise",
				"from_title": "Supervision",
				"tool":       "supervise",
				"urgent":     true,
				"signals":    string(signalsRaw),
				"text":       "Decision and progress for " + todo.ID,
				"at":         now.Add(-3 * time.Second),
				"queued_at":  now.Add(-3 * time.Second),
			}},
		},
	})

	svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.cloneSessions()})

	waitUntil(t, "decision escalated from held leader to main", func() bool {
		return hub.attemptCount("conv_main") >= 1
	})
	if got := hub.attemptCount("conv_lead"); got != 0 {
		t.Fatalf("held leader must not be woken during hold; attempts=%d", got)
	}
	mainAttempts := hub.attemptsFor("conv_main")
	if !strings.Contains(mainAttempts[0].Text, todo.ID) || !strings.Contains(mainAttempts[0].Text, "signal=decide") {
		t.Fatalf("main did not receive escalated sigDecide for %s:\n%s", todo.ID, mainAttempts[0].Text)
	}
	// Task ownership must remain with conv_lead (escalation never changes who owns the task).
	supRows, err := pg.ListTodoSupervision(ctx)
	if err != nil {
		t.Fatalf("ListTodoSupervision: %v", err)
	}
	owner := ""
	for _, r := range supRows {
		if r.TodoID == todo.ID {
			owner = r.Supervisor
		}
	}
	if owner != "conv_lead" {
		t.Fatalf("task ownership changed: got %q, want conv_lead", owner)
	}
	// Non-decision progress signal stays queued on conv_lead until conv_lead recovers.
	if qLen := pgQueueLen(t, pg, "conv_lead"); qLen != 1 {
		t.Fatalf("expected non-decision progress signal to stay queued on held leader, got queue len=%d", qLen)
	}
}

// TestSafetyRefusalHeldMainTellsOwnerOnceAndNeverRedirectsPostgres verifies that when the main conversation itself
// is held on a provider safety refusal, automatic messages and decisions start zero turns, are NOT redirected to any
// other conversation (such as a background supervisor or leader), and notify the owner exactly once.
func TestSafetyRefusalHeldMainTellsOwnerOnceAndNeverRedirectsPostgres(t *testing.T) {
	pg := openSafetyHoldPG(t)
	clock := newFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	ctx := context.Background()

	seedPGSetting(t, pg, "assistant", map[string]any{
		"machine_id":            "server",
		"main":                  "conv_main",
		"background_supervisor": "conv_bg",
		"leaders":               []string{"conv_lead"},
	})
	hub := newSetupTestHub(clock)
	now := clock.Now()
	hub.sessions = []proto.Session{
		{
			SessionID: "conv_main",
			MachineID: "server",
			Assistant: true,
			Status:    proto.StatusDone,
			Title:     "Persona",
			TurnError: "API Error: 503 content_filter", // Antigravity/provider content filter refusal
			UpdatedAt: now,
			Rev:       10,
		},
		{SessionID: "conv_bg", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Background"},
		{SessionID: "conv_lead", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Lead"},
	}

	svc := assistant.New(assistant.Options{
		Hub:      hub,
		Store:    func() assistant.Store { return pg },
		Modules:  []modapi.Module{},
		RelayNow: clock.Now,
		Logf:     func(string, ...any) {},
	})
	t.Cleanup(func() { svc.Close() })

	todo := db.TodoRow{
		ID:        "todo_main_held_1",
		Title:     "Main task",
		Notes:     "Decision when main is held",
		Origin:    "conv_main",
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := pg.CreateTodo(ctx, todo); err != nil {
		t.Fatalf("CreateTodo: %v", err)
	}
	if err := pg.PutTodoSupervision(ctx, db.TodoSupervisionRow{
		TodoID:           todo.ID,
		Supervisor:       "conv_main",
		SupervisorSource: "plan",
		Criteria:         []db.TodoCriterion{{Criterion: "Done"}},
		UpdatedAt:        now,
	}); err != nil {
		t.Fatalf("PutTodoSupervision: %v", err)
	}
	signalsRaw, _ := json.Marshal([]map[string]any{{
		"Todo":   todo.ID,
		"Kind":   "report",
		"Report": "question",
		"Key":    "q-main-1",
		"Detail": "Need confirmation before proceeding.",
		"At":     now.Add(-3 * time.Second),
	}})
	seedPGSetting(t, pg, relaySettingKey, map[string]any{
		"queue": map[string]any{
			"conv_main": []map[string]any{
				{
					"from": "supervise", "from_title": "Supervision", "tool": "supervise",
					"urgent": true, "signals": string(signalsRaw),
					"text": "Question for main", "at": now.Add(-3 * time.Second), "queued_at": now.Add(-3 * time.Second),
				},
				{
					"from": "conv_lead", "from_title": "Lead", "tool": "conversation_send",
					"text": "FYI from lead", "at": now.Add(-2 * time.Second), "queued_at": now.Add(-2 * time.Second),
				},
				{
					"from": "todo_extra", "from_title": "Other Task", "tool": "task_notice",
					"state": "done", "text": "Other task finished", "at": now.Add(-1 * time.Second), "queued_at": now.Add(-1 * time.Second),
				},
			},
		},
	})

	for range 3 {
		svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.cloneSessions()})
	}
	waitUntil(t, "held main notifies owner once", func() bool { return len(hub.pushSnapshot()) == 1 })

	if got := hub.attemptCount("conv_main"); got != 0 {
		t.Fatalf("held main must start 0 turns, got %d", got)
	}
	if got := hub.attemptCount("conv_bg"); got != 0 {
		t.Fatalf("held main must not redirect to background supervisor, got %d", got)
	}
	if got := hub.attemptCount("conv_lead"); got != 0 {
		t.Fatalf("held main must not redirect to leader, got %d", got)
	}
	pushes := hub.pushSnapshot()
	if len(pushes) != 1 || pushes[0].Notification.SessionID != "conv_main" {
		t.Fatalf("expected exactly 1 owner notification for held main, got %+v", pushes)
	}
	if qLen := pgQueueLen(t, pg, "conv_main"); qLen != 3 {
		t.Fatalf("expected all 3 messages to remain queued on conv_main, got %d", qLen)
	}
}

// TestSafetyRefusalDoesNotMisclassifyNonSafetyErrorsPostgres verifies that rate limits (429), network errors,
// and 503 overload keep their existing behavior and are NOT held as safety refusals.
func TestSafetyRefusalDoesNotMisclassifyNonSafetyErrorsPostgres(t *testing.T) {
	cases := []struct {
		name      string
		turnError string
		kind      string
		code      string
	}{
		{"rate_limit_429", "API Error: 429 too many requests", proto.TurnErrorTransient, proto.TurnErrorRateLimited},
		{"overload_503", "API Error: 503 overloaded", proto.TurnErrorTransient, ""},
		{"network_failure", "connection reset by peer", proto.TurnErrorTransient, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pg := openSafetyHoldPG(t)
			clock := newFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
			seedPGSetting(t, pg, "assistant", map[string]any{"machine_id": "server", "main": "conv_main"})
			seedPGSetting(t, pg, relaySettingKey, map[string]any{
				"queue": map[string]any{"conv_chat": []map[string]any{{
					"from": "conv_main", "from_title": "Main", "tool": "conversation_send",
					"text": "should still deliver", "at": clock.Now().Add(-2 * time.Second), "queued_at": clock.Now().Add(-2 * time.Second),
				}}},
			})
			hub := newSetupTestHub(clock)
			hub.sessions = []proto.Session{
				{SessionID: "conv_main", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
				{
					SessionID:     "conv_chat",
					MachineID:     "server",
					Assistant:     true,
					Status:        proto.StatusDone,
					Title:         "Chat",
					TurnError:     tc.turnError,
					TurnErrorKind: tc.kind,
					TurnErrorCode: tc.code,
					UpdatedAt:     clock.Now(),
				},
			}
			svc := assistant.New(assistant.Options{
				Hub:      hub,
				Store:    func() assistant.Store { return pg },
				Modules:  []modapi.Module{},
				RelayNow: clock.Now,
				Logf:     func(string, ...any) {},
			})
			t.Cleanup(func() { svc.Close() })

			svc.SessionsChanged(context.Background(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.cloneSessions()})
			waitUntil(t, tc.name+" delivers normally", func() bool {
				return hub.attemptCount("conv_chat") == 1 && pgQueueLen(t, pg, "conv_chat") == 0
			})
		})
	}
}

// TestSafetyRefusalQuotedOwnerWordsBypassBacklogPostgres verifies that owner-marked messages (such as quoted owner
// words) go in during a hold even when older automatic messages wait ahead of them, and also rank first after recovery.
func TestSafetyRefusalQuotedOwnerWordsBypassBacklogPostgres(t *testing.T) {
	pg := openSafetyHoldPG(t)
	clock := newFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	seedPGSetting(t, pg, "assistant", map[string]any{"machine_id": "server", "main": "conv_main"})

	hub := newSetupTestHub(clock)
	hub.sessions = []proto.Session{
		{SessionID: "conv_main", MachineID: "server", Assistant: true, Cwd: "/home/u/.persona/assistant", Status: proto.StatusIdle, Title: "Main"},
		{
			SessionID: "conv_refused", MachineID: "server", Assistant: true, Cwd: "/home/u/.persona/assistant",
			Status: proto.StatusDone, Title: "Refused Chat",
			TurnError: "The model's safeguards flagged this request.", UpdatedAt: clock.Now(), Rev: 10,
		},
	}
	seedPGSetting(t, pg, relaySettingKey, map[string]any{
		"queue": map[string]any{"conv_refused": []map[string]any{
			{"from": "todo_1", "from_title": "Task", "tool": "task_notice", "state": "done", "text": "AUTO-OLD-NOTICE", "at": clock.Now().Add(-5 * time.Second), "queued_at": clock.Now().Add(-5 * time.Second)},
			{"from": "conv_main", "from_title": "Main", "tool": "conversation_send", "text": "OWNER-QUOTED-WORDS", "owner": true, "at": clock.Now().Add(-1 * time.Second), "queued_at": clock.Now().Add(-1 * time.Second)},
		}},
	})
	svc := assistant.New(assistant.Options{
		Hub: hub, Store: func() assistant.Store { return pg }, Modules: []modapi.Module{}, RelayNow: clock.Now, Logf: func(string, ...any) {},
	})
	t.Cleanup(func() { svc.Close() })

	svc.SessionsChanged(context.Background(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.cloneSessions()})
	waitUntil(t, "quoted owner message delivered during hold", func() bool {
		return hub.attemptCount("conv_refused") == 1 && pgQueueLen(t, pg, "conv_refused") == 1
	})
	if got := hub.attemptsFor("conv_refused")[0].Text; !strings.Contains(got, "OWNER-QUOTED-WORDS") {
		t.Fatalf("expected owner message delivered first during hold, got:\n%s", got)
	}
}

// TestSafetyRefusalBusyHeadWithdrawnStillDeliversSiblingsPostgres verifies that when the first send after recovery is
// rejected as busy and the queue head is then withdrawn, trailing siblings were never demoted out of the queue and are
// still delivered on the next drain.
func TestSafetyRefusalBusyHeadWithdrawnStillDeliversSiblingsPostgres(t *testing.T) {
	pg := openSafetyHoldPG(t)
	clock := newFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	seedPGSetting(t, pg, "assistant", map[string]any{"machine_id": "server", "main": "conv_main"})

	hub := newSetupTestHub(clock)
	hub.sessions = []proto.Session{
		{SessionID: "conv_main", MachineID: "server", Assistant: true, Cwd: "/home/u/.persona/assistant", Status: proto.StatusIdle, Title: "Main"},
		{
			SessionID: "conv_refused", MachineID: "server", Assistant: true, Cwd: "/home/u/.persona/assistant",
			Status: proto.StatusDone, Title: "Refused Chat",
			TurnError: "The model's safeguards flagged this request.", UpdatedAt: clock.Now(), Rev: 10,
		},
	}
	seedPGSetting(t, pg, relaySettingKey, map[string]any{
		"queue": map[string]any{"conv_refused": []map[string]any{
			{"from": "todo_head", "from_title": "Head", "tool": "task_notice", "state": "done", "text": "HEAD-NOTICE", "at": clock.Now().Add(-3 * time.Second), "queued_at": clock.Now().Add(-3 * time.Second)},
			{"from": "conv_a", "from_title": "Other", "tool": "conversation_send", "text": "SIBLING-ONE", "at": clock.Now().Add(-2 * time.Second), "queued_at": clock.Now().Add(-2 * time.Second)},
			{"from": "conv_b", "from_title": "Other", "tool": "conversation_send", "text": "SIBLING-TWO", "at": clock.Now().Add(-1 * time.Second), "queued_at": clock.Now().Add(-1 * time.Second)},
		}},
	})
	svc := assistant.New(assistant.Options{
		Hub: hub, Store: func() assistant.Store { return pg }, Modules: []modapi.Module{}, RelayNow: clock.Now, Logf: func(string, ...any) {},
	})
	t.Cleanup(func() { svc.Close() })

	ctx := context.Background()
	svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.cloneSessions()})
	waitUntil(t, "hold observed", func() bool { return len(hub.pushSnapshot()) == 1 })

	// First recovery try returns busy (delivered:"none").
	hub.setFail("conv_refused", &rpc.Error{Code: assistantwire.CodeConversationBusy, Message: "busy", Data: json.RawMessage(`{"delivered":"none"}`)})
	recovered := hub.cloneSessions()
	recovered[1].TurnError = ""
	recovered[1].LastText = "Ready."
	recovered[1].Rev = 11
	recovered[1].UpdatedAt = clock.Advance(10 * time.Second)
	sessions := hub.replaceSessions(recovered)
	svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: sessions})
	waitUntil(t, "first recovery try hit busy", func() bool { return hub.attemptCount("conv_refused") == 1 })

	// All 3 messages must remain in Postgres queue (siblings were not demoted to Later before acceptance).
	if qLen := pgQueueLen(t, pg, "conv_refused"); qLen != 3 {
		t.Fatalf("expected all 3 messages to remain queued after busy try, got %d", qLen)
	}

	// Simulate the head being withdrawn (e.g. its to-do closed) before retry, then clear busy and restart service to pick up queue.
	svc.Close()
	seedPGSetting(t, pg, relaySettingKey, map[string]any{
		"queue": map[string]any{"conv_refused": []map[string]any{
			{"from": "todo_head", "from_title": "Head", "tool": "task_notice", "state": "done", "text": "HEAD-NOTICE", "withdrawn": true, "at": clock.Now().Add(-3 * time.Second), "queued_at": clock.Now().Add(-3 * time.Second)},
			{"from": "conv_a", "from_title": "Other", "tool": "conversation_send", "text": "SIBLING-ONE", "at": clock.Now().Add(-2 * time.Second), "queued_at": clock.Now().Add(-2 * time.Second)},
			{"from": "conv_b", "from_title": "Other", "tool": "conversation_send", "text": "SIBLING-TWO", "at": clock.Now().Add(-1 * time.Second), "queued_at": clock.Now().Add(-1 * time.Second)},
		}},
	})
	hub.setFail("conv_refused", nil)
	svc2 := assistant.New(assistant.Options{
		Hub: hub, Store: func() assistant.Store { return pg }, Modules: []modapi.Module{}, RelayNow: clock.Now, Logf: func(string, ...any) {},
	})
	t.Cleanup(func() { svc2.Close() })

	waitUntil(t, "siblings delivered after withdrawn head", func() bool {
		clock.Advance(15 * time.Second)
		svc2.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: sessions})
		return pgQueueLen(t, pg, "conv_refused") == 0
	})
	var delivered strings.Builder
	for _, d := range hub.deliveredTo("conv_refused") {
		delivered.WriteString(d.Text)
		delivered.WriteByte('\n')
	}
	got := delivered.String()
	if !strings.Contains(got, "SIBLING-ONE") || !strings.Contains(got, "SIBLING-TWO") {
		t.Fatalf("siblings behind withdrawn head were not delivered:\n%s", got)
	}
}

// TestSafetyRefusalExpiredApprovalHeldWhileAnsweredGoesInPostgres verifies that an expired/cancelled approval result
// (Owner=false) stays held during a safety refusal while an owner-answered approval (Owner=true) goes in immediately.
func TestSafetyRefusalExpiredApprovalHeldWhileAnsweredGoesInPostgres(t *testing.T) {
	pg := openSafetyHoldPG(t)
	clock := newFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	seedPGSetting(t, pg, "assistant", map[string]any{"machine_id": "server", "main": "conv_main"})

	hub := newSetupTestHub(clock)
	hub.sessions = []proto.Session{
		{SessionID: "conv_main", MachineID: "server", Assistant: true, Cwd: "/home/u/.persona/assistant", Status: proto.StatusIdle, Title: "Main"},
		{
			SessionID: "conv_refused", MachineID: "server", Assistant: true, Cwd: "/home/u/.persona/assistant",
			Status: proto.StatusDone, Title: "Refused Chat",
			TurnError: "The model's safeguards flagged this request.", UpdatedAt: clock.Now(), Rev: 10,
		},
	}
	seedPGSetting(t, pg, relaySettingKey, map[string]any{
		"queue": map[string]any{"conv_refused": []map[string]any{
			{"from": "approval-result-expired", "from_title": "Approval result", "tool": "ask_answer", "text": "APPROVAL-EXPIRED", "owner": false, "at": clock.Now().Add(-3 * time.Second), "queued_at": clock.Now().Add(-3 * time.Second)},
			{"from": "approval-result-approved", "from_title": "Approval result", "tool": "ask_answer", "text": "APPROVAL-APPROVED", "owner": true, "at": clock.Now().Add(-1 * time.Second), "queued_at": clock.Now().Add(-1 * time.Second)},
		}},
	})
	svc := assistant.New(assistant.Options{
		Hub: hub, Store: func() assistant.Store { return pg }, Modules: []modapi.Module{}, RelayNow: clock.Now, Logf: func(string, ...any) {},
	})
	t.Cleanup(func() { svc.Close() })

	svc.SessionsChanged(context.Background(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.cloneSessions()})
	waitUntil(t, "owner-answered approval goes in while expired stays held", func() bool {
		return hub.attemptCount("conv_refused") == 1 && pgQueueLen(t, pg, "conv_refused") == 1
	})
	if got := hub.attemptsFor("conv_refused")[0].Text; !strings.Contains(got, "APPROVAL-APPROVED") || strings.Contains(got, "APPROVAL-EXPIRED") {
		t.Fatalf("unexpected approval delivery during hold:\n%s", got)
	}
}
