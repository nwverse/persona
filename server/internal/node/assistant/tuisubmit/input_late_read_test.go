//go:build unix

package tuisubmit

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
)

// report sends the hub what it does not have yet, as the node does, and returns it.
func (f *inputFixture) report() (sent []string) {
	f.t.Helper()
	if _, err := FlushInputReports(f.t.Context(), f.journal, func(_ context.Context, proof devicewire.ModelInputReport) error {
		sent = append(sent, string(proof.State)+" "+string(proof.ClientMsgID))
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
	return sent
}

func (f *inputFixture) reports(want ...string) {
	f.t.Helper()
	if got := f.report(); !slices.Equal(got, want) {
		f.t.Fatalf("the hub got %q, want %q", got, want)
	}
}

func (f *inputFixture) row(v map[string]any) []byte {
	f.t.Helper()
	raw, _ := json.Marshal(v)
	raw = append(raw, '\n')
	file, err := os.OpenFile(f.session, os.O_APPEND|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = file.Write(raw)
		_ = file.Close()
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return raw
}

func (f *inputFixture) stop() {
	f.t.Helper()
	if err := StopInputs(f.journal, time.Now()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *inputFixture) takeBack(id string) {
	f.row(map[string]any{"type": "queue-operation", "operation": "remove", "content": tuiDeliveryMarker("token-" + id)})
}

// cancelled leaves message "one" typed and then stopped or taken back, settled before Claude Code wrote anything of it.
func cancelled(t *testing.T, how string, reported bool) *inputFixture {
	f := newInputFixture(t)
	f.queue(f.accept("one"), false)
	if how == "stop" {
		f.stop()
	} else {
		f.takeBack("one")
	}
	f.want(f.recover(how == "removal"), "cancelled one")
	if reported {
		f.reports("cancelled one")
		f.want(f.recover(true), "") // the hub has it, and the journal was cleaned
	}
	return f
}

func TestTUILateReadWinsOverCancelled(t *testing.T) {
	for _, how := range []string{"stop", "removal"} {
		for _, reported := range []bool{false, true} {
			for _, seen := range []string{"by the running process", "by the process that starts", "after a restart"} {
				name := how + ", read seen " + seen
				if reported {
					name += ", hub has the cancellation"
				}
				t.Run(name, func(t *testing.T) {
					f := cancelled(t, how, reported)
					var got []devicewire.ModelInputReport
					switch seen {
					case "by the running process":
						j := f.open()
						got = j.Observe(f.row(map[string]any{"type": "user", "uuid": "read-one", "message": map[string]any{"content": tuiDeliveryMarker("token-one")}}))
						_ = j.Close()
					case "by the process that starts":
						f.read("one")
						j := f.open()
						got = j.Reinspect()
						_ = j.Close()
					case "after a restart":
						f.read("one")
						f.want(f.recover(true), "read one") // and nothing is typed again
					}
					if seen != "after a restart" && (len(got) != 1 || got[0].State != tuiInputRead || got[0].ModelLine != "read-one") {
						t.Fatalf("the late read: %v", got)
					}
					f.reports("read one")
					f.stop() // a read stays a read
					f.want(f.recover(true), "")
					f.reports()
				})
			}
		}
	}
}

func TestTUIReadStaysReadAfterStop(t *testing.T) {
	f := newInputFixture(t)
	f.queue(f.accept("one"), false)
	f.read("one")
	f.want(f.recover(true), "read one")
	f.stop()
	f.takeBack("one")
	f.want(f.recover(true), "read one")
	f.reports("read one")
}

func TestTUICancelledUnreadIsNotSentAgain(t *testing.T) {
	for _, how := range []string{"stop", "removal"} {
		t.Run(how, func(t *testing.T) {
			f := cancelled(t, how, true)
			for range 3 { // restarts
				f.want(f.recover(true), "")
				f.reports()
			}
			j := f.open()
			if got := j.Reinspect(); len(got) != 0 {
				t.Fatalf("an unread message changed: %v", got)
			}
			original := j.inputs[0]
			line, _ := json.Marshal(map[string]any{"client_msg_id": "one", "uuid": "token-one", "sent_at": original.Sent})
			for _, retry := range []bool{true, false} {
				if _, send, _ := j.StageLine(line, f.session, CaptureInputPane(41), retry); send {
					t.Fatalf("the cancelled message went in again (replay %v)", retry)
				}
			}
			_ = j.Close()
			f.row(map[string]any{"type": "user", "uuid": "other", "message": map[string]any{"content": "another message"}})
			f.want(f.recover(true), "")
		})
	}
}

// A cancelled message waits a day for its late read. One never typed has none to wait for.
func TestTUICancelledIsKeptForADay(t *testing.T) {
	path := newInputFixture(t).journal
	entry := func(id string, status tuiInputStatus, age time.Duration, waiting bool) tuiPendingInput {
		return tuiPendingInput{ID: id, Token: id, Status: status, Sent: time.Now().Add(-age), Waiting: waiting}
	}
	inputs := []tuiPendingInput{
		entry("recent", tuiInputCancelled, 23*time.Hour, false),
		entry("old", tuiInputCancelled, 25*time.Hour, false),
		entry("never typed", tuiInputCancelled, 0, true),
		entry("read", tuiInputRead, 0, false),
	}
	writeReportFixture(t, path, inputs)
	acks, _ := json.Marshal(inputReports(inputs))
	writeInputFixture(t, path+".acks", acks)
	j, err := OpenInputJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	if _, _, err := j.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(j.inputs) != 1 || j.inputs[0].ID != "recent" {
		t.Fatalf("kept %v", inputReports(j.inputs))
	}
}

// Keeping the entry must not swallow what the owner sends again under the same delivery ID, or lose the earlier read
// when that one is stopped too.
func TestTUIOwnerResendAfterCancelled(t *testing.T) {
	again := func(f *inputFixture) []byte {
		line := f.line("one", "token-again")
		if err := AcceptInput(f.journal, line); err != nil {
			t.Fatal(err)
		}
		return line
	}
	t.Run("typed", func(t *testing.T) {
		f := cancelled(t, "stop", true)
		f.queue(again(f), false)
	})
	t.Run("the process ended before typing it", func(t *testing.T) {
		f := cancelled(t, "stop", true)
		line := again(f)
		f.want(f.recover(true), "replay one")
		f.queue(line, true)
	})
	t.Run("the same after an unconfirmed one", func(t *testing.T) {
		f := newInputFixture(t)
		f.queue(f.accept("one"), false)
		f.want(f.recover(false), "unconfirmed one")
		f.reports("unconfirmed one")
		line := again(f)
		f.want(f.recover(true), "replay one")
		f.queue(line, true)
	})
	for _, typed := range []bool{true, false} {
		t.Run("stopped as well", func(t *testing.T) {
			f := cancelled(t, "removal", true)
			line := again(f)
			f.stop()
			if typed {
				j := f.open()
				if _, send, err := j.StageLine(line, f.session, CaptureInputPane(41), false); send || err == nil {
					t.Fatalf("a stopped message went in: %v, %v", send, err)
				}
				_ = j.Close()
			}
			f.want(f.recover(true), "")
			f.read("one")
			f.want(f.recover(true), "read one")
		})
	}
}
