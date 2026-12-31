package ultracode

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func at(value bool, when time.Time) func(u *state) {
	return func(u *state) { u.Value, u.At = new(recordwire.UltracodeSwitch(value)), when }
}

// hook hands on a hook of the session as the node does.
func (d *desk) hook(in hookwire.Input, resent bool) {
	in.SessionID = sid
	if StartsProcess(in, resent) {
		d.Hooked(in)
	}
}

func TestUltracodeProcessResumeAndStateReload(t *testing.T) {
	d := newDesk(t)
	before := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)
	started := before.Add(time.Hour)
	recordtest.Put(d.records, sid, recordtest.Row{Launcher: "claude", Cwd: "/work/project", Model: "opus", StartedAt: before}) // Persona's
	d.look(at(true, before))
	d.look(func(u *state) { u.pending, u.note, u.rejectedModel = new(true), "old refusal", "old-model" })
	d.Begin(sid, true, time.Minute, started)
	d.look(func(u *state) {
		if u.Value == nil || bool(*u.Value) || !u.Since.Equal(started) || !u.At.Equal(started) || u.LostAt == nil || !u.LostAt.Equal(started) {
			t.Fatalf("resume must be off with a loss marker: %s", show(u))
		}
		if u.pending != nil || u.note != "" || u.rejectedModel != "" {
			t.Fatalf("resume kept a requested value or rejection: %s", show(u))
		}
	})
	st, ok := recordtest.Get(d.records, sid)
	if !ok || st.Ultracode == nil {
		t.Fatal("resume boundary was not persisted")
	}
	if st.Launcher != "claude" || st.Cwd != "/work/project" || st.Model != "opus" || !st.StartedAt.Equal(before) {
		t.Fatalf("writing the observation changed the rest of the record: %+v", st)
	}
	encoded, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var loaded recordtest.Row
	if err := json.Unmarshal(encoded, &loaded); err != nil {
		t.Fatal(err)
	}
	restarted := newDesk(t)
	recordtest.Load(restarted.records, map[string]recordtest.Row{sid: loaded})
	restarted.look(func(u *state) {
		u.observe(Evidence{value: new(true), at: before})
		if u.Value == nil || bool(*u.Value) || !u.Since.Equal(started) || u.LostAt == nil || !u.LostAt.Equal(started) {
			t.Fatalf("node reload let old history re-enable ultracode: %s", show(u))
		}
		u.observe(Evidence{value: new(true), at: started.Add(time.Minute)})
		if u.Value == nil || !*u.Value || u.LostAt != nil {
			t.Fatalf("confirmed re-enable did not clear the loss marker: %s", show(u))
		}
	})
}

func TestUltracodeHookProcessBoundaries(t *testing.T) {
	for _, tt := range []struct {
		name, event, source, agentID string
		reconnect                    bool
	}{
		{"clear", "SessionStart", "clear", "", false},
		{"compact", "SessionStart", "compact", "", false},
		{"hook reconnect", "SessionStart", "resume", "", true},
		{"sidechain", "SessionStart", "resume", "child", false},
		{"other hook", "UserPromptSubmit", "resume", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := newDesk(t)
			started := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)
			d.look(at(true, started))
			d.look(func(u *state) { u.Since = started })
			d.hook(hookwire.Input{HookEventName: tt.event, Source: tt.source, AgentID: hookwire.AgentID(tt.agentID)}, tt.reconnect)
			d.look(func(u *state) {
				if u.Value == nil || !bool(*u.Value) || !u.Since.Equal(started) || u.LostAt != nil {
					t.Fatalf("non-process hook reset ultracode: %s", show(u))
				}
			})
		})
	}
	for _, source := range []string{"startup", "resume"} {
		t.Run(source, func(t *testing.T) {
			d := newDesk(t)
			d.look(at(true, time.Now().Add(-time.Hour)))
			before := time.Now()
			d.hook(hookwire.Input{HookEventName: "SessionStart", Source: source}, false)
			d.look(func(u *state) {
				if u.Since.Before(before) || u.Since.After(time.Now()) || u.LostAt == nil {
					t.Fatalf("new process did not establish a boundary: %s", show(u))
				}
				if source == "resume" && (u.Value == nil || *u.Value) {
					t.Fatalf("resume did not confirm off: %s", show(u))
				}
				if source == "startup" && u.Value != nil {
					t.Fatalf("fresh startup invented a state before evidence: %s", show(u))
				}
			})
		})
	}
}

func TestUltracodeOwnStartHookKeepsConfirmedChoice(t *testing.T) {
	d := newDesk(t)
	started := time.Now().Add(-time.Second)
	d.Begin(sid, false, time.Minute, started)
	d.look(at(true, started.Add(time.Millisecond)))
	d.hook(hookwire.Input{HookEventName: "SessionStart", Source: "startup"}, false)
	d.look(func(u *state) {
		if u.Value == nil || !bool(*u.Value) || !u.Since.Equal(started) || u.LostAt != nil || u.awaitingHook {
			t.Fatalf("late own-start hook erased its command verdict: %s", show(u))
		}
	})
}

func TestUltracodeOwnStartupDoesNotSwallowExternalResume(t *testing.T) {
	d := newDesk(t)
	d.Begin(sid, false, time.Minute, time.Now().Add(-time.Second))
	d.look(at(true, time.Now()))
	d.hook(hookwire.Input{HookEventName: "SessionStart", Source: "resume"}, false)
	d.look(func(u *state) {
		if u.Value == nil || *u.Value || u.LostAt == nil {
			t.Fatalf("external resume skipped: %s", show(u))
		}
	})
}

// The list's reading of ultracode evidence, a dismissal, and a switch's verdict on a session the user started stay in
// memory: a record would make the session read as Persona's.
func TestUltracodeObservationsOfTheUsersSessionWriteNoRecord(t *testing.T) {
	d := newDesk(t)
	d.seen = Evidence{value: new(true), at: time.Now().Add(-time.Minute)}
	if s := d.row(); s.Ultracode == nil || !*s.Ultracode {
		t.Fatalf("row: %+v", s)
	}
	if _, err := d.Set(context.Background(), sid, nil, true); err != nil {
		t.Fatal(err)
	}
	d.onType = obeys
	if err := d.request(false); err != nil {
		t.Fatal(err)
	}
	if s := d.row(); s.Ultracode == nil || *s.Ultracode {
		t.Fatalf("after switching off: %+v", s)
	}
	if _, ours := recordtest.Get(d.records, sid); ours {
		t.Fatal("the user's session got a record of Persona's")
	}
	if got := d.puts(); len(got) != 0 {
		t.Fatalf("written to the hub: %+v", got)
	}
}

// A node restart: lists and hooks run while the state still loads. Nothing is written for a session not loaded yet,
// evidence from an old process is not taken while the stored boundary is unknown, and what was seen meanwhile of
// Persona's own session goes into its record once loaded, with the rest of the record as it was.
func TestUltracodeWaitsForTheStateToLoad(t *testing.T) {
	old := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)
	boundary := old.Add(time.Hour)
	stored := func(lost bool) recordtest.Row {
		rec := recordwire.Ultracode{Since: boundary, Value: new(recordwire.UltracodeSwitch(false)), At: boundary}
		if lost {
			rec.LostAt = &recordwire.UltracodeLoss{Time: boundary}
		}
		return recordtest.Row{Pane: "test-pane", Launcher: "work_claude", Cwd: "/work/project", Model: "opus",
			ModelFingerprint: "fp", StartedAt: old.Add(-time.Hour), Ultracode: &rec}
	}
	same := func(t *testing.T, got recordtest.Row) {
		t.Helper()
		want := stored(false)
		if got.Pane != want.Pane || got.Launcher != want.Launcher || got.Cwd != want.Cwd || got.Model != want.Model ||
			got.ModelFingerprint != want.ModelFingerprint || !got.StartedAt.Equal(want.StartedAt) {
			t.Fatalf("record changed: %+v, want %+v", got, want)
		}
	}
	loading := func(t *testing.T, evidence time.Time) *desk {
		d := newDesk(t)
		d.records.BeginLoad()
		if !evidence.IsZero() {
			d.seen = Evidence{value: new(true), at: evidence}
		}
		if s := d.row(); s.Ultracode != nil {
			t.Fatalf("shown before the boundary is known: %v", *s.Ultracode)
		}
		return d
	}
	load := func(d *desk, rows map[string]recordtest.Row) {
		recordtest.Load(d.records, rows)
		d.StateLoaded()
	}

	t.Run("old evidence before the load", func(t *testing.T) {
		d := loading(t, old)
		d.persist(sid)
		if got := d.puts(); len(got) != 0 {
			t.Fatalf("written before the state loaded: %+v", got)
		}
		load(d, map[string]recordtest.Row{sid: stored(false)})
		if s := d.row(); s.Ultracode == nil || *s.Ultracode {
			t.Fatalf("an old process's evidence counted: %v", s.Ultracode)
		}
		st, _ := recordtest.Get(d.records, sid)
		same(t, st)
		for _, put := range d.puts() {
			same(t, put)
		}
	})

	t.Run("a new process before the load", func(t *testing.T) {
		d := loading(t, time.Now().Add(-time.Minute))
		d.hook(hookwire.Input{HookEventName: "SessionStart", Source: "resume"}, false)
		d.row()
		if got := d.puts(); len(got) != 0 {
			t.Fatalf("written before the state loaded: %+v", got)
		}
		since := d.Since(sid)
		load(d, map[string]recordtest.Row{sid: stored(false)})
		got := d.puts()
		if len(got) != 1 || got[0].Ultracode == nil || !got[0].Ultracode.Since.Equal(since) || !since.After(boundary) {
			t.Fatalf("the new boundary was not written once loaded, once: %+v", got)
		}
		same(t, got[0])
		if s := d.row(); s.Ultracode == nil || *s.Ultracode {
			t.Fatalf("the evidence of the process before counted: %+v", s)
		}
	})

	t.Run("the load brings nothing", func(t *testing.T) { // failed, or without the session
		d := loading(t, time.Now().Add(-time.Minute))
		load(d, nil)
		if d.records.IsLoading() {
			t.Fatal("still loading after the load ended")
		}
		if s := d.row(); s.Ultracode == nil || !*s.Ultracode {
			t.Fatalf("ultracode not shown once the load gave up: %+v", s)
		}
		d.hook(hookwire.Input{HookEventName: "SessionStart", Source: "startup"}, false)
		if _, ours := recordtest.Get(d.records, sid); ours || len(d.puts()) != 0 {
			t.Fatalf("record made up: %+v", d.puts())
		}
	})

	t.Run("a dismissal waits for it", func(t *testing.T) {
		d := loading(t, time.Time{})
		dismissed := make(chan error, 1)
		go func() {
			_, err := d.Set(context.Background(), sid, nil, true)
			dismissed <- err
		}()
		select {
		case err := <-dismissed:
			t.Fatalf("answered before the stored notice was read in: %v", err)
		case <-time.After(200 * time.Millisecond):
		}
		load(d, map[string]recordtest.Row{sid: stored(true)})
		select {
		case err := <-dismissed:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the dismissal did not go on once loaded")
		}
		if s := d.row(); s.UltracodeLostAt != nil {
			t.Fatalf("the dismissed notice came back from the stored record: %+v", s)
		}
		got := d.puts()
		if len(got) == 0 {
			t.Fatal("the dismissal was not written")
		}
		last := got[len(got)-1]
		if last.Ultracode == nil || last.Ultracode.LostAt != nil || !last.Ultracode.LostDismissed || !last.Ultracode.Since.Equal(boundary) {
			t.Fatalf("written: %+v", last.Ultracode)
		}
		same(t, last)
	})

	// The first load failed and ended the loading on an empty state, so the session's state was read in with nothing
	// stored. A later try brings its record: what is written next is the stored observation, not the empty one.
	t.Run("the record comes on a later try", func(t *testing.T) {
		d := loading(t, time.Time{})
		load(d, nil)
		d.row() // read in against the empty state
		late := stored(true)
		late.Ultracode.LostDismissed = true
		recordtest.Load(d.records, map[string]recordtest.Row{sid: late})
		d.StateReloaded()
		d.persist(sid)
		got := d.puts()
		if len(got) == 0 {
			t.Fatal("nothing written")
		}
		last := got[len(got)-1].Ultracode
		if last == nil || !last.Since.Equal(boundary) || last.LostAt == nil || !last.LostAt.Equal(boundary) || !last.LostDismissed {
			t.Fatalf("written over the stored observation: %+v", last)
		}
	})
}

// An offline row nothing is known of is left alone before anything is looked up; one with a stored observation shows it.
func TestUltracodeOfflineRow(t *testing.T) {
	d := newDesk(t)
	d.assistant = true // asked, it would leave the stored row empty as well
	row := proto.Session{SessionID: sid, Agent: "claude", Status: proto.StatusOffline}
	d.Row(&row, d)
	if row.Ultracode != nil || row.UltracodePending || row.UltracodeNote != "" || d.book.Known(sid) {
		t.Fatalf("unexpected ultracode fields on empty offline row: %+v", row)
	}
	d.assistant = false
	recordtest.Set(d.records, sid, recordtest.Row{StartedAt: time.Now().UTC(), Ultracode: &recordwire.Ultracode{Since: time.Now().UTC(), Value: new(recordwire.UltracodeSwitch(true))}})
	d.Row(&row, d)
	if row.Ultracode == nil || !*row.Ultracode {
		t.Fatalf("stored offline ultracode state not restored: %+v", row)
	}
}

// Forgetting a session drops the queued switch and the process boundary with it, not the stored observation.
func TestUltracodeForget(t *testing.T) {
	d := newDesk(t)
	stored := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)
	recordtest.Set(d.records, sid, recordtest.Row{StartedAt: stored, Ultracode: &recordwire.Ultracode{Since: stored}})
	d.look(func(u *state) { u.Since, u.pending = stored.Add(time.Hour), new(true) })
	if !d.book.Known(sid) || !d.Since(sid).Equal(stored.Add(time.Hour)) {
		t.Fatal("the session's process is not known")
	}
	d.book.Forget(sid)
	if d.book.Known(sid) || !d.Since(sid).Equal(stored) {
		t.Fatalf("still known, or the stored boundary is gone: %v", d.Since(sid))
	}
	if s := d.row(); s.UltracodePending {
		t.Fatalf("the queued switch survived: %+v", s)
	}
}
