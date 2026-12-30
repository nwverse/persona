package meeting

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

// outage restarts while the bot cannot be resumed, so recovery closes its row.
func (p *probe) outage(disabled bool) {
	p.t.Helper()
	p.boot()
	b := p.bot
	b.Enabled = !disabled
	p.check(p.m.RecoverActiveMeetings(p.m.currentShutdownContext(), []store.BotConfig{b},
		func(store.BotConfig) *feishu.Client { return nil }), 0)
	if disabled {
		p.reason("recover_stale:bot_unavailable")
	} else {
		p.reason("recover_stale:credentials_unavailable")
	}
}

// breakState makes every state write fail until the returned func runs.
func (p *probe) breakState() (restore func()) {
	p.t.Helper()
	state := filepath.Join(p.dir, "state.json")
	saved := state + ".saved"
	if err := os.Rename(state, saved); err != nil {
		p.t.Fatal(err)
	}
	if err := os.Mkdir(state, 0700); err != nil {
		p.t.Fatal(err)
	}
	return func() {
		p.t.Helper()
		if err := os.Remove(state); err != nil {
			p.t.Fatal(err)
		}
		if err := os.Rename(saved, state); err != nil {
			p.t.Fatal(err)
		}
	}
}

// answerJoins replaces the first n join responses without reaching the server.
func (p *probe) answerJoins(n int32, status int, body string) {
	var calls atomic.Int32
	p.c.WithHTTP(&http.Client{Transport: joinTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/join") && calls.Add(1) <= n {
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		return http.DefaultTransport.RoundTrip(r)
	})})
}

// Every restart during an outage used to strand a live meeting: history was
// closed, but the ledger still said active. Repeated outages must all recover.
func TestCalendarOutageRestartRejoins(t *testing.T) {
	for _, disabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("disabled=%v", disabled), func(t *testing.T) {
			p := setupProbe(t)
			p.check(p.scan(), 1)
			for i := 2; i <= 4; i++ {
				p.outage(disabled)
				p.boot()
				p.check(p.recover(), 0)
				p.check(p.scan(), 1)
				p.check(p.scan(), 0)
				p.check(int(p.count.Load()), i)
			}
			// The rejoined session resumes normally and a leave still sticks.
			p.boot()
			p.check(p.recover(), 1)
			p.check(p.scan(), 0)
			if err := p.m.Leave(context.Background(), p.bot.ID, no); err != nil {
				t.Fatal(err)
			}
			p.idle()
			p.boot()
			p.check(p.recover(), 0)
			p.check(p.scan(), 0)
			p.check(int(p.count.Load()), 4)
		})
	}
}

// The saved row proves the join succeeded even if the process died before the
// ledger outcome was written.
func TestCalendarOutageAfterUnrecordedJoinRejoins(t *testing.T) {
	p := setupProbe(t)
	p.check(p.scan(), 1)
	rec, ok := p.m.store.GetAutoJoinRecord(autoJoinKey("a", p.event, no, p.at))
	if !ok {
		t.Fatal("ledger entry missing")
	}
	rec.LastStatus, rec.Attempts = "pending", 2
	if err := p.m.store.UpsertAutoJoinRecord(rec); err != nil {
		t.Fatal(err)
	}
	p.outage(false)
	p.boot()
	p.check(p.scan(), 1)
}

// Rejoining after an outage gets the normal budget for unknown outcomes, and
// the old closed row must not keep renewing it.
func TestCalendarOutageRejoinStaysBounded(t *testing.T) {
	p := setupProbe(t)
	p.check(p.scan(), 1)
	p.outage(false)
	p.unknown.Store(true)
	for range 5 {
		p.boot()
		p.check(p.recover(), 0)
		p.check(p.scan(), 0)
	}
	p.check(int(p.count.Load()), 3)
}

func TestCalendarOutageParallelScansJoinOnce(t *testing.T) {
	p := setupProbe(t)
	p.check(p.scan(), 1)
	p.outage(false)
	p.boot()
	entered, release := make(chan struct{}, 8), make(chan struct{})
	p.c.WithHTTP(&http.Client{Transport: joinTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/join") {
			entered <- struct{}{}
			<-release
		}
		return http.DefaultTransport.RoundTrip(r)
	})})
	done := make(chan int, 1)
	go func() { done <- p.scan() }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("join not reached")
	}
	p.check(p.scan(), 0)
	close(release)
	p.check(<-done, 1)
	p.check(p.scan(), 0)
	p.check(int(p.count.Load()), 2)
	p.check(len(p.m.ActiveMeetings("a")), 1)
}

// Before end confirmation existed, one push closed the row on its own.
func TestCalendarLegacyPushEndAllowsOneRejoin(t *testing.T) {
	for _, why := range []string{"event:vc.bot.meeting_ended_v1", "event:vc.bot.meeting_activity_v1:ended"} {
		t.Run(why, func(t *testing.T) {
			p := setupProbe(t)
			p.old("old", "", why)
			p.boot()
			p.check(p.recover(), 0)
			p.check(p.scan(), 1)
			// Once polling confirms the end, it is final.
			p.push()
			p.boot()
			p.check(p.recover(), 0)
			p.check(p.scan(), 0)
			p.check(int(p.count.Load()), 1)
		})
		t.Run(why+"/unknown", func(t *testing.T) {
			p := setupProbe(t)
			p.old("old", "", why)
			p.unknown.Store(true)
			for range 4 {
				p.boot()
				p.check(p.scan(), 0)
			}
			p.check(int(p.count.Load()), 1)
		})
	}
}

// Feishu refused the join but the refund could not be saved. On disk this looks
// like a crash mid-request, so it gets the same single retry.
func TestCalendarRefundWriteFailureStillRetries(t *testing.T) {
	for _, restart := range []bool{true, false} {
		t.Run(fmt.Sprintf("restart=%v", restart), func(t *testing.T) {
			p := setupProbe(t)
			p.gate, p.resume = make(chan struct{}), make(chan struct{})
			p.refuse.Store(true)
			done := make(chan int, 1)
			go func() { done <- p.scan() }()
			select {
			case <-p.gate:
			case <-time.After(3 * time.Second):
				close(p.resume)
				t.Fatal("join not reached")
			}
			restore := p.breakState()
			close(p.resume)
			p.check(<-done, 0)
			restore()
			p.refuse.Store(false)
			if restart {
				p.boot()
				p.check(p.recover(), 0)
			}
			p.check(p.scan(), 1)
			p.check(p.scan(), 0)
			p.check(int(p.count.Load()), 2)
		})
	}
}

func TestCalendarPlainRefusalKeepsBudget(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
	}{{429, "Too Many Requests"}, {429, `{"message":"slow down"}`}, {429, ""}, {403, "<html>denied</html>"}} {
		t.Run(fmt.Sprintf("%d %s", tc.status, tc.body), func(t *testing.T) {
			p := setupProbe(t)
			p.answerJoins(5, tc.status, tc.body)
			for range 5 {
				p.check(p.scan(), 0)
			}
			p.boot()
			p.check(p.recover(), 0)
			p.check(p.scan(), 1)
			p.check(int(p.count.Load()), 1)
		})
	}
}

// Legacy rows have no calendar ID. A row that closed before this occurrence
// began belongs to the previous one, except when it joined in the lead time.
func TestCalendarLegacyRowOnlyBlocksItsOwnOccurrence(t *testing.T) {
	for _, tc := range []struct {
		name          string
		joined, ended time.Duration
		want          int
	}{
		{"previous", -20 * time.Minute, -19 * time.Minute, 1},
		{"previous_ends_at_handover", -29 * time.Minute, -time.Second, 1},
		{"joined_early_left_during", -10 * time.Minute, time.Minute, 0},
		{"lead_time", -2 * time.Minute, -time.Minute, 0},
		{"same", time.Minute, 2 * time.Minute, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := setupProbe(t)
			p.save(store.MeetingRecord{ID: "old", BotID: "a", MeetingID: "9876543210", MeetingNo: no,
				JoinedAt: p.at.Add(tc.joined), EndedAt: p.at.Add(tc.ended), Status: "ended", EndReason: "manual_leave"})
			p.boot()
			p.m.now = func() time.Time { return p.at.Add(3 * time.Minute) }
			p.check(p.scan(), tc.want)
		})
	}
}

// Between the join response and the ledger write no session or reservation may
// exist yet. A concurrent scan must not mistake that for a crashed request.
func TestCalendarUnrecordedOutcomeBlocksConcurrentReserve(t *testing.T) {
	p := setupProbe(t)
	occ := calendarOccurrence{botID: "a", eventID: p.event, meetingNo: no, startAt: p.at}
	reserve := func(want string) {
		t.Helper()
		if why, err := p.m.reserveAutoJoin(occ); err != nil || why != want {
			t.Fatalf("why=%q want=%q err=%v", why, want, err)
		}
	}
	reserve("")
	reserve("in_meeting")
	if err := p.m.rollbackJoinAttempt(occ); err != nil {
		t.Fatal(err)
	}
	p.m.releaseAutoJoin(occ)
	reserve("")
}

// A manual session has no ledger entry, so its history row must show that
// polling confirmed an end first announced by a push.
func TestCalendarManualJoinConfirmedPushEndStaysEnded(t *testing.T) {
	for _, tc := range []struct {
		name    string
		recover bool
		end     func(*probe)
		reason  string
	}{
		{"meeting_ended", false, func(p *probe) { p.m.OnMeetingEnded("9876543210") }, "event:vc.bot.meeting_ended_v1"},
		{"meeting_ended_after_recovery", true, func(p *probe) { p.m.OnMeetingEnded("9876543210") }, "event:vc.bot.meeting_ended_v1"},
		{"activity_ended", false, func(p *probe) {
			p.m.OnMeetingActivity("a", "", "", feishu.MeetingActivityEvent{MeetingID: "9876543210", IsEnded: true})
		}, "event:vc.bot.meeting_activity_v1:ended"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := setupProbe(t)
			if _, err := p.m.JoinByNumber(context.Background(), p.bot, p.c, no, "", "manual"); err != nil {
				t.Fatal(err)
			}
			if tc.recover {
				p.boot()
				p.check(p.recover(), 1)
			}
			p.ended.Store(true)
			tc.end(p)
			p.idle()
			p.reason(tc.reason)
			if p.polls.Load() < 2 {
				t.Fatalf("end was not confirmed by polling: polls=%d", p.polls.Load())
			}
			p.ended.Store(false)
			for range 3 {
				p.boot()
				p.check(p.recover(), 0)
				p.check(p.scan(), 0)
			}
			p.check(int(p.count.Load()), 1)
			// The next occurrence with the same number is still joined.
			p.at = p.at.Add(7 * 24 * time.Hour)
			p.check(p.scan(), 1)
		})
	}
}

type brokenBody struct{ io.Reader }

func (brokenBody) Close() error { return nil }

// The refusal is known from the status line even if the body never completes.
// Without a refusing status, a broken body still leaves the outcome unknown.
func TestCalendarRefusalWithBrokenBody(t *testing.T) {
	for _, tc := range []struct {
		status  int
		partial string
		refused bool
	}{{429, "", true}, {429, `{"code":`, true}, {403, "<html>", true}, {200, `{"code":`, false}, {503, "", false}} {
		t.Run(fmt.Sprintf("%d %s", tc.status, tc.partial), func(t *testing.T) {
			p := setupProbe(t)
			var calls atomic.Int32
			p.c.WithHTTP(&http.Client{Transport: joinTransport(func(r *http.Request) (*http.Response, error) {
				if !strings.HasSuffix(r.URL.Path, "/join") || calls.Add(1) > 4 {
					return http.DefaultTransport.RoundTrip(r)
				}
				body := io.MultiReader(strings.NewReader(tc.partial), iotest.ErrReader(io.ErrUnexpectedEOF))
				return &http.Response{StatusCode: tc.status, Body: brokenBody{body}}, nil
			})})
			for range 4 {
				p.check(p.scan(), 0)
			}
			p.boot()
			if tc.refused {
				p.check(int(calls.Load()), 4)
				p.check(p.scan(), 1)
			} else {
				p.check(int(calls.Load()), 2)
				p.check(p.scan(), 0)
			}
		})
	}
}
