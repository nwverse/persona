package assistant

import (
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// seated is one connection of a resident node with its own tables and policy.
type seated struct {
	Seat
	*testConnection
}

// testConnection is a connection to tell from another.
type testConnection struct{ name string }

func (*testConnection) AssistantLog(string, ...any) {}

func seatAt(r *Resident, name string) seated {
	c := &testConnection{name}
	return seated{NewSeat(r, c, &Owner{}, &execpolicy.PolicyStore{}), c}
}

func newTestResident() *Resident { return NewResident(NewRecoveries(), NewWarmPool()) }

func appServer(id, key string) *Process {
	p := NewProcess(agentexec.ProcessStart{ID: agentexec.SessionID(id), Agent: "codex"}, agentexec.ProcessRun{Busy: true}, modelswitch.Execution{}, nil)
	p.WatchedOn(nil, nil, false)
	NewCodexConn(p, agentexec.CodexLink{Key: key}, nil)
	return p
}

// A process restored on a connection is on that one already: taking over moves nothing. The next connection binds the
// router once, for all of them.
func TestTakingOverBindsTheConnectionOnce(t *testing.T) {
	r := newTestResident()
	first, second := seatAt(r, "first"), seatAt(r, "second")
	p, q := appServer("p", "p-key"), appServer("q", "q-key")
	if !first.Publish(p) || !first.Publish(q) {
		t.Fatal("a running process was not published")
	}
	at := r.router.Snapshot().Generation()
	for i, s := range []seated{first, second} {
		if i > 0 {
			first.HandOver()
		}
		if taken := s.TakeOver(); len(taken) != 2 || p.Connection() != Connection(s.testConnection) || r.router.Snapshot().Generation() != at+uint64(i) {
			t.Fatalf("%s took %d over, on %v, generation %d after %d", s.name, len(taken), p.Connection(), r.router.Snapshot().Generation(), at)
		}
		if s.owner.Session("p") != p || s.owner.Provisional("q-key") != q {
			t.Fatalf("%s does not find the processes", s.name)
		}
	}
	if first.owner.Count() != 0 || first.owner.Provisional("p-key") != nil {
		t.Fatal("the ended connection still has a process")
	}
}

func TestKeepDoesNotRetainAReapedProcess(t *testing.T) {
	r := newTestResident()
	seat := seatAt(r, "first")
	p := appServer("conv", "key")
	r.kept.Set(p.ID(), p)
	r.recoveries.byID[p.ID()] = &Recovery{proc: p}
	p.WaitedFor()

	seat.Keep(p)
	if _, ok := r.kept.Get(p.ID()); ok {
		t.Fatal("a reaped process stayed in the handover table")
	}
	if r.recoveries.Of(p.ID()) != nil {
		t.Fatal("a reaped process kept its recovery entry after late Keep")
	}

	other := appServer("other", "other-key")
	other.WaitedFor()
	seat.Keep(other)
	if _, ok := r.kept.Get(other.ID()); ok {
		t.Fatal("a late publish put a reaped process into the handover table")
	}
}

// Hand-overs, take-overs, replacements, failures and exits of one conversation come in any order, exits at the same time as
// the step after them. A process that exited is in no table, its chain goes with it and a successor's stays, and the
// process that runs is found by the connection there is and by the next. Run with -race.
func TestAConversationIsFoundOnEveryConnection(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		r := newTestResident()
		var node sync.Mutex // the Node's: a change of the tables holds it
		seats := []seated{seatAt(r, "0")}
		over := false // the last one handed its conversations over
		var p *Process
		var exits sync.WaitGroup
		exit := func(q *Process, s seated) { // as the node does the moment Wait returns
			q.WaitedFor()
			s.Forget(q, false)
			node.Lock()
			defer node.Unlock()
			for _, at := range seats {
				if q.Connection() == Connection(at.testConnection) {
					at.owner.ForgetProc("conv", q)
				}
			}
		}
		for _, step := range rapid.SliceOfN(rapid.SampledFrom([]string{"start", "exit", "fail", "leave", "take over"}), 1, 30).Draw(t, "steps") {
			now := seats[len(seats)-1]
			switch step {
			case "start":
				if over || p != nil {
					continue
				}
				p = appServer("conv", "key")
				node.Lock()
				if old := now.owner.Session("conv"); old != nil { // it exited, and its exit did not come this far yet
					now.owner.ForgetProc("conv", old)
					now.Forget(old, false)
				}
				ok := now.Publish(p)
				node.Unlock()
				if !ok {
					t.Fatal("a running process was not published")
				}
			case "exit":
				if p == nil {
					continue
				}
				q := p
				p = nil
				exits.Go(func() { exit(q, now) })
				if rapid.Bool().Draw(t, "exit is over first") {
					exits.Wait()
				}
			case "fail":
				if p == nil {
					continue
				}
				node.Lock()
				if over {
					if parked, here := now.Park(p, nil, NewFailure(failedWords, nil), r.recoveries); !parked || !here {
						t.Fatalf("a failure between two connections was not kept: %v, %v", parked, here)
					}
				} else if a, _ := r.recoveries.Next(now.owner, p, nil, NewFailure(failedWords, nil), failedVerdict()); a != nil {
					a.Sent()
					a.Ended()
				}
				node.Unlock()
			case "leave":
				if over {
					continue
				}
				node.Lock()
				now.HandOver()
				node.Unlock()
				over = true
			case "take over":
				if !over {
					continue
				}
				next := seatAt(r, "next")
				node.Lock()
				seats = append(seats, next)
				taken := next.TakeOver()
				node.Unlock()
				if over = false; p != nil && (len(taken) != 1 || taken[0] != p) {
					t.Fatalf("the running process was not taken over: %v", taken)
				}
			}
		}
		exits.Wait()
		for i, s := range seats {
			want := p
			if i < len(seats)-1 || over {
				want = nil
			}
			if s.owner.Session("conv") != want || (s.owner.Provisional("key") != nil) != (want != nil) {
				t.Fatalf("connection %d of %d has %p, want %p", i, len(seats), s.owner.Session("conv"), want)
			}
		}
		if got := seats[len(seats)-1].Holder("conv"); got != p {
			t.Fatalf("the next connection finds %p, want %p", got, p)
		}
		if chain := r.recoveries.Of("conv"); chain != nil && chain.proc != p {
			t.Fatalf("a chain is left of a process that exited")
		}
	})
}

// Track a conversation across connection and process generations. A late operation
// must leave both the current process and the chain that follows it intact.
func TestSeatOwnershipHandoverAndRetirementModel(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		const id = "conv"
		r := newTestResident()
		join := func(name string) seated {
			s := seatAt(r, name)
			s.owner.JoinResident(r)
			return s
		}
		s := join("first")
		var cur *Process
		var key string
		var chain *Recovery
		check := func(step string) {
			if s.owner.Session(id) != cur || s.owner.Provisional(key) != cur || s.Holder(id) != cur ||
				!r.kept.Has(id, cur) || cur.Connection() != s.on || cur.Stopped() {
				t.Fatalf("%s: lost the current process %s on %s", step, key, s.name)
			}
			if r.recoveries.Of(id) != chain || chain.proc != cur || chain.running || chain.pending != nil {
				t.Fatalf("%s: changed the recovery of %s", step, key)
			}
		}
		reserve := func() {
			f := NewFailure(failedWords, nil)
			a, held, here := s.Reserve(cur, chain, f, failedVerdict())
			if a == nil || !held || !here || chain != nil && a.Recovery() != chain {
				t.Fatal("the active connection did not reserve its attempt")
			}
			chain = a.Recovery()
			if other, held, here := s.Reserve(cur, chain, f, failedVerdict()); other != nil || !held || !here {
				t.Fatal("a second failure did not join the in-flight send")
			}
			if done, sending := r.recoveries.Sending(id); !sending || done != a.done {
				t.Fatal("the original attempt lost the send")
			}
			if a.Sent() == nil {
				t.Fatal("the attempt lost the second failure")
			}
			a.Ended()
			check("reserve")
		}
		publish := func(name string) {
			key, cur = name, appServer(id, name)
			if !s.Publish(cur) {
				t.Fatal("could not publish the current process")
			}
			reserve()
		}

		// Finish even the shortest trace with a replacement, adoption and both retirements.
		steps := rapid.SliceOfN(rapid.SampledFrom([]string{"reserve", "handover", "replace", "close", "retire"}), 0, 15).Draw(t, "steps")
		for i, step := range append(steps, "replace", "handover", "close", "retire") {
			if cur == nil {
				publish("start-" + strconv.Itoa(i))
			}
			switch step {
			case "reserve":
				reserve()
			case "handover":
				prev := s
				prev.owner.CloseRecovery()
				prev.HandOver()
				if prev.owner.Session(id) != nil || prev.owner.Provisional(key) != nil || prev.Holder(id) != cur {
					t.Fatal("handover did not leave the process with the resident alone")
				}
				f := NewFailure("between connections "+strconv.Itoa(i), nil)
				if a, held, here := prev.Reserve(cur, chain, f, failedVerdict()); a != nil || !held || !here {
					t.Fatal("the closed connection did not park the failure")
				}
				s = join(strconv.Itoa(i))
				if taken := s.TakeOver(); len(taken) != 1 || taken[0] != cur {
					t.Fatal("the new connection did not adopt the current process")
				}
				carried := s.owner.TakeCarried()
				if len(carried) != 1 || len(s.owner.TakeCarried()) != 0 {
					t.Fatal("the parked failure was not delivered exactly once")
				}
				if p, c, text, _ := carried[0].Resume(); p != cur || c != chain || text != f.text {
					t.Fatal("the carried failure changed during adoption")
				}
				if a, held, here := prev.Reserve(cur, chain, f, failedVerdict()); a != nil || held || here {
					t.Fatal("the previous connection accepted a failure after adoption")
				}
				check("stale reservation")
				if p, here := prev.TakeForClose(id); p != nil || here {
					t.Fatal("close on the previous connection did not request a retry")
				}
				check("stale close")
				if spare, c, here := prev.DetachReaped(cur); spare || c != nil || here {
					t.Fatal("the previous connection claimed the adopted process's exit")
				}
				check("stale exit")
			case "replace":
				old := cur
				publish("replacement-" + strconv.Itoa(i))
				for _, late := range rapid.Permutation([]string{"stop", "retry", "idle", "exit"}).Draw(t, "late operations") {
					switch late {
					case "stop":
						s.StopBound(old)
					case "retry":
						if p, busy := s.TakeUnlessTurning(id, old); p != nil || busy {
							t.Fatal("a stale retry acted on the replacement")
						}
					case "idle":
						if s.ReleaseIdle(id, old, time.Now(), false, false, true).LetGo() {
							t.Fatal("a stale idle observation retired a process")
						}
					case "exit":
						old.WaitedFor()
						if spare, c, here := s.DetachReaped(old); spare || c != nil || !here {
							t.Fatal("the old exit claimed the replacement's recovery")
						}
					}
					check(late)
				}
			case "close", "retire":
				if step == "close" {
					if p, here := s.TakeForClose(id); p != cur || !here {
						t.Fatal("the current connection could not close its process")
					}
				} else {
					if p, busy := s.TakeUnlessTurning(id, cur); p != nil || !busy {
						t.Fatal("a retry retired a busy process")
					}
					check("busy retry")
					cur.ReleaseTurn()
					if p, busy := s.TakeUnlessTurning(id, cur); p != cur || busy {
						t.Fatal("a retry left an idle process behind")
					}
				}
				if s.owner.Count() != 0 || len(s.owner.Keys()) != 0 || s.Holder(id) != nil || r.recoveries.Of(id) != nil {
					t.Fatalf("%s left a process or recovery registered", step)
				}
				if p, here := s.TakeForClose(id); p != nil || !here {
					t.Fatal("an empty conversation requested a close retry")
				}
				cur, chain = nil, nil
			}
		}
	})
}

// A process that was let go is not the conversation's any more: its late end takes neither its successor nor the
// successor's chain away, and one that cannot go on is stopped at the hand-over with its own chain alone.
func TestALateEndLeavesTheSuccessor(t *testing.T) {
	r := newTestResident()
	s := seatAt(r, "only")
	old, next := appServer("conv", "old"), appServer("conv", "next")
	s.Publish(old)
	s.Forget(old, true)
	s.owner.ForgetProc("conv", old)
	s.Publish(next)
	a, _ := r.recoveries.Next(s.owner, next, nil, NewFailure(failedWords, nil), failedVerdict())
	a.Sent()
	a.Ended()
	s.Forget(old, false)
	if s.Holder("conv") != next || r.recoveries.Of("conv") != a.Recovery() {
		t.Fatal("the late end of the old process took its successor's place or chain away")
	}
	next.Stop() // asked to end; its Wait has not returned
	if stop := s.HandOver(); len(stop) != 1 || stop[0] != next || s.Holder("conv") != nil || r.recoveries.Of("conv") != nil {
		t.Fatalf("a stopped process went on: %v", stop)
	}
	for name, end := range map[string]func(*Process){"asked to end": (*Process).Stop, "waited for": (*Process).WaitedFor} {
		last := appServer("conv", "last")
		s := seatAt(r, "before")
		s.TakeOver()
		s.Publish(last)
		s.HandOver()
		if parked, here := s.Park(last, nil, NewFailure(failedWords, nil), r.recoveries); !parked || !here {
			t.Fatalf("a failure between two connections was not kept: %v, %v", parked, here)
		}
		end(last)
		after := seatAt(r, "after")
		taken := after.TakeOver()
		failed := after.owner.TakeCarried()
		if len(taken)+len(failed) != 0 || after.Holder("conv") != nil || after.owner.Provisional("last") != nil {
			t.Fatalf("a process %s between two connections was taken over: %v", name, taken)
		}
		if r.recoveries.Of("conv") != nil {
			t.Fatalf("%s: the chain of a process that was not taken over is left", name)
		}
	}
}

// A process restored on this connection may exit before the connection takes over, and its exit be read later still: taking
// over leaves none of its names.
func TestTakingOverForgetsARestoredProcessThatExited(t *testing.T) {
	s, p := seatAt(newTestResident(), "only"), appServer("conv", "key")
	if !s.Publish(p) {
		t.Fatal("a running process was not published")
	}
	p.WaitedFor()
	if taken := s.TakeOver(); len(taken) != 0 || s.owner.Session("conv") != nil || s.owner.Provisional("key") != nil || s.Holder("conv") != nil {
		t.Fatalf("took over %v; by the conversation %p, by the key %p, for the next connection %p", taken, s.owner.Session("conv"), s.owner.Provisional("key"), s.Holder("conv"))
	}
}

// A replacement goes on with the chain before the process it replaces has left the tables. Whichever way that one leaves
// then, the chain stays, and ends with the replacement.
func TestAReplacementKeepsTheChain(t *testing.T) {
	for name, leaves := range map[string]func(s seated, old *Process){
		"its end is read late":             func(s seated, old *Process) { s.Forget(old, false) },
		"its connection hands over late":   func(s seated, _ *Process) { s.HandOver() },
		"the next connection looks for it": func(s seated, _ *Process) { seatAt(s.at, "next").TakeOver() },
	} {
		t.Run(name, func(t *testing.T) {
			r := newTestResident()
			s, old, next := seatAt(r, "first"), appServer("conv", "old"), appServer("conv", "next")
			s.Publish(old)
			a, _ := r.recoveries.Next(s.owner, old, nil, NewFailure(failedWords, nil), failedVerdict())
			a.Sent()
			a.Ended()
			r.recoveries.Follows(a.Recovery(), next)
			old.Stop()
			leaves(s, old)
			if r.recoveries.Of("conv") != a.Recovery() {
				t.Fatal("the old process took its replacement's chain away")
			}
			after := seatAt(r, "after")
			after.Publish(next)
			after.Forget(next, false)
			if r.recoveries.Of("conv") != nil {
				t.Fatal("the chain is left of a replacement that ended")
			}
		})
	}
}

// A process whose Wait returns while it is put in the tables is never left in them: its pid, given to another process,
// would name the conversation there for as long as the node runs. It is on the connection all the same, where its exit
// looks for it.
func TestAdoptLeavesOutAProcessThatExitedAsItWasInstalled(t *testing.T) {
	for _, c := range []struct {
		name      string
		end       func(*Process)
		installed bool
	}{
		{"running", func(*Process) {}, true},
		{"waited for, group still being swept", (*Process).WaitedFor, false},
		{"exited", func(p *Process) { p.WaitedFor(); p.Ended() }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, p := seatAt(newTestResident(), "only"), appServer("conv-1", "codex-key")
			c.end(p)
			if got := s.Publish(p); got != c.installed {
				t.Fatalf("installed %v, want %v", got, c.installed)
			}
			if p.Connection() != Connection(s.testConnection) {
				t.Fatal("it is not on the connection: an exit after this would look in the old one's tables")
			}
			if inTables := s.Holder("conv-1") == p || s.owner.Provisional("codex-key") == p; inTables != c.installed {
				t.Fatalf("in the connection's tables: %v, want %v", inTables, c.installed)
			}
		})
	}
}

// A failure read on the connection that ended, once the next one took the process over, is that one's to look at.
func TestAFailureGoesWhereItsProcessIs(t *testing.T) {
	r := newTestResident()
	first, next := seatAt(r, "first"), seatAt(r, "next")
	p := appServer("conv", "key")
	first.Publish(p)
	first.HandOver()
	next.TakeOver()
	if parked, here := first.Park(p, nil, NewFailure(failedWords, nil), r.recoveries); parked || here || r.recoveries.Of("conv") != nil {
		t.Fatalf("the ended connection kept a failure nobody looks for: parked %v, here %v", parked, here)
	}
}

// What a conversation's last process was allowed to write is kept for its replacement. The end of an earlier one, read
// late, does not put its own in that place.
func TestALateEndKeepsTheLaterWritePolicy(t *testing.T) {
	started := func(sandbox bool) *Process {
		p := newProcess(agentexec.ProcessStart{ID: "conv", Agent: "claude", WritePolicy: proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce, OSSandbox: sandbox}})
		p.WatchedOn(nil, nil, false)
		return p
	}
	r := newTestResident()
	s := seatAt(r, "only")
	old, later := started(false), started(true)
	for _, p := range []*Process{old, later} {
		s.Publish(p)
		s.Forget(p, false)
		s.owner.ForgetProc("conv", p)
	}
	s.Forget(old, false)
	s.HandOver()
	policy := &execpolicy.PolicyStore{}
	NewSeat(r, &testConnection{"next"}, &Owner{}, policy).TakeOver()
	if got := policy.Launch("conv"); !got.OSSandbox {
		t.Fatalf("the replacement starts with %+v, the earlier process's", got)
	}
}

func standaloneSeat(o *Owner) Seat {
	return NewSeat(nil, nil, o, &execpolicy.PolicyStore{})
}
