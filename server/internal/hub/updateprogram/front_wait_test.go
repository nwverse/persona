package updateprogram

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/i18n"
)

type frontLog struct {
	*FrontWait
	lines []string
}

func newFrontLog() *frontLog {
	l := &frontLog{}
	l.FrontWait = NewFrontWait(func(id string) string { return "<" + id + ">" }, func(f string, a ...any) { l.lines = append(l.lines, fmt.Sprintf(f, a...)) })
	return l
}

// try is one refused try of the wait, for machine's reason: the check answers it, the edge gives back its text.
func (l *frontLog) try(machine, reason string) {
	err := l.Watch(func() error { return IdleRefusal(machine, reason) })()
	l.refused(fmt.Errorf("%w: %s", hubedge.ErrBusy, err))
}

func TestFrontWaitSaysWhatItWaitsForWithoutFlooding(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newFrontLog()
		for range 3 * 120 { // three hours, a try every 30 seconds
			l.try("studio", "native_idle_proof_missing")
			<-time.After(30 * time.Second)
		}
		if len(l.lines) != 3 || !strings.Contains(l.lines[0], "computer <studio> cannot confirm being idle (native_idle_proof_missing)") {
			t.Fatalf("three hours for one reason: %q", l.lines)
		}
		l.try("laptop", "device_offline")
		if len(l.lines) != 4 || !strings.Contains(l.lines[3], "<laptop>") {
			t.Fatalf("another computer: %q", l.lines[3:])
		}
		l.lines = nil
		for i := range 120 { // an hour of two reasons taking turns
			l.try([]string{"studio", "laptop"}[i%2], "device_offline")
			<-time.After(30 * time.Second)
		}
		if len(l.lines) > 3 {
			t.Fatalf("two taking turns: %d lines", len(l.lines))
		}
		l.lines = nil
		l.over(nil)
		if len(l.lines) != 1 || !strings.Contains(l.lines[0], "after 4h0m0s") || l.View() != nil {
			t.Fatalf("the end: %q, %+v", l.lines, l.View())
		}
		l.over(nil) // a front process that was replaced at once
		l.try("studio", "device_offline")
		l.over(errors.New("the edge is gone")) // the updater logs that one
		if len(l.lines) != 2 {
			t.Fatalf("a wait that never was, and one that failed: %q", l.lines)
		}
	})
}

// Whatever comes in whatever order, a reason is logged when it was not for an hour, and not before.
func TestFrontWaitLogsEachReasonAtMostHourly(t *testing.T) {
	rapid.Check(t, func(r *rapid.T) {
		type step struct{ machine, reason string }
		steps := rapid.SliceOfN(rapid.Custom(func(r *rapid.T) step {
			return step{rapid.SampledFrom([]string{"", "a", "b"}).Draw(r, "machine"), rapid.SampledFrom([]string{"device_offline", "conversation_turn"}).Draw(r, "reason")}
		}), 1, 400).Draw(r, "steps")
		var bad string
		synctest.Test(t, func(t *testing.T) {
			l, last := newFrontLog(), map[step]time.Time{}
			for i, s := range steps {
				before := len(l.lines)
				l.try(s.machine, s.reason)
				at, known := last[s]
				if want := !known || time.Since(at) >= time.Hour; (len(l.lines) > before) != want {
					bad = fmt.Sprintf("step %d %v: logged %t, want %t", i, s, !want, want)
					return
				} else if want {
					last[s] = time.Now()
				}
				if v := l.View(); v == nil || v.MachineID != s.machine || v.Reason != s.reason || (s.machine != "") != (v.Machine == "<"+s.machine+">") {
					bad = fmt.Sprintf("step %d %v: the view says %+v", i, s, v)
					return
				}
				<-time.After(30 * time.Second)
			}
		})
		if bad != "" {
			r.Fatal(bad)
		}
	})
}

// A refusal the checks did not give is the edge's own, and an earlier check's is not taken for it.
func TestFrontWaitTakesTheEdgesOwnWords(t *testing.T) {
	l := newFrontLog()
	l.try("studio", "device_offline")
	l.refused(fmt.Errorf("%w: slot a did not answer idle check within 5s", hubedge.ErrBusy))
	if v := l.View(); v.MachineID != "" || v.Machine != "" || v.Reason != "slot a did not answer idle check within 5s" {
		t.Fatalf("the view says %+v", v)
	}
	if last := l.lines[len(l.lines)-1]; !strings.Contains(last, "the computers cannot confirm being idle (slot a did not answer") {
		t.Fatalf("the log says %q", last)
	}
}

func TestWaitForRefreshNotesItsRefusals(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, tries := newFrontLog(), 0
		err := WaitForRefresh(t.Context(), 30*time.Second, false, nil, func() (Confirmation, func(), bool) { return Confirmation{}, func() {}, true },
			func(Confirmation, bool) (bool, error) {
				if tries++; tries > 5 {
					return true, nil
				}
				check := l.Watch(func() error { return IdleRefusal("studio", "device_offline") })()
				return true, fmt.Errorf("%w: %s", hubedge.ErrBusy, check)
			}, l.FrontWait)
		if err != nil || len(l.lines) != 2 || !strings.Contains(l.lines[1], "after 2m30s") {
			t.Fatalf("%v, log %q", err, l.lines)
		}
	})
}

func TestDoctorSaysWhatTheFrontProcessWaitsFor(t *testing.T) {
	since := time.Date(2026, 12, 26, 9, 30, 0, 0, time.Local)
	wait := func(rest string) string {
		return `{"version":"v1","front_process_wait":{"since":"` + since.Format(time.RFC3339) + `",` + rest + `}}`
	}
	for name, tc := range map[string]struct {
		status int
		body   string
		want   []string
	}{
		"a computer": {200, wait(`"machine_id":"m1","machine":"Studio","reason":"native_idle_rpc_failed"`),
			[]string{"Front process", "2026-12-26 09:30", "Studio", "Not responding to the idle check"}},
		"no name":              {200, wait(`"machine_id":"m1","reason":"device_offline"`), []string{"m1", "Offline or reconnecting"}},
		"work":                 {200, wait(`"machine_id":"m1","machine":"Studio","reason":"conversation_turn"`), []string{"Work in progress"}},
		"no computer":          {200, wait(`"reason":"slot a did not answer"`), []string{"the computers", "Idle state could not be confirmed"}},
		"nothing waits":        {200, `{"version":"v1"}`, nil},
		"an older hub":         {404, `{"error":"x"}`, nil},
		"no JSON":              {200, `<html>`, nil},
		"the hub is not there": {0, ``, nil},
	} {
		var got []string
		get := func(_ context.Context, path string) (*http.Response, error) {
			if tc.status == 0 {
				return nil, errors.New("connection refused")
			}
			if path != "/api/v1/hub/update" {
				t.Errorf("%s: asked %s", name, path)
			}
			return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		}
		ReportDoctorFrontWait(t.Context(), get, i18n.En, func(item, detail string) { got = append(got, item+": "+detail) })
		if (len(got) == 1) != (tc.want != nil) || slices.ContainsFunc(tc.want, func(w string) bool { return !strings.Contains(got[0], w) }) {
			t.Errorf("%s: the doctor says %q, want %q", name, got, tc.want)
		}
	}
}
