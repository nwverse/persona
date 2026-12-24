package clientoptest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/rpc"
)

const processSendID = "model-retry:s1:1:1"

// CheckSendOnceRestarts gives each case a fresh database and three distinct
// processes. The node's side-effect counter outlives every hub process.
func CheckSendOnceRestarts(t *testing.T) {
	t.Helper()
	if os.Getenv(dbtest.Env) == "" {
		t.Skip(dbtest.Env + " not set")
	}
	for _, outcome := range []string{"delivered", "unknown", "sending", "refusal_release_failed", "clarification_release_failed",
		"unknown_write_failed", "delivery_write_failed"} {
		t.Run(outcome, func(t *testing.T) {
			url, done, err := dbtest.Own(t.Context(), os.Getenv(dbtest.Env))
			if err != nil {
				t.Fatal(err)
			}
			defer done()
			if url == os.Getenv(dbtest.Env) && outcome != "unknown" && outcome != "sending" && outcome != "delivered" {
				t.Skip("failure injection requires an isolated test database")
			}
			effects := filepath.Join(t.TempDir(), "effects")
			for _, phase := range []string{"first", "again", "again"} {
				ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
				cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSendOnceProcessHelper$", "-test.v")
				cmd.Env = append(os.Environ(), dbtest.Env+"="+url, "PERSONA_SEND_PHASE="+phase, "PERSONA_SEND_OUTCOME="+outcome, "PERSONA_SEND_EFFECTS="+effects)
				out, err := cmd.CombinedOutput()
				cancel()
				if phase == "first" && outcome == "sending" {
					var exit *exec.ExitError
					if !errors.As(err, &exit) || exit.ExitCode() != 23 {
						t.Fatalf("crash: %v\n%s", err, out)
					}
				} else if err != nil {
					t.Fatalf("%s: %v\n%s", phase, err, out)
				}
			}
			b, err := os.ReadFile(effects)
			if err != nil || string(b) != "typed\n" {
				t.Fatalf("side effects: %q %v", b, err)
			}
		})
	}
}

func interruptChannelSettlement(t *testing.T, database *db.DB) {
	t.Helper()
	err := database.Transaction(t.Context(), func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `
			CREATE FUNCTION interrupt_settlement() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN
				IF TG_OP = 'DELETE' OR NEW.state <> 'sending' THEN
					RAISE EXCEPTION 'interrupted settlement';
				END IF;
				RETURN NEW;
			END;
			$$;
			CREATE TRIGGER interrupt_settlement BEFORE DELETE OR UPDATE ON sent_messages
			    FOR EACH ROW EXECUTE FUNCTION interrupt_settlement()`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// RunSendOnceProcess opens the actual receipt table in the child. Only the
// node is simulated. An interrupted DELETE leaves the negative proof visible
// even after this process and all of its memory have gone away.
func RunSendOnceProcess(t *testing.T, install func(*db.DB, func(context.Context) error) (*rpc.Peer, func(map[string]any) error)) {
	t.Helper()
	phase, outcome := os.Getenv("PERSONA_SEND_PHASE"), os.Getenv("PERSONA_SEND_OUTCOME")
	if phase == "" {
		t.Skip("subprocess helper")
	}
	ctx := t.Context()
	database, err := db.Open(ctx, os.Getenv(dbtest.Env), db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	first := phase == "first"
	refusal := outcome == "refusal_release_failed" || outcome == "clarification_release_failed"
	if first && (refusal || outcome == "unknown_write_failed" || outcome == "delivery_write_failed") {
		interruptChannelSettlement(t, database)
	}
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	peer, send := install(database, func(context.Context) error {
		calls.Add(1)
		if first && outcome == "refusal_release_failed" {
			return rpc.NotSent(&rpc.Error{Code: "not_delivered", Data: json.RawMessage(`{"delivered":"none"}`)})
		}
		f, err := os.OpenFile(os.Getenv("PERSONA_SEND_EFFECTS"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, err = f.WriteString("typed\n")
		_ = f.Close()
		if err != nil {
			return err
		}
		switch outcome {
		case "sending":
			os.Exit(23)
		case "unknown":
			close(started)
			<-release
			return io.ErrUnexpectedEOF
		case "unknown_write_failed":
			return &rpc.Error{Code: "echo_unconfirmed", Data: json.RawMessage(`{"delivered":"unknown"}`)}
		}
		return nil
	})
	if first && outcome == "unknown" {
		go func() { <-started; peer.Close(io.ErrUnexpectedEOF) }()
	}
	params := map[string]any{"session_id": "s1", "client_msg_id": processSendID, "text": "Continue"}
	if first && outcome == "clarification_release_failed" {
		params[assistantwire.ClarificationProofParam] = "cw_expired"
	}
	err = send(params)
	wantSuccess := outcome == "delivered" || refusal && !first || first && outcome == "delivery_write_failed"
	if (err == nil) != wantSuccess {
		t.Fatalf("send: %v, want success: %t", err, wantSuccess)
	}
	if first && refusal {
		want := int32(1)
		if outcome == "clarification_release_failed" {
			want = 0
		}
		if calls.Load() != want {
			t.Fatalf("initial node calls = %d, want %d", calls.Load(), want)
		}
	}
	wantState := outcome
	if refusal || outcome == "unknown_write_failed" || outcome == "delivery_write_failed" {
		wantState = db.SendStateSending
		if refusal && !first {
			wantState = db.SendStateDelivered
		}
	}
	var state string
	var bound, pending bool
	err = database.QueryRow(ctx, `SELECT state, once_claim IS NOT NULL, coalesce(once_release = once_claim, false)
		FROM sent_messages WHERE client_msg_id = $1`, processSendID).Scan(&state, &bound, &pending)
	if err != nil || state != wantState || !bound || pending != (first && refusal) {
		t.Fatalf("receipt=%q want %q, bound=%v pending=%v: %v", state, wantState, bound, pending, err)
	}
	if first && refusal {
		if err := database.Transaction(ctx, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "DROP TRIGGER interrupt_settlement ON sent_messages")
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
}
