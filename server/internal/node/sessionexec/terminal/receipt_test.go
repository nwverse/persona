package terminal

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
)

func TestUnknownPromptNeverResubmits(t *testing.T) {
	d := sessionexec.NewDirectory()
	var attempts int
	var first error
	input := Input{}
	for i := range 2 {
		got, err := d.Deliveries().SendOnce(t.Context(), "same-input", nil, func(context.Context) error {
			attempts++
			return input.PromptFailed("session", "w1:p1", errors.New("transport disconnected after write"))
		})
		if i == 0 {
			first = err
		}
		if !sessionexec.MaybeDelivered(err) || got.Replayed() != (i > 0) || err != first || attempts != 1 {
			t.Fatalf("attempt %d replay=%v err=%v writes=%d", i, got.Replayed(), err, attempts)
		}
	}
}

type queueLog int

func (l *queueLog) Queued(string, string, assistantwire.RelayOnceID) { (*l)++ }

func TestTerminalQueuedReceiptReplaysItsGuarantee(t *testing.T) {
	for _, durable := range []bool{false, true} {
		d := sessionexec.NewDirectory()
		var reports queueLog
		for i := range 2 {
			receipt, err := d.Deliveries().SendOnce(t.Context(), "queued", nil, func(ctx context.Context) error {
				if i > 0 {
					t.Fatal("replayed queue wrote another message")
				}
				sessionexec.MarkQueued(ctx, durable)
				return nil
			})
			queued := ReportQueued(&reports, "session", inputwire.SendOptions{}, receipt)
			if err != nil || receipt.Durable() != durable || receipt.Replayed() != (i > 0) || !queued || reports != 1 {
				t.Fatalf("durable=%v attempt=%d got %+v, %v, %v", durable, i, receipt, queued, err)
			}
		}
	}
}

func TestDefiniteRejectionAllowsAnExplicitRetry(t *testing.T) {
	d := sessionexec.NewDirectory()
	attempts := 0
	deliver := func(context.Context) error {
		attempts++
		if attempts == 1 {
			return sessionexec.Refusal("dialog_open", "answer the dialog first", nil)
		}
		return nil
	}
	first, err := d.Deliveries().SendOnce(t.Context(), "one", nil, deliver)
	if !sessionexec.ConfirmedNotDelivered(err) || first.Queued() || first.Replayed() || first.Durable() || attempts != 1 {
		t.Fatalf("refused send: %+v, %v, writes %d", first, err, attempts)
	}
	for i := range 2 {
		receipt, err := d.Deliveries().SendOnce(t.Context(), "one", nil, deliver)
		if err != nil || receipt.Queued() || receipt.Durable() || receipt.Replayed() != (i == 1) || attempts != 2 {
			t.Fatalf("confirmed send: %+v, %v, writes %d", receipt, err, attempts)
		}
	}
}
