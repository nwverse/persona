package ultracode

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
)

func historyLine(t *testing.T, at time.Time, on, sidechain bool) string {
	t.Helper()
	kind := "ultra_effort_exit"
	if on {
		kind = "ultra_effort_enter"
	}
	raw, err := json.Marshal(map[string]any{"type": "attachment", "timestamp": at, "isSidechain": sidechain,
		"attachment": map[string]any{"type": kind, "reminderType": "sparse"}})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw) + "\n"
}

func TestReadUltracodeHistoryUsesOnlyPreviousProcess(t *testing.T) {
	since := time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC)
	boundary := since.Add(time.Hour)
	before := historyLine(t, since.Add(-time.Minute), true, false)
	on := historyLine(t, since.Add(time.Minute), true, false)
	off := historyLine(t, since.Add(2*time.Minute), false, false)
	for _, tt := range []struct {
		name, body string
		want       *bool
	}{
		{"before previous process", before, nil},
		{"sparse before a large tail", on + strings.Repeat("{\"type\":\"noise\"}\n", 100000), new(true)},
		{"off is latest", on + off, new(false)},
		{"timestamp order", off + on, new(false)},
		{"sidechain ignored", on + historyLine(t, since.Add(3*time.Minute), false, true), new(true)},
		{"new process ignored", on + historyLine(t, boundary, false, false), new(true)},
		{"partial last line", on + strings.TrimSuffix(off, "\n"), new(true)},
		{"long line skipped", strings.Repeat("x", 400000) + on, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, _ := readHistory(strings.NewReader(tt.body), since, boundary)
			if (got == nil) != (tt.want == nil) || got != nil && *got != *tt.want {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}

// A resume before the cold background scan finishes still notices that the old process had ultracode on.
func TestUltracodeResumeRecoversLostFromLargeColdHistory(t *testing.T) {
	d := newDesk(t)
	since := time.Now().Add(-time.Hour).UTC()
	boundary := since.Add(30 * time.Minute)
	d.write(t, historyLine(t, since.Add(time.Minute), true, false)+strings.Repeat("{\"type\":\"noise\"}\n", 100000))
	recordtest.Put(d.records, sid, recordtest.Row{Launcher: "claude", Ultracode: &recordwire.Ultracode{Since: since}})
	d.seen = NewEvidence(d.path, nil, time.Time{}, "", time.Time{}, "", true) // the scan in the background has not finished
	d.slot <- struct{}{}
	d.Begin(sid, true, 0, boundary)
	d.look(func(u *state) {
		if u.Value == nil || *u.Value || u.LostAt != nil {
			t.Error("resume did not reset the unknown switch before reading history")
		}
	})
	<-d.slot
	until(t, "the recovered resume notice", func() bool {
		st, _ := recordtest.Get(d.records, sid)
		return st.Ultracode != nil && st.Ultracode.LostAt != nil
	})
	st, _ := recordtest.Get(d.records, sid)
	if st.Ultracode.Value == nil || bool(*st.Ultracode.Value) || !st.Ultracode.LostAt.Equal(boundary) {
		t.Fatalf("recovery changed the resumed switch or notice time: %+v", st.Ultracode)
	}
}

func TestDelayedUltracodeHistoryDoesNotReviveDismissedNotice(t *testing.T) {
	for _, action := range []string{"unchanged", "dismissed", "reopened", "next process", "newer screen off", "appended off"} {
		t.Run(action, func(t *testing.T) {
			d := newDesk(t)
			since := time.Now().Add(-time.Hour).UTC()
			boundary := since.Add(30 * time.Minute)
			d.write(t, historyLine(t, since.Add(time.Minute), true, false))
			d.look(func(u *state) {
				u.Ultracode = recordwire.Ultracode{Since: boundary, At: boundary, Value: new(recordwire.UltracodeSwitch(false))}
			})
			previousAt := since
			if action == "newer screen off" {
				previousAt = since.Add(2 * time.Minute)
			}
			d.slot <- struct{}{}
			done := d.recoverLost(sid, d.path, since, previousAt, boundary)
			d.look(func(u *state) {
				switch action {
				case "dismissed":
					u.LostDismissed = true
				case "reopened":
					u.observe(Evidence{value: new(true), at: boundary.Add(time.Minute)})
					// Closing it again must not make the earlier resume notice reappear.
					u.observe(Evidence{value: new(false), at: boundary.Add(2 * time.Minute)})
				case "next process":
					u.Since = boundary.Add(time.Minute)
				}
			})
			if action == "appended off" {
				d.write(t, historyLine(t, boundary.Add(-time.Minute), false, false))
			}
			<-d.slot
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("history recovery did not finish")
			}
			d.look(func(u *state) {
				if lost := u.LostAt != nil; lost != (action == "unchanged" || action == "appended off") {
					t.Errorf("lost=%v after %s", lost, action)
				}
			})
		})
	}
}

// write appends to the session's transcript.
func (d *desk) write(t *testing.T, lines string) {
	t.Helper()
	f, err := os.OpenFile(d.path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(lines)
	if closed := f.Close(); err != nil || closed != nil {
		t.Fatal(err, closed)
	}
}
