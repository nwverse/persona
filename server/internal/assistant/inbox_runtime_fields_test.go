//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Undoing a failed write gives back what the row holds, and the row holds nothing of what only this process knows:
// the item keeps that as it is now, a changed Last drops the events captured for it, and the agent starts it over
// but for the count of its notes, which the write remembers.
func TestInboxRollbackLeavesRuntimeFields(t *testing.T) {
	for _, moved := range []bool{false, true} {
		it := &InboxItem{ID: "event", Title: "stored", Last: "1", Agent: &InboxAgent{State: AgentRunning, told: 3},
			SuggestionAttempts: []*InboxSuggestionAttempt{{Version: 1, Status: suggestionSending}}}
		a, at := it.Agent, it.SuggestionAttempts[0]
		a.savingRetry, a.signaled, a.signaledOf = true, 2, "1"
		w := beginWrite(it)

		it.Title, a.State = "changed", AgentFailed
		if moved {
			it.Last = "2"
		}
		it.externalMoves, it.externalChecking = []assistantwire.ExternalInboxEvent{{Key: "k"}}, true
		it.lastText, it.lastTextOf, it.lastMentioned = "text", it.Last, true
		it.replyClassifySerial, it.receivedInCollection = 5, true
		a.told, a.deliveryFails, a.deliveryAfter = 9, 2, time.Unix(1, 0)
		a.turnDraftSeq, a.turnDraftSeqKnown, a.turnDraftSeqFor = 4, true, "turn"
		at.active, at.approvedPayloadHash, at.hasFrozenTransport = true, "hash", true
		(&inboxBook{}).restore(w)

		if it.Title != "stored" || it.Last != "1" || it.Agent != a || a.State != AgentRunning {
			t.Fatalf("moved %v: the stored fields did not come back: %+v, agent %+v", moved, it, a)
		}
		if kept := len(it.externalMoves) == 1 && it.externalChecking; kept == moved {
			t.Errorf("moved %v: captured events kept: %v", moved, kept)
		}
		if it.lastText != "text" || !it.lastMentioned || it.replyClassifySerial != 5 || !it.receivedInCollection {
			t.Errorf("moved %v: the undo touched what only this process knows: %+v", moved, it)
		}
		if a.told != 3 {
			t.Errorf("moved %v: %d notes counted, want the 3 before the change", moved, a.told)
		}
		if a.savingRetry || a.signaled != 0 || a.signaledOf != "" || a.deliveryFails != 0 || !a.deliveryAfter.IsZero() || a.turnDraftSeqKnown {
			t.Errorf("moved %v: the agent kept runtime state: %+v", moved, a)
		}
		if it.SuggestionAttempts[0] != at || !at.active || at.approvedPayloadHash != "hash" || !at.hasFrozenTransport {
			t.Errorf("moved %v: the undo replaced the attempt a sender holds: %+v", moved, it.SuggestionAttempts[0])
		}
	}
}

// The bytes of inbox.item for the item with every stored field set.
func TestInboxItemJSONBytes(t *testing.T) {
	stored, err := os.ReadFile(filepath.Join("testdata", "item_bytes", "filled_stored.json"))
	if err != nil {
		t.Fatal(err)
	}
	it := &InboxItem{}
	if err := json.Unmarshal(stored, it); err != nil {
		t.Fatal(err)
	}
	h := newInboxHub(t)
	if err := h.Service.inboxReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.Service.inbox.mu.Lock()
	h.Service.inbox.publishItem(it.ID, it)
	h.Service.inbox.mu.Unlock()
	raw, ok := h.Service.InboxItemJSON(context.Background(), it.ID)
	if !ok {
		t.Fatal("no such item")
	}
	var got bytes.Buffer
	if err := json.Indent(&got, raw, "", " "); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("testdata", "inbox_item_json.json")
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(path, append(got.Bytes(), '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(append(got.Bytes(), '\n'), want) {
		t.Fatalf("inbox.item changed: %d bytes, want %d", got.Len()+1, len(want))
	}
}
