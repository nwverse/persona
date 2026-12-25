//go:build !assistant_shard || assistant_models

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestModelRetryProcessRestart(t *testing.T) {
	if os.Getenv(dbtest.Env) == "" {
		t.Skip(dbtest.Env + " not set")
	}
	for _, main := range []bool{false, true} {
		name := "agent"
		if main {
			name = "assistant"
		}
		for _, outcome := range []string{"pending", "delivered", "unknown", "sending"} {
			t.Run(name+"/"+outcome, func(t *testing.T) {
				dsn := newMigratedDatabase(t, db.AllSets)
				dir := t.TempDir()
				turn := strconv.FormatInt(time.Now().UnixNano(), 10)
				first := "seed-crash"
				if outcome == "pending" {
					first = "seed"
				}
				for _, phase := range []string{first, "recover", "recover", "stop", "cancelled"} {
					ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
					cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestModelRetryProcessHelper$", "-test.v")
					cmd.Env = append(os.Environ(), "PERSONA_RETRY_DSN="+dsn, "PERSONA_RETRY_PHASE="+phase, "PERSONA_RETRY_EFFECTS="+filepath.Join(dir, "effects"), "PERSONA_RETRY_MAIN="+name, "PERSONA_RETRY_TURN="+turn, "PERSONA_RETRY_OUTCOME="+outcome)
					out, err := cmd.CombinedOutput()
					cancel()
					if phase == "seed-crash" {
						var exit *exec.ExitError
						if !errors.As(err, &exit) || exit.ExitCode() != 23 {
							t.Fatalf("crash phase: %v\n%s", err, out)
						}
					} else if err != nil {
						t.Fatalf("%s: %v\n%s", phase, err, out)
					}
				}
			})
		}
	}
}

func TestModelRetryProcessHelper(t *testing.T) {
	phase := os.Getenv("PERSONA_RETRY_PHASE")
	if phase == "" {
		t.Skip("subprocess helper")
	}
	ctx := context.Background()
	database, err := db.Open(ctx, os.Getenv("PERSONA_RETRY_DSN"), db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	f := newFakeHub()
	s := newServiceOn(t, f, database)
	// The transport fake uses real database receipts; hub/send_process_test.go tests
	// the production sendOnce transport separately. Every phase is a new OS process.
	effects, crash, outcome := os.Getenv("PERSONA_RETRY_EFFECTS"), phase == "seed-crash", os.Getenv("PERSONA_RETRY_OUTCOME")
	s.hub = &hubOver{Hub: f, deviceCall: func(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
		if p.Method != DeviceSessionSendOnce {
			return f.DeviceCall(ctx, p)
		}
		var a map[string]any
		if err := json.Unmarshal(p.Params, &a); err != nil {
			return nil, err
		}
		id, _ := a["client_msg_id"].(string)
		state, err := database.ClaimSend(ctx, id, "box", "s1")
		if err != nil {
			return nil, err
		}
		if state == "delivered" {
			return json.RawMessage(`{}`), nil
		}
		if state != "" {
			return nil, errors.New("delivery unknown")
		}
		file, err := os.OpenFile(effects, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			return nil, err
		}
		_, err = file.WriteString(id + "\n")
		_ = file.Close()
		if err != nil {
			return nil, err
		}
		if crash && outcome == "sending" {
			os.Exit(23)
		}
		state = "delivered"
		if outcome == "unknown" {
			state = "unknown"
		}
		if err := database.SettleSend(ctx, id, state); err != nil {
			return nil, err
		}
		if crash {
			os.Exit(23)
		} // accepted, before manager acknowledgement
		return json.RawMessage(`{}`), nil
	}}
	s.work.switches = &TriageSwitches{}
	c := apiErrorTurn("s1", "503 Service Unavailable")
	c.Assistant = os.Getenv("PERSONA_RETRY_MAIN") == "assistant"
	ns, err := strconv.ParseInt(os.Getenv("PERSONA_RETRY_TURN"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	c.UpdatedAt = time.Unix(0, ns).UTC()
	f.setSessions("box", c)
	if phase == "seed" || phase == "seed-crash" {
		triage(t, s, "s1")
		if phase == "seed" {
			return
		}
	} else if !s.loadWork(ctx) {
		t.Fatal("pending work not loaded")
	}
	e := entryOf(t, s, "s1")
	if phase == "stop" {
		// A new failure schedules another retry; Stop must persist its retirement.
		e.WakeAt = new(time.Now())
		e.Work.WakeAt = *e.WakeAt
		s.putWork(ctx, e)
		s.UserStopped(ctx, SessionRef{MachineID: "box", SessionID: "s1"})
	} else {
		var wg sync.WaitGroup
		for range 10 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s.workWake(ctx, s.newWorkView(ctx), [2]string{"box", "s1"}, time.Now().Add(time.Hour))
			}()
		}
		wg.Wait()
	}
	b, err := os.ReadFile(effects)
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(b, []byte("\n")); n != 1 {
		t.Fatalf("side effects=%d: %s", n, b)
	}
	got := entryOf(t, s, "s1")
	uncertain := outcome == "unknown" || outcome == "sending"
	if phase == "recover" && uncertain {
		if got.WakeAt == nil {
			t.Fatal("uncertain send lost pending retry")
		}
		return
	}
	if got.WakeAt != nil {
		t.Fatalf("retry remains pending after %s: %+v", phase, got)
	}
	if phase == "cancelled" && got.Work.RetiredAt.IsZero() {
		t.Fatal("Stop lost on restart")
	}
}

// A message that joined a turn which a passing error then ended is continued once: by the automatic "Continue" of the
// failed turn, not by the restart recovery beside it, and not by nobody (#41397).
func TestJoinedMessageOfABrokenTurnIsContinuedOnceAcrossARestart(t *testing.T) {
	if os.Getenv(dbtest.Env) == "" {
		t.Skip(dbtest.Env + " not set")
	}
	const words = "stream error: stream ID 7; INTERNAL_ERROR; received from peer"
	for _, tc := range []struct {
		name string
		live bool // the hub saw the turn end before it stopped
	}{{name: "the hub saw the turn end", live: true}, {name: "the hub was down when the turn ended"}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			dsn := newMigratedDatabase(t, db.ManagerSet)
			database, err := db.Open(ctx, dsn, db.ManagerSet)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(database.Close)
			sent, failed := time.Now().Add(-4*time.Minute).UTC(), time.Now().Add(-2*time.Minute).UTC()
			f := newFakeHub()
			row := apiErrorTurn("s1", words)
			row.Assistant, row.Status, row.State, row.Agent, row.Launcher, row.UpdatedAt = true, proto.StatusIdle, proto.StateIdle, "agy", "agy", failed
			f.setSessions("box", row)
			items := []proto.Item{
				{ID: "u0#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "check the build", ClientMsgID: "first", TS: sent.Add(-time.Minute)},
				{ID: "a0#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "API Error: " + words, IsError: true, TS: failed},
				{ID: "u1#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "and the tests", ClientMsgID: "joined", Queued: true, TS: sent},
			}
			start := func() *Service {
				s := newServiceOnOpts(t, f, database, Options{Hub: &hubOver{Hub: f, deviceCall: func(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
					switch p.Method {
					case "assistant.execution":
						return json.Marshal(proto.AssistantExecution{State: proto.ExecutionStopped, Source: "native"})
					case DeviceSessionItems:
						return json.Marshal(map[string]any{"items": items, "history": "h1"})
					}
					return f.DeviceCall(ctx, p)
				}}})
				s.work.switches = &TriageSwitches{} // only the automatic continue after a passing error
				return s
			}

			before := start()
			before.turnResumeComponent().RecordOwner(ctx, "box", "s1", "joined", "and the tests", nil)
			conn, err := pgx.Connect(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close(context.Background()) }()
			if tag, err := conn.Exec(ctx, "UPDATE conversation_turn_executions SET created_at=$1, updated_at=$1", sent); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("the ledger has %d turns: %v", tag.RowsAffected(), err)
			}
			if tc.live {
				before.assistantTurnSettled(ctx, "box", "s1")
				triage(t, before, "s1")
			}

			for range 2 { // two restarts
				after := start()
				if !after.loadWork(ctx) {
					t.Fatal("pending work not loaded")
				}
				for range 2 {
					after.turnResumeComponent().Sweep(ctx, time.Now())
					if _, known := after.workEntry([2]string{"box", "s1"}); !known {
						triage(t, after, "s1") // what the backfill of unseen turn ends does
					}
					after.workTick(ctx, time.Now().Add(time.Minute))
				}
			}
			f.mu.Lock()
			all := len(f.sentOnce)
			f.mu.Unlock()
			if got := f.sentToAgents(); all != 1 || len(got) != 1 || got[0] != "s1: "+autoContinueTextForTest(continueText) {
				t.Fatalf("%d messages went out, to agents %q; want one Continue", all, got)
			}
			var state string
			if err := conn.QueryRow(ctx, "SELECT state FROM conversation_turn_executions").Scan(&state); err != nil || state != db.TurnNeedsManual {
				t.Errorf("the ledger keeps the message %q: %v", state, err)
			}
		})
	}
}
