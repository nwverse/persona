package bot

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func queueText(id, parent string) queueMessage {
	return queueMessage{id: id, parent: parent, kind: "text", text: "say " + id}
}

// queueTest runs play in a bubble whose clock moves only while everything waits, then stops the process.
func queueTest(t *testing.T, name string, play func(t *testing.T, w *queueWorld)) {
	t.Run(name, func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			w := newQueueWorld(t)
			play(t, w)
			w.stop()
		})
	})
}

func (w *queueWorld) ack(messages ...queueMessage) {
	w.t.Helper()
	for _, m := range messages {
		if !w.send(m.event()) {
			w.t.Fatalf("%s was not acknowledged", m.id)
		}
	}
}

func (w *queueWorld) pass(d time.Duration) {
	time.Sleep(d) // sleep-ok: the clock is synctest's
	synctest.Wait()
}

func (w *queueWorld) expect(ids ...string) {
	w.t.Helper()
	if got := w.hub.ids(); !slices.Equal(got, ids) {
		w.t.Fatalf("the hub has %v, want %v", got, ids)
	}
}

func TestInboundQueueOrder(t *testing.T) {
	queueTest(t, "a text waits for the image before it, other chats do not", func(t *testing.T, w *queueWorld) {
		w.platform.delay["om_img"] = 10 * time.Second
		group := queueText("om_group", "")
		group.lane = 1
		w.ack(queueMessage{id: "om_img", kind: "image"}, queueText("om_what", ""), group)
		w.expect("om_group")
		w.pass(11 * time.Second)
		w.expect("om_group", "om_img", "om_what")
	})
	queueTest(t, "a topic waits only for itself", func(t *testing.T, w *queueWorld) {
		w.platform.delay["om_img"] = 10 * time.Second
		one, other := queueText("om_one", ""), queueText("om_other", "")
		one.lane, other.lane = 2, 3
		w.ack(queueMessage{id: "om_img", kind: "image", lane: 2}, one, other)
		w.expect("om_other")
		w.pass(11 * time.Second)
		w.expect("om_other", "om_img", "om_one")
	})
}

func TestInboundQueueKeepsWhatItAcknowledged(t *testing.T) {
	image := queueMessage{id: "om_img", kind: "image"}
	queueTest(t, "a failed store is not acknowledged", func(t *testing.T, w *queueWorld) {
		w.records.faults.set(faultRefused)
		if w.send(image.event()) {
			t.Fatal("acknowledged a message that is neither stored nor delivered")
		}
		w.pass(time.Minute)
		w.expect()
		w.ack(image)
		w.pass(time.Second)
		w.expect("om_img")
	})
	queueTest(t, "a message whose store only looked failed leaves no record", func(t *testing.T, w *queueWorld) {
		w.platform.delay["om_img"] = time.Second
		w.ack(image)
		w.records.faults.set(faultLost)
		if w.send(queueText("om_txt", "").event()) {
			t.Fatal("acknowledged a store without an answer")
		}
		w.pass(2 * time.Second)
		w.ack(queueText("om_txt", "")) // its lane is idle by now
		w.pass(time.Second)
		w.expect("om_img", "om_txt")
		if n := w.records.waiting(); n != 0 {
			t.Fatalf("%d records left", n)
		}
	})
	queueTest(t, "a full queue is not acknowledged", func(t *testing.T, w *queueWorld) {
		w.platform.delay["om_img"] = 10 * time.Second
		w.ack(image)
		for i := range maxInboundPending - 1 {
			w.ack(queueText("om_"+string(rune('0'+i)), ""))
		}
		if w.send(queueText("om_over", "").event()) {
			t.Fatal("acknowledged a message beyond the bound")
		}
		w.pass(11 * time.Second)
		w.ack(queueText("om_over", ""))
		if got := len(w.hub.ids()); got != maxInboundPending+1 {
			t.Fatalf("delivered %d, want %d", got, maxInboundPending+1)
		}
	})
	queueTest(t, "delivery backs off until the hub takes it", func(t *testing.T, w *queueWorld) {
		w.hub.faults.set(faultRefused, faultRefused, faultRefused)
		w.ack(image, queueText("om_txt", ""))
		w.pass(3400 * time.Millisecond) // after 0.5 s, 1 s and 2 s
		w.expect()
		w.pass(200 * time.Millisecond)
		w.expect("om_img", "om_txt")
		if n := w.records.waiting(); n != 0 {
			t.Fatalf("%d records left after delivery", n)
		}
	})
	queueTest(t, "the next run delivers the rest in order", func(t *testing.T, w *queueWorld) {
		w.platform.delay["om_img"] = time.Minute
		long := queueText("om_long", "")
		long.text = strings.Repeat("<长>", 60_000) // well beyond one record
		guest := messageEnvelope(guestGroupMention)
		w.ack(image, queueText("om_b", ""), long, queueText("om_c", ""), queueMessage{id: "om_gimg", kind: "image", lane: 1})
		if !w.send(guest) {
			t.Fatal("visitor not acknowledged")
		}
		synctest.Wait()
		for key := range w.records.records[receiptCollection] {
			if raw := string(w.records.get(receiptCollection, key)); strings.Contains(raw, "t-secret") || strings.Contains(raw, "PNG") {
				t.Fatalf("%s stores a token or a download", key)
			}
		}
		w.stop()
		clear(w.platform.delay)
		w.start()
		w.pass(time.Second)
		var private []string
		for _, m := range w.hub.messages() {
			if m.ChatID == "oc_dm" {
				private = append(private, m.ID)
			}
			if m.ID == "om_long" && m.Text != long.text {
				t.Fatalf("long text changed: %d bytes, want %d", len(m.Text), len(long.text))
			}
			if m.ID == "om_guest_1" && (m.Owner == nil || *m.Owner || m.Guest == nil || m.Guest.SenderID != "ou_guest_9") {
				t.Fatalf("visitor identity changed: %+v", m)
			}
		}
		if want := []string{"om_img", "om_b", "om_long", "om_c"}; !slices.Equal(private, want) || len(w.hub.ids()) != 6 {
			t.Fatalf("private order = %v of %v, want %v", private, w.hub.ids(), want)
		}
		w.ack(image) // delivered again after the restart
		w.pass(time.Second)
		if n := w.hub.answered["2 om_img"]; n != 1 || w.records.waiting() != 0 {
			t.Fatalf("delivered %d times, %d records left", n, w.records.waiting())
		}
	})
	queueTest(t, "a new pairing never gets the last one's messages", func(t *testing.T, w *queueWorld) {
		w.platform.delay["om_img"] = 10 * time.Second
		w.ack(image, queueText("om_b", ""))
		w.stop()
		w.who.Pair = "p2"
		w.start()
		w.pass(time.Minute)
		w.expect()
		if n := w.records.waiting(); n != 0 {
			t.Fatalf("%d records left", n)
		}
	})
	queueTest(t, "the hub's refusal of a visitor is final", func(t *testing.T, w *queueWorld) {
		job := &inboundJob{}
		if err := json.Unmarshal([]byte(`{"msg":{"id":"om_g","chat_id":"oc_group_1","guest":{}}}`), job); err != nil {
			t.Fatal(err)
		}
		job.Owner, job.Pair, job.Generation, job.Msg.Text = w.who.Owner, w.who.Pair, w.who.Generation, "hi"
		w.s.cfg.host = refusingHost{}
		if n := w.s.deliverInbound(t.Context(), job); n != 1 {
			t.Fatalf("finished %d jobs, want 1", n)
		}
	})
}

// refusingHost ends a visitor's request the way the hub does.
type refusingHost struct{ hubRun }

func (refusingHost) ChannelReceive(context.Context, string, wire.ChannelMessage) error {
	return &ext.Error{Code: guestIgnoredCode}
}

func TestForwardAndNote(t *testing.T) {
	forward, note := queueMessage{id: "om_f1", kind: "forward"}, queueText("om_note", "om_f1")
	history := func(t *testing.T, w *queueWorld, id string, want bool) {
		t.Helper()
		for _, m := range w.hub.messages() {
			if m.ID == id && strings.Contains(m.Forward, "history of om_f1;") != want {
				t.Fatalf("%s carries %q, want the history: %v", id, m.Forward, want)
			}
		}
	}
	queueTest(t, "the note carries the forward before it, across a restart", func(t *testing.T, w *queueWorld) {
		w.ack(forward)
		w.pass(500 * time.Millisecond)
		w.ack(note)
		w.restart()
		w.pass(time.Second)
		w.expect("om_note")
		history(t, w, "om_note", true)
		w.restart()
		w.ack(forward) // delivered again: its note brought it
		w.pass(time.Minute)
		w.expect("om_note")
	})
	queueTest(t, "a forward alone goes in after the wait", func(t *testing.T, w *queueWorld) {
		w.ack(forward)
		w.pass(2900 * time.Millisecond)
		w.expect()
		w.pass(200 * time.Millisecond)
		w.expect("om_f1")
		history(t, w, "om_f1", true)
	})
	for _, gap := range []time.Duration{0, 10 * time.Second} { // the forward comes while the note is read, or after
		queueTest(t, "a note that could not read its forward does not stand for it, gap "+gap.String(), func(t *testing.T, w *queueWorld) {
			w.platform.delay["om_f1"], w.platform.refusals["om_f1"] = time.Second, 1
			w.ack(note)
			w.pass(gap)
			w.ack(forward)
			w.pass(10 * time.Second)
			w.expect("om_note", "om_f1")
			history(t, w, "om_note", false)
			history(t, w, "om_f1", true)
		})
	}
	queueTest(t, "nor after a lost answer and a restart", func(t *testing.T, w *queueWorld) {
		w.platform.refusals["om_f1"] = 1
		w.hub.faults.set(faultLost)
		w.ack(note)
		w.pass(100 * time.Millisecond)
		w.restart() // now the history can be read, but the hub keeps the note it has
		w.pass(time.Second)
		w.ack(forward)
		w.pass(10 * time.Second)
		w.expect("om_note", "om_f1")
		history(t, w, "om_f1", true)
	})
	queueTest(t, "nor when the restart finds the two as a pair", func(t *testing.T, w *queueWorld) {
		w.platform.refusals["om_f1"] = 1
		w.records.faults.set(faultLost)
		if w.send(forward.event()) {
			t.Fatal("acknowledged a store without an answer")
		}
		w.hub.faults.set(faultLost)
		w.ack(note)
		w.pass(100 * time.Millisecond)
		w.restart()
		w.pass(time.Second)
		w.ack(forward)
		w.pass(10 * time.Second)
		history(t, w, "om_f1", true)
		if got := w.hub.ids(); !slices.Contains(got, "om_f1") || !slices.Contains(got, "om_note") {
			t.Fatalf("the hub has %v, want both", got)
		}
	})
}
