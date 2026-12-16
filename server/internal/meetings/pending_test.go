package meetings

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/meetingwire"
)

// While a revocation that could not be kept is pending, only it drops what it revokes, paced (loadBackoff): no sweep
// lets the revoked hold go itself or drops a notice of the revoked generation, so settings that cannot be written are
// tried once a retry, not once a sweep, and nobody is told. Once they can be written, the revocation drops both.
func TestAPendingRevocationAloneDropsWhatItRevokes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		notice bool
	}{
		{"a revoked hold", false},
		{"a revoked hold and a notice", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			host := &countingHost{fakeHost: r.host}
			svc := r.over(host)
			a := base.Add(time.Hour)
			b := a.Add(10 * time.Minute)
			r.setCalendar(occ("a", "", "Alpha", a, time.Hour, "111111111"), occ("b", "", "Beta", b, time.Hour, "222222222"))
			r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "a"})
			r.at(a.Add(-4 * time.Minute)) // Alpha handed over: the assistant is in it
			if tc.notice {
				tp := &tellRefused{fakeProvider: r.p}
				tp.refuse.Store(true)
				r.host.mu.Lock()
				r.host.providers = []meetingwire.Provider{tp}
				r.host.mu.Unlock()
				r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "b"})
				r.at(b.Add(-4 * time.Minute)) // Beta is skipped behind Alpha: the owner is to be told, which fails now
				tp.refuse.Store(false)
				if n := len(svc.kept().outbox); n != 1 {
					t.Fatalf("%d notices kept, want the one that could not be told", n)
				}
			}
			if svc.kept().holder == nil {
				t.Fatal("no hold to revoke")
			}

			r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingOff })
			r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingReady }) // on again: what was made before is revoked
			host.set(func(h *countingHost) { h.failAll = true })
			t0 := b.Add(-3 * time.Minute)
			r.clock.set(t0)
			if err := svc.revoke(context.Background(), "fake"); err == nil {
				t.Fatal("the revocation was kept with the settings unwritable")
			}
			writes := host.count()
			for step := 5 * time.Second; step <= 90*time.Second; step += 5 * time.Second {
				r.at(t0.Add(step))
			}
			if n := host.count() - writes; n != 3 {
				t.Fatalf("%d writes over 90s of sweeps with the revocation pending, want 3 (one each 30s retry)", n)
			}
			if h := svc.kept().holder; h == nil {
				t.Fatal("the revoked hold was let go while its revocation could not be kept")
			}

			host.set(func(h *countingHost) { h.failAll = false })
			r.at(t0.Add(120 * time.Second))
			st := svc.kept()
			if st.holder != nil || len(st.outbox) != 0 || len(st.bookings) != 0 {
				t.Fatalf("after the revocation was kept: hold %+v, %d notices, %d bookings", st.holder, len(st.outbox), len(st.bookings))
			}
			if told := r.p.notices(); len(told) != 0 {
				t.Fatalf("the owner was told %q", told)
			}
		})
	}
}

// tellRefused is the fake provider whose word to the owner fails while refuse is set.
type tellRefused struct {
	*fakeProvider
	refuse atomic.Bool
}

func (p *tellRefused) TellOwner(ctx context.Context, account, text, key string) error {
	if p.refuse.Load() {
		return errors.New("the owner cannot be told now")
	}
	return p.fakeProvider.TellOwner(ctx, account, text, key)
}

// A join now that finds the assistant held by a revoked hold whose revocation is pending (it could not be written) leaves
// that hold to the revocation: it is told the assistant is busy and writes nothing, rather than letting the hold go
// itself on every call, around the revocation's backoff.
func TestAJoinNowLeavesAPendingRevocationsHoldToIt(t *testing.T) {
	r := newRig(t)
	other := newFakeProvider()
	other.id = "other"
	r.host.mu.Lock()
	r.host.providers = []meetingwire.Provider{r.p, other}
	r.host.mu.Unlock()

	host := &countingHost{fakeHost: r.host}
	svc := r.over(host)

	start := base.Add(time.Hour)
	r.setCalendar(occ("ev-a", "", "Alpha", start, time.Hour, "111111111"))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "ev-a"})
	r.at(start.Add(-4 * time.Minute)) // Alpha is handed over: it holds the assistant
	if svc.kept().holder == nil {
		t.Fatal("Alpha does not hold the assistant")
	}

	// Joining at the fake provider is switched off and on again (another generation), and the revocation cannot be
	// written: it stays pending.
	r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingOff })
	r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingReady })
	host.set(func(h *countingHost) { h.failAll = true })
	t0 := start.Add(-3 * time.Minute)
	r.clock.set(t0)
	if err := svc.revoke(t.Context(), "fake"); err == nil {
		t.Fatal("the revocation was written")
	}
	writesAfterRevoke := host.count()

	// Five joins now at the other provider, within the revocation's backoff.
	for i := range 5 {
		r.clock.set(t0.Add(time.Duration(i+1) * time.Second))
		j, err := svc.Join(t.Context(), meetingwire.MeetingJoinRequest{Provider: "other", Input: "999999999"})
		if err != nil || j.State != meetingwire.MeetingJoinStateFailed || j.Reason != "busy" {
			t.Fatalf("a join now while the revoked hold waits for its revocation = %+v, %v; want busy", j, err)
		}
	}
	if len(other.joined()) != 0 {
		t.Fatalf("the other provider was asked to join %d times", len(other.joined()))
	}
	extraWrites := host.count() - writesAfterRevoke
	if extraWrites > 0 {
		t.Fatalf("joins now wrote %d times while the revocation was pending, want none", extraWrites)
	}
}
