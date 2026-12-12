//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"bytes"
	"crypto/sha256"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
)

func TestOwnerSendAdoptsOrdinaryConversationForRecovery(t *testing.T) {
	for _, sessionID := range []string{"main-chat", "side-chat"} {
		t.Run(sessionID, func(t *testing.T) {
			s, f, d, runtime := historyFixture(t, func(string, ...any) {})
			if sessionID == "main-chat" {
				// The durable main route is visible before the new session reaches the fleet.
				f.setSessions("server")
				runtime.history = "unwritten:" + sessionID
				runtime.items = nil
			}
			ctx := t.Context()
			if c, err := d.LogicalConversation(ctx, "server", sessionID); err != nil || c != nil {
				t.Fatalf("before send logical=%+v err=%v, want no adoption", c, err)
			}
			const inputID = "owner-adopt-1"
			params, err := s.SendParams(ctx, SendParams{
				MachineID: "server", SessionID: sessionID, Human: true, ReplyInput: true,
				Params: map[string]any{"text": "Search the knowledge base and answer", "client_msg_id": inputID},
			})
			if err != nil {
				t.Fatal(err)
			}
			c, err := d.LogicalConversation(ctx, "server", sessionID)
			if err != nil || c == nil {
				t.Fatalf("adopted logical=%+v err=%v", c, err)
			}
			if c.History != runtime.history {
				t.Fatalf("adopted source history = %q, want %q", c.History, runtime.history)
			}
			rows, err := d.RecoverableTurns(ctx, "server", sessionID, 10)
			if err != nil || len(rows) != 1 {
				t.Fatalf("turn rows=%d err=%v", len(rows), err)
			}
			turn := rows[0]
			if turn.ClientMsgID != inputID || turn.Epoch != c.Epoch || turn.SegmentID == "" || turn.State != db.TurnPending {
				t.Fatalf("turn=%+v", turn)
			}
			finalText, _ := params["text"].(string)
			digest := sha256.Sum256([]byte(finalText))
			if !bytes.Equal(turn.OwnerTextHash, digest[:]) {
				t.Fatalf("owner hash does not match final SendParams text %q", finalText)
			}
			if len(turn.ConfigFingerprint) != 32 || !bytes.Equal(turn.ConfigFingerprint, turnConfigFingerprint(c)) {
				t.Fatalf("config fingerprint was not captured from the adopted active segment")
			}
			ownerGen, _, latest, err := d.ConversationTurnControls(ctx, "server", sessionID)
			if err != nil {
				t.Fatal(err)
			}
			if ownerGen != turn.OwnerGeneration || latest != inputID {
				t.Fatalf("controls owner_gen=%d latest=%q, turn=%+v", ownerGen, latest, turn)
			}
			// A hub retry with the same message ID is idempotent and must not
			// advance the fence or supersede its own turn.
			if _, err := s.SendParams(ctx, SendParams{
				MachineID: "server", SessionID: sessionID, Human: true, ReplyInput: true,
				Params: map[string]any{"text": "Search the knowledge base and answer", "client_msg_id": inputID},
			}); err != nil {
				t.Fatal(err)
			}
			ownerGen2, _, latest2, err := d.ConversationTurnControls(ctx, "server", sessionID)
			if err != nil || ownerGen2 != ownerGen || latest2 != latest {
				t.Fatalf("retry controls=(%d,%q,%v), before=(%d,%q)", ownerGen2, latest2, err, ownerGen, latest)
			}
		})
	}
}
