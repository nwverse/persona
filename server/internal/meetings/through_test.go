package meetings

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/meetingwire"
)

// A provider's own route's join (JoinThrough: Feishu's, kept for the apps that know only it) holds the assistant as a
// join now does: asked through the gate with the provider's account and generation and the join id it must take, its
// answer kept; busy, nothing asked, while another meeting holds the assistant, either way round; let go once the
// provider holds nothing for it; never asked while the provider is not in the build, off, or its revocation pending.
func TestJoinThroughHoldsTheAssistantForAProvidersOwnJoin(t *testing.T) {
	r := newRig(t)
	other := newFakeProvider()
	other.id = "other"
	r.host.mu.Lock()
	r.host.providers = []meetingwire.Provider{r.p, other}
	r.host.mu.Unlock()
	ctx := context.Background()

	var mu sync.Mutex
	var asked []meetingwire.JoinOrder
	ask := func(_ context.Context, order meetingwire.JoinOrder) (meetingwire.MeetingJoin, error) {
		mu.Lock()
		asked = append(asked, order)
		mu.Unlock()
		r.p.set(func(p *fakeProvider) { p.holds[order.JoinID] = meetingwire.HoldWaiting })
		return meetingwire.MeetingJoin{Provider: "fake", JoinID: order.JoinID, State: meetingwire.MeetingJoinStateWaiting,
			GiveUpAt: base.Add(2 * time.Hour)}, nil
	}
	times := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(asked)
	}

	busy, err := r.svc.JoinThrough(ctx, "fake", meetingwire.JoinOrder{Meeting: "111111111", Event: "ev-1"}, ask)
	if err != nil || busy || times() != 1 {
		t.Fatalf("JoinThrough = busy %v, %v (asked %d times)", busy, err, times())
	}
	order := asked[0]
	if order.Account != "acct-1" || order.Gen != r.p.Binding().Gen || order.JoinID == "" || order.Meeting != "111111111" {
		t.Fatalf("asked %+v", order)
	}
	h := r.svc.kept().holder
	if h == nil || h.Join != order.JoinID || h.State != holdWaiting || h.Inst.Event != "ev-1" {
		t.Fatalf("the hold after the answer: %+v", h)
	}

	// Its wait holds the assistant: a join now elsewhere, and another of its own, are told it is busy.
	if j, err := r.svc.Join(ctx, meetingwire.MeetingJoinRequest{Provider: "other", Input: "222222222"}); err != nil ||
		j.State != meetingwire.MeetingJoinStateFailed || j.Reason != "busy" || len(other.joined()) != 0 {
		t.Fatalf("a join now while the provider's own join waits: %+v %v", j, err)
	}
	if busy, err := r.svc.JoinThrough(ctx, "fake", meetingwire.JoinOrder{Meeting: "333333333"}, ask); err != nil || !busy || times() != 1 {
		t.Fatalf("a second one while the first waits = busy %v, %v (asked %d times)", busy, err, times())
	}

	// The provider let the wait go: the next one is asked.
	r.p.set(func(p *fakeProvider) { p.holds[order.JoinID] = meetingwire.HoldNone })
	if busy, err := r.svc.JoinThrough(ctx, "fake", meetingwire.JoinOrder{Meeting: "333333333"}, ask); err != nil || busy || times() != 2 {
		t.Fatalf("once the first let go = busy %v, %v (asked %d times)", busy, err, times())
	}

	// The other way round: in a meeting elsewhere, the provider's own join is busy.
	r.p.set(func(p *fakeProvider) { p.holds[asked[1].JoinID] = meetingwire.HoldNone })
	if j, err := r.svc.Join(ctx, meetingwire.MeetingJoinRequest{Provider: "other", Input: "222222222"}); err != nil ||
		j.State != meetingwire.MeetingJoinStateJoined {
		t.Fatalf("a join now once free: %+v %v", j, err)
	}
	if busy, err := r.svc.JoinThrough(ctx, "fake", meetingwire.JoinOrder{Meeting: "444444444"}, ask); err != nil || !busy || times() != 2 {
		t.Fatalf("while in a meeting elsewhere = busy %v, %v (asked %d times)", busy, err, times())
	}

	// Never asked: a provider not in the build, or one whose revocation is pending.
	if _, err := r.svc.JoinThrough(ctx, "nope", meetingwire.JoinOrder{Meeting: "444444444"}, ask); !errors.Is(err, meetingwire.ErrNotFound) {
		t.Fatalf("a provider not in the build: %v", err)
	}
	r.svc.mu.Lock()
	r.svc.pending["fake"] = &revoking{retry: base.Add(time.Hour)}
	r.svc.mu.Unlock()
	other.set(func(p *fakeProvider) {
		for id := range p.holds {
			p.holds[id] = meetingwire.HoldNone
		}
	})
	if _, err := r.svc.JoinThrough(ctx, "fake", meetingwire.JoinOrder{Meeting: "444444444"}, ask); !errors.Is(err, meetingwire.ErrNotReady) || times() != 2 {
		t.Fatalf("with its revocation pending: %v (asked %d times)", err, times())
	}
}

// The ask's own error is the answer, and the hold it took goes once the provider says it holds nothing.
func TestJoinThroughLetsTheHoldGoAfterAFailedAsk(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	bad := errors.New("the number is not one")
	_, err := r.svc.JoinThrough(ctx, "fake", meetingwire.JoinOrder{Meeting: "111111111"},
		func(context.Context, meetingwire.JoinOrder) (meetingwire.MeetingJoin, error) {
			return meetingwire.MeetingJoin{}, bad
		})
	if !errors.Is(err, bad) {
		t.Fatalf("JoinThrough = %v, want the ask's error", err)
	}
	r.at(base)
	if h := r.svc.kept().holder; h != nil {
		t.Fatalf("the hold after a failed ask and a sweep: %+v", h)
	}
	if j, err := r.svc.Join(ctx, meetingwire.MeetingJoinRequest{Provider: "fake", Input: "222222222"}); err != nil ||
		j.State != meetingwire.MeetingJoinStateJoined {
		t.Fatalf("a join now after it: %+v %v", j, err)
	}
}
