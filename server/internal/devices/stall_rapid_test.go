package devices

import (
	"context"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

// stallModel drives callStall through random interleavings of reads sent and finished in any order, replies on the
// connection, answered non-read calls, connection changes and the clock, and checks it against a reference model of
// the protocol the gate promises (stall.go):
//
//   - the stall opens only from no stall (after stallMissLimit quiet misses in a row) or when the outstanding trial
//     misses; a read that was already out when it opened never re-arms it, so it is never stretched by a batch;
//   - while it holds, reads are refused, and once it ran out exactly one trial goes out at a time (the model
//     refuses every admission while its trial is out, and admit must agree);
//   - every stall length is stallBackoff doubled, at most stallBackoffMax;
//   - any answer, any reply received after it opened, and a new connection let the next read go out.
type stallModel struct {
	s       callStall
	peers   []*rpc.Peer
	cur     int               // index of the connection reads go out on
	now     time.Time         // the clock
	reply   map[int]time.Time // each connection's last received reply (PingActivity)
	out     []stallRead       // reads sent and not finished yet
	m       stallRef          // the reference model
	lengths map[time.Duration]bool
}

type stallRead struct {
	peer  int
	start time.Time
	trial uint64
}

// stallRef is the reference state: whether the connection stall is open, since when, until when, the next length,
// the misses counted toward opening it, and whether its trial is out.
type stallRef struct {
	peer     int
	open     bool
	openedAt time.Time
	until    time.Time
	next     time.Duration
	misses   int
	trialOut bool
	trialID  uint64
}

func (sm *stallModel) activity(peer int) time.Time { return sm.reply[peer] }

func (sm *stallModel) send(t *rapid.T) {
	act := sm.activity(sm.cur)
	// reference admission
	r := &sm.m
	if r.peer != sm.cur { // admit moves on to the connection reads go out on; the next backoff is kept
		*r = stallRef{peer: sm.cur, next: r.next}
	}
	want, wantTrial := true, false
	if r.open {
		switch {
		case act.After(r.openedAt):
			*r = stallRef{peer: sm.cur}
		case sm.now.Before(r.until) || r.trialOut:
			want = false
		default:
			wantTrial = true
		}
	}
	ok, trial := sm.s.admit(sm.peers[sm.cur], act, sm.now)
	if ok != want || (trial != 0) != wantTrial {
		t.Fatalf("admit at %s = (%v, trial %d), model wants (%v, trial %v); model %+v", sm.now.Format("15:04:05.000"), ok, trial, want, wantTrial, *r)
	}
	if !ok {
		return
	}
	if trial != 0 {
		r.trialOut, r.trialID = true, trial
	}
	sm.out = append(sm.out, stallRead{peer: sm.cur, start: sm.now, trial: trial})
}

// burst sends several reads at once: the batch whose late timeouts must not re-arm a stall.
func (sm *stallModel) burst(t *rapid.T) {
	for range rapid.IntRange(2, 5).Draw(t, "burst") {
		sm.send(t)
	}
}

// failTrial waits the stall out and sends its trial read, which runs out of time: repeated, the stall must back off
// to stallBackoffMax and no further.
func (sm *stallModel) failTrial(t *rapid.T) {
	if !sm.m.open || sm.m.peer != sm.cur || sm.m.trialOut {
		t.Skip("no stall to wait out")
	}
	for range rapid.IntRange(1, 7).Draw(t, "failed trials") {
		sm.now = sm.m.until
		before := len(sm.out)
		sm.send(t)
		if len(sm.out) == before || sm.out[len(sm.out)-1].trial == 0 {
			return // a reply since the stall opened ended it
		}
		sm.now = sm.now.Add(time.Second)
		sm.finishAt(t, len(sm.out)-1, 0)
	}
}

// rushAfterStall: several reads arrive together the moment a stall runs out; only one may go out, as its trial.
func (sm *stallModel) rushAfterStall(t *rapid.T) {
	if !sm.m.open || sm.m.peer != sm.cur {
		t.Skip("no stall")
	}
	sm.now = sm.m.until
	sm.burst(t)
}

// replyDuringStall: while a stall holds, the connection receives a reply nobody announces (a late answer, a send's
// answer seen only by the reader), then a read is sent: it must go out.
func (sm *stallModel) replyDuringStall(t *rapid.T) {
	if !sm.m.open || sm.m.peer != sm.cur {
		t.Skip("no stall")
	}
	sm.now = sm.now.Add(time.Second)
	sm.reply[sm.cur] = sm.now
	sm.send(t)
}

// finish ends one outstanding read with outcome: 0 ran out of time (drawn most often, so stalls open), 1 answered,
// 2 a coded refusal, 3 canceled, 4 a relayed deadline (a member hub's or connector's own wait ran out).
func (sm *stallModel) finish(t *rapid.T) {
	if len(sm.out) == 0 {
		t.Skip("no read out")
	}
	sm.finishAt(t, rapid.IntRange(0, len(sm.out)-1).Draw(t, "read"), max(0, rapid.IntRange(-4, 4).Draw(t, "outcome")))
}

func (sm *stallModel) finishAt(t *rapid.T, i, outcome int) {
	rd := sm.out[i]
	sm.out = append(sm.out[:i], sm.out[i+1:]...)
	var err error
	switch outcome {
	case 0:
		err = context.DeadlineExceeded
	case 1:
		sm.reply[rd.peer] = sm.now
	case 2:
		sm.reply[rd.peer] = sm.now
		err = &rpc.Error{Code: "not_found"}
	case 3:
		err = context.Canceled
	case 4:
		err = &rpc.Error{Message: context.DeadlineExceeded.Error()}
	}
	act := sm.activity(rd.peer)
	r := &sm.m
	if r.peer != rd.peer { // a read from a superseded connection: nothing changes, whatever its outcome
		if opened, _ := sm.s.note(sm.peers[rd.peer], rd.start, rd.trial, err, act, sm.now); opened {
			t.Fatalf("a read from a superseded connection (outcome %d) opened a stall", outcome)
		}
		return
	}
	isTrial := rd.trial != 0 && r.trialOut && rd.trial == r.trialID
	if isTrial {
		r.trialOut = false
	}
	wasOpen := r.open
	wantOpen := false
	switch {
	case outcome == 1 || outcome == 2:
		*r = stallRef{peer: rd.peer}
	case (outcome == 0 || outcome == 4) && (act.IsZero() || act.Before(rd.start)):
		if r.open && !isTrial {
			break // a straggler from before the stall opened
		}
		r.misses++
		if r.misses >= stallMissLimit || isTrial {
			wantOpen = true
			if r.next == 0 {
				r.next = stallBackoff
			}
			r.open, r.openedAt, r.until = true, sm.now, sm.now.Add(r.next)
			r.next = min(2*r.next, stallBackoffMax)
		}
	}
	opened, d := sm.s.note(sm.peers[rd.peer], rd.start, rd.trial, err, act, sm.now)
	if opened != wantOpen {
		t.Fatalf("note(outcome %d, trial %d, wasOpen %v) opened=%v, model wants %v", outcome, rd.trial, wasOpen, opened, wantOpen)
	}
	if opened {
		if !sm.lengths[d] {
			t.Fatalf("stall of %s, not stallBackoff doubled up to stallBackoffMax", d)
		}
		if wasOpen && !isTrial {
			t.Fatal("a straggler re-armed an open stall")
		}
	}
}

// replied: the connection received a reply (a pong, a non-read call's answer) and, half the time, the caller says so.
func (sm *stallModel) replied(t *rapid.T) {
	sm.reply[sm.cur] = sm.now
	if rapid.Bool().Draw(t, "announce") {
		sm.s.answered(sm.peers[sm.cur])
		if sm.m.peer == sm.cur {
			sm.m = stallRef{peer: sm.cur}
		}
	}
}

func (sm *stallModel) reconnect(t *rapid.T) {
	sm.peers = append(sm.peers, rpc.New("h", io.Discard))
	sm.cur = len(sm.peers) - 1
	if ok, _ := sm.s.admit(sm.peers[sm.cur], sm.activity(sm.cur), sm.now); !ok {
		t.Fatal("a new connection inherited a stall")
	}
	sm.m = stallRef{peer: sm.cur, next: sm.m.next}
}

func (sm *stallModel) tick(t *rapid.T) {
	sm.now = sm.now.Add(time.Duration(rapid.IntRange(1, 90).Draw(t, "seconds")) * time.Second / 4)
}

func (sm *stallModel) check(t *rapid.T) {
	if sm.s.backoff != 0 && !sm.lengths[sm.s.backoff] {
		t.Fatalf("next backoff %s", sm.s.backoff)
	}
	if sm.s.peer == sm.peers[sm.cur] && !sm.s.until.IsZero() && sm.s.until.Sub(sm.s.openedAt) > stallBackoffMax {
		t.Fatalf("stall of %s, over stallBackoffMax", sm.s.until.Sub(sm.s.openedAt))
	}
}

func TestRapidStallGateFollowsItsModel(t *testing.T) {
	old, oldMax, oldLimit := stallBackoff, stallBackoffMax, stallMissLimit
	stallBackoff, stallBackoffMax, stallMissLimit = 5*time.Second, time.Minute, 2
	t.Cleanup(func() { stallBackoff, stallBackoffMax, stallMissLimit = old, oldMax, oldLimit })
	lengths := map[time.Duration]bool{}
	for d := stallBackoff; ; d *= 2 {
		lengths[min(d, stallBackoffMax)] = true
		if d >= stallBackoffMax {
			break
		}
	}
	for round := range 10 { // about a thousand sequences: rare interleavings (a trial failing five times) need them
		t.Run(fmt.Sprint(round), func(t *testing.T) { rapid.Check(t, stallModelRun(lengths)) })
	}
}

func stallModelRun(lengths map[time.Duration]bool) func(*rapid.T) {
	return func(t *rapid.T) {
		sm := &stallModel{peers: []*rpc.Peer{rpc.New("h", io.Discard)}, now: time.Unix(1000, 0),
			reply: map[int]time.Time{}, lengths: lengths}
		t.Repeat(map[string]func(*rapid.T){
			"send":             sm.send,
			"burst":            sm.burst,
			"failTrial":        sm.failTrial,
			"replyDuringStall": sm.replyDuringStall,
			"rushAfterStall":   sm.rushAfterStall,
			"finish":           sm.finish,
			"replied":          sm.replied,
			"reconnect":        sm.reconnect,
			"tick":             sm.tick,
			"":                 sm.check,
		})
	}
}

// The sequence from the review on #53332, fixed as an example: three reads out together, the first two open the stall,
// the third times out late. The first version re-armed the stall for it (until 12s, next backoff 20s).
func TestStallRegressionLateThirdTimeout(t *testing.T) {
	var s callStall
	peer := rpc.New("h", io.Discard)
	var quiet time.Time
	at := time.Unix(1000, 0)
	for i := range 3 {
		opened, _ := s.note(peer, at, 0, context.DeadlineExceeded, quiet, at.Add(time.Duration(i)*time.Second))
		if opened != (i == stallMissLimit-1) {
			t.Fatalf("timeout %d opened=%v", i+1, opened)
		}
	}
	if got := s.until.Sub(at); got != time.Second+stallBackoff {
		t.Fatalf("stall until %s after the first, want %s", got, time.Second+stallBackoff)
	}
}
