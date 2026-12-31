package ultracode

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

const (
	onCommand  = "/effort ultracode on"
	offCommand = "/effort ultracode off"
)

func TestUltracodeReadsItsVerdictBack(t *testing.T) {
	d := newDesk(t)
	d.onType = obeys
	for _, on := range []bool{true, false} {
		if err := d.request(on); err != nil {
			t.Fatal(err)
		}
		if s := d.row(); s.Ultracode == nil || *s.Ultracode != on || s.UltracodePending || s.UltracodeNote != "" {
			t.Fatalf("row: %+v", s)
		}
	}
	if got := d.commands(); !slices.Equal(got, []string{onCommand, offCommand}) {
		t.Fatalf("commands: %v", got)
	}
}

// Only the foreground turn holds a switch back (#5510): at work or waiting on the user nothing is typed, the latest
// request wins, and waiting for a turn is no failed try.
func TestUltracodeQueuesWhileTheAgentIsBusy(t *testing.T) {
	for _, status := range []string{proto.StatusWorking, proto.StatusBlocked} {
		t.Run(status, func(t *testing.T) {
			d := newDesk(t)
			d.onType = obeys
			d.agent.AgentStatus = status
			for _, on := range []bool{true, false, true} {
				if err := d.request(on); err != nil {
					t.Fatal(err)
				}
			}
			if s := d.row(); !s.UltracodePending || s.Ultracode != nil || len(d.commands()) != 0 {
				t.Fatalf("queued: %+v, typed %v", s, d.commands())
			}
			d.look(func(u *state) {
				if u.failures != 0 {
					t.Errorf("waiting for the turn counted as a failure: %d", u.failures)
				}
			})
			d.with(func() { d.agent.AgentStatus = proto.StatusDone })
			if typed, err := d.Apply(context.Background(), sid, pane); !typed || err != nil {
				t.Fatalf("after the turn: %v %v", typed, err)
			}
			if got := d.commands(); !slices.Equal(got, []string{onCommand}) {
				t.Fatalf("typed: %v", got)
			}
		})
	}
}

func TestUltracodeRunsQueuedRequestAfterTheTurn(t *testing.T) {
	d := newDesk(t)
	d.onType = obeys
	d.agent.AgentStatus = proto.StatusWorking
	if err := d.request(true); err != nil {
		t.Fatal(err)
	}
	d.with(func() { d.agent.AgentStatus = proto.StatusDone })
	d.look(func(u *state) { u.retryAt = time.Time{} })
	d.row()
	until(t, "the queued switch", func() (done bool) {
		d.look(func(u *state) { done = u.Value != nil && bool(*u.Value) && u.pending == nil && !u.applying })
		return done
	})
}

func TestUltracodeRejectionAndModelChange(t *testing.T) {
	d := newDesk(t)
	d.seen = Evidence{version: "2.1.318", versionAt: time.Now(), model: "sonnet"}
	d.onType = answers("Ultracode isn't available on Sonnet. Switch to Opus to use it.")
	if err := d.request(true); err == nil || !strings.Contains(err.Error(), "Sonnet") {
		t.Fatalf("refusal: %v", err)
	}
	if err := d.request(true); err == nil {
		t.Fatal("retry on rejected model accepted")
	}
	if got := d.commands(); len(got) != 1 {
		t.Fatalf("repeated unsupported command: %v", got)
	}
	d.with(func() { d.seen.model, d.onType = "opus", obeys })
	if err := d.request(true); err != nil {
		t.Fatalf("model changed: %v", err)
	}
}

func TestUltracodeRefusesAssistantGuestsAndOtherAgents(t *testing.T) {
	d := newDesk(t)
	for _, tc := range []struct {
		name string
		set  func(on bool)
	}{
		{"assistant", func(on bool) { d.assistant = on }},
		{"guest", func(on bool) { d.guest = on }},
		{"other agent", func(on bool) { d.agent.Agent = map[bool]string{true: "codex", false: "claude"}[on] }},
	} {
		tc.set(true)
		if err := d.request(true); codeOf(err) != UnsupportedCode {
			t.Errorf("%s accepted ultracode: %v", tc.name, err)
		}
		tc.set(false)
	}
	if got := d.commands(); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestUltracodeIgnoresVerdictFromPreviousProcess(t *testing.T) {
	d := newDesk(t)
	d.onType = func(d *desk, text string) (error, error) {
		d.Begin(sid, true, 0, time.Now())
		return obeys(d, text)
	}
	if err := d.request(true); err == nil {
		t.Fatal("previous process verdict accepted")
	}
	d.look(func(u *state) {
		if u.Value == nil || *u.Value || u.note != "" {
			t.Fatalf("new process polluted: %s", show(u))
		}
	})
}

// When session.ultracode commits dismiss_lost before the toggle is refused by a dialog, it says so
// (partial), so client_ops does not record the committed dismissal as failed.
func TestUltracodeDismissLostWithBlockedToggleReturnsPartial(t *testing.T) {
	blocked := func(*desk, string) (error, error) {
		return refused(screen.DialogOpen), errors.New("interactive input required")
	}
	d := newDesk(t)
	d.onType = blocked
	d.look(func(u *state) { u.LostAt = &recordwire.UltracodeLoss{Time: time.Now().UTC()} })
	partial, err := d.Set(context.Background(), sid, new(true), true)
	if !partial || codeOf(err) != "dialog_open" {
		t.Fatalf("dismiss+blocked = partial %v, %v; want a partial dialog_open", partial, err)
	}
	d.look(func(u *state) {
		if !u.LostDismissed || u.LostAt != nil {
			t.Fatalf("lost notice was not dismissed: %s", show(u))
		}
	})

	// When a replacement toggle without dismiss_lost is definitively refused (delivered=none), preserve the previously
	// queued ultracode toggle instead of dropping it.
	t.Run("refused replacement preserves prior queued toggle", func(t *testing.T) {
		d := newDesk(t)
		d.onType = blocked
		d.look(func(u *state) { u.pending, u.note = new(false), "waiting for turn" })
		if code, data := deliveryOf(t, d.request(true)); code != "dialog_open" || data["delivered"] != "none" {
			t.Fatalf("refused replacement = code=%q data=%v, want dialog_open delivered=none", code, data)
		}
		d.look(func(u *state) {
			if u.pending == nil || *u.pending || u.note != "waiting for turn" {
				t.Fatalf("prior queued toggle was lost: %s", show(u))
			}
		})
	})

	// If a new Claude process begins while a replacement toggle is refused, do not restore the old process's queue.
	t.Run("refused replacement does not restore prior queue across process change", func(t *testing.T) {
		d := newDesk(t)
		d.Begin(sid, false, time.Minute, time.Now().Add(-time.Second))
		d.look(func(u *state) { u.pending = new(false) })
		d.onType = func(d *desk, text string) (error, error) {
			d.Begin(sid, true, 0, time.Now())
			return blocked(d, text)
		}
		if code, data := deliveryOf(t, d.request(true)); code != "dialog_open" || data["delivered"] != "none" {
			t.Fatalf("code=%q data=%v, want dialog_open delivered=none", code, data)
		}
		d.look(func(u *state) {
			if u.pending != nil {
				t.Fatalf("old process's queued toggle leaked onto new process: %v", *u.pending)
			}
		})
	})
}

func TestUltracodeCheckStart(t *testing.T) {
	d := newDesk(t)
	d.version = "2.1.200" // too old for the switch
	if err := d.CheckStart(context.Background()); codeOf(err) != UnsupportedCode {
		t.Fatalf("on with an old CLI: %v", err)
	}
	d.version = "2.1.318"
	if err := d.CheckStart(context.Background()); err != nil {
		t.Fatalf("on with a new CLI: %v", err)
	}
	d.screenful = false
	if err := d.CheckStart(context.Background()); codeOf(err) != UnsupportedCode {
		t.Fatalf("on in a host without screens: %v", err)
	}
}

// A draft at the computer keeps the switch queued: the request is accepted, its note is a fixed text that quotes
// nothing typed there, and the tries back off. So does a screen that cannot be read for a moment (herdr restarting).
func TestUltracodeWaitsWithAFixedNoteAndBacksOff(t *testing.T) {
	for _, tc := range []struct {
		name, note string
		block      func(d *desk)
	}{
		{"draft", draftNote, func(d *desk) { d.box = refused(screen.InputDraft) }},
		{"dialog", dialogNote, func(d *desk) { d.box = refused(screen.DialogOpen) }},
		{"unread screen", screenWaitNote, func(d *desk) { d.unread = errors.New("herdr is restarting") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDesk(t)
			tc.block(d)
			if err := d.request(true); err != nil {
				t.Fatalf("a queued request was answered as failed: %v", err)
			}
			if s := d.row(); !s.UltracodePending || s.UltracodeNote != tc.note {
				t.Fatalf("row: %+v", s)
			}
			var waits []time.Duration
			for range 3 {
				before := time.Now()
				if _, err := d.Apply(context.Background(), sid, pane); err != nil {
					t.Fatal(err)
				}
				d.look(func(u *state) { waits = append(waits, u.retryAt.Sub(before)) })
			}
			if !(waits[0] < waits[1] && waits[1] < waits[2]) {
				t.Fatalf("no backoff: %v", waits)
			}
			if got := d.commands(); len(got) != 0 {
				t.Fatalf("typed: %v", got)
			}
		})
	}
}

func TestUltracodeBackoff(t *testing.T) {
	var u state
	now := time.Now()
	var got []time.Duration
	for range 10 {
		u.backoff(now)
		got = append(got, u.retryAt.Sub(now))
	}
	if got[0] != retryAfter || got[1] != 2*retryAfter || got[len(got)-1] != retryMax {
		t.Fatalf("waits %v", got)
	}
}

// Asking for the value the process has while the other one waits takes the queued request back.
func TestUltracodeRequestBackToTheCurrentValueCancelsTheQueue(t *testing.T) {
	d := newDesk(t)
	d.agent.AgentStatus = proto.StatusWorking
	d.look(at(false, time.Now()))
	for _, on := range []bool{true, false} {
		if err := d.request(on); err != nil {
			t.Fatal(err)
		}
	}
	if s := d.row(); s.UltracodePending {
		t.Fatalf("still queued: %+v", s)
	}
	if got := d.commands(); len(got) != 0 {
		t.Fatalf("typed: %v", got)
	}
}

// A host that takes messages only (botmux): the switch is refused at once, and a switch queued before (an older node)
// ends with a note and a pause instead of being tried again on every list.
func TestUltracodeHostWithoutAScreen(t *testing.T) {
	d := newDesk(t)
	d.screenful = false
	if err := d.request(true); codeOf(err) != UnsupportedCode {
		t.Fatalf("refusal: %v", err)
	}
	d.look(func(u *state) { u.pending = new(true) })
	if _, err := d.Apply(context.Background(), sid, pane); codeOf(err) != UnsupportedCode {
		t.Fatalf("queued: %v", err)
	}
	d.look(func(u *state) {
		if u.pending != nil || u.note != screenlessNote || !u.retryAt.After(time.Now()) {
			t.Fatalf("%s retry %v", show(u), u.retryAt)
		}
	})
	if got := d.commands(); len(got) != 0 {
		t.Fatalf("typed: %v", got)
	}
}

// The version gate reads only what this process wrote: a newer CLI resuming a session an old one wrote is tried.
func TestUltracodeVersionGateWaitsForThisProcess(t *testing.T) {
	d := newDesk(t)
	d.onType = obeys
	d.seen = Evidence{version: "2.1.283", versionAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), model: "opus"}
	d.Begin(sid, true, 0, time.Now()) // resumed by a CLI that has written nothing yet
	if s := d.row(); s.UltracodeNote != "" {
		t.Fatalf("the old process's version made a note: %q", s.UltracodeNote)
	}
	if err := d.request(true); err != nil {
		t.Fatalf("refused on the old process's version: %v", err)
	}
	d.with(func() { d.seen.versionAt = time.Now().Add(time.Second) })
	if err := d.request(true); codeOf(err) != UnsupportedCode || !strings.Contains(err.Error(), "升级") {
		t.Fatalf("this process's old version: %v", err)
	}
	if s := d.row(); !strings.Contains(s.UltracodeNote, "升级") {
		t.Fatal(s.UltracodeNote)
	}
	// Offline, nothing of a version is shown.
	row := proto.Session{SessionID: sid, Agent: "claude", Status: proto.StatusOffline}
	d.Row(&row, d)
	if row.UltracodeNote != "" {
		t.Fatalf("offline note %q", row.UltracodeNote)
	}
}

// A switch that keeps waiting is tried again by the list later and later. A try pushes the list as one that may not
// have changed (NotifyChanged), once: not the whole list every few seconds.
func TestUltracodeRetriesPushOnlyChangedLists(t *testing.T) {
	d := newDesk(t)
	d.box = refused(screen.InputDraft)
	d.look(func(u *state) { u.pending = new(true) })
	for try := 1; try <= 3; try++ {
		d.look(func(u *state) { u.retryAt = time.Time{} }) // as if the pause were over
		d.row()
		until(t, "the try", func() bool { d.mu.Lock(); defer d.mu.Unlock(); return d.published == try })
		d.look(func(u *state) {
			if u.failures != try || u.applying {
				t.Errorf("try %d: failures %d, applying %v", try, u.failures, u.applying)
			}
		})
	}
	if d.notified != 0 || len(d.commands()) != 0 {
		t.Fatalf("pushed whole lists %d times, typed %v", d.notified, d.commands())
	}
}

// The list's try of a queued switch waits its turn at the input like a message, and decides again once it has it: a
// message's own try meanwhile may have put the switch off.
func TestUltracodeRetryDecidesAgainOnceItHasTheInput(t *testing.T) {
	d := newDesk(t)
	d.box = refused(screen.InputDraft)
	d.look(func(u *state) { u.pending = new(true) })
	unlock, err := d.InputTurn(context.Background(), sid) // a message is being typed
	if err != nil {
		t.Fatal(err)
	}
	d.row() // the list starts a try, which waits for the input
	d.look(func(u *state) {
		if !u.applying {
			t.Fatal("the list started no try")
		}
		u.retryAt = time.Now().Add(time.Minute) // the message's try found the draft and put the switch off
	})
	unlock()
	until(t, "the try to end", func() (ended bool) { d.look(func(u *state) { ended = !u.applying }); return ended })
	d.look(func(u *state) {
		if u.failures != 0 {
			t.Fatalf("tried again before its time: %d", u.failures)
		}
	})
	if d.reads != 0 || len(d.commands()) != 0 {
		t.Fatalf("looked at the pane %d times, typed %v", d.reads, d.commands())
	}
}
