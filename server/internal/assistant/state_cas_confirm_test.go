package assistant

import (
	"testing"
	"time"
)

// TestRelayStockConfirmAdmission covers the read-back check used after a write receipt is lost: only the candidate
// with the same delivery id and the same content counts; a replaced body, another message or no candidate does not.
func TestRelayStockConfirmAdmission(t *testing.T) {
	at := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	want := relayMsg{From: "conv_main", Tool: "conversation_send", Text: "hello", At: at, OnceID: "same-id"}
	newStock := func(candidate *relayMsg) *relayStock {
		return &relayStock{relayReceiver: relayReceiver{to: "side"}, candidate: candidate}
	}

	t.Run("same id and content", func(t *testing.T) {
		r := newStock(&want)
		if !r.confirmAdmission([]relayMsg{want}) {
			t.Fatal("the identical candidate must be confirmed")
		}
	})
	t.Run("same id replaced content", func(t *testing.T) {
		replaced := want
		replaced.Text = "different body"
		r := newStock(&want)
		if r.confirmAdmission([]relayMsg{replaced}) {
			t.Fatal("a message whose content was replaced must not confirm the candidate")
		}
	})
	t.Run("different id", func(t *testing.T) {
		other := want
		other.OnceID = "other-id"
		r := newStock(&want)
		if r.confirmAdmission([]relayMsg{other}) {
			t.Fatal("another delivery id must not confirm the candidate")
		}
	})
	t.Run("absent", func(t *testing.T) {
		r := newStock(&want)
		if r.confirmAdmission(nil) {
			t.Fatal("an empty queue must not confirm the candidate")
		}
	})
	t.Run("no candidate", func(t *testing.T) {
		r := newStock(nil)
		if r.confirmAdmission([]relayMsg{want}) {
			t.Fatal("without a candidate there is nothing to confirm")
		}
	})
}
