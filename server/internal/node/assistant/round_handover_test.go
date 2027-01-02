package assistant

import (
	"context"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// One conversation reuses both names across generations. Give each launch a
// different boundary so a late exit cannot silently restore the wrong one.
type roundHandover struct {
	now               seated
	live              *Process
	late              []*Process
	chain             *Recovery
	busy              bool
	generation, saved int
}

func roundLaunch(generation int) proto.AssistantWriteBoundary {
	if generation == 0 {
		return proto.AssistantWriteBoundary{}
	}
	return proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce, OSSandbox: true,
		WritableRoots: []string{fmt.Sprintf("~/generation-%d", generation)}}
}

func (m *roundHandover) check(t rapid.TB) {
	t.Helper()
	s, p := m.now, m.live
	kept, _ := s.at.kept.Get("conv")
	if byID, byKey := s.owner.Session("conv"), s.owner.Provisional("key"); byID != p || byKey != p || kept != p {
		t.Fatalf("session %p, provisional %p, resident %p, want %p", byID, byKey, kept, p)
	}
	if p != nil && (p.Stopped() || !p.Alive() || p.Connection() != s.on || p.Working() != m.busy) {
		t.Fatalf("generation %d stopped, moved or changed activity", m.generation)
	}
	if r := s.at.recoveries.Of("conv"); r != m.chain || r != nil && r.proc != p {
		t.Fatalf("recovery %p, want %p following %p", r, m.chain, p)
	}
	if got := s.policy.Launch("conv"); !got.Equal(roundLaunch(m.saved)) {
		t.Fatalf("saved launch %+v, want generation %d", got, m.saved)
	}
}

func (m *roundHandover) retired(t rapid.TB) {
	if !m.live.Stopped() {
		t.Fatalf("generation %d was removed without a stop", m.generation)
	}
	m.late = append(m.late, m.live)
	m.saved, m.live, m.busy = m.generation, nil, false
}

func (m *roundHandover) replace(t rapid.TB) {
	s := m.now
	if p := m.live; p != nil {
		if !s.owner.DetachForRestart(p, nil, m.chain != nil) {
			t.Fatal("could not detach the previous generation")
		}
		p.KeepLaunch(s.policy)
		s.Forget(p, true)
		p.Stop()
		m.retired(t)
	}
	m.generation++
	p := newProcess(agentexec.ProcessStart{ID: "conv", Agent: "codex", WritePolicy: roundLaunch(m.generation)})
	p.WatchedOn(nil, nil, false)
	NewCodexConn(p, agentexec.CodexLink{Key: "key"}, nil)
	if m.chain != nil {
		s.at.recoveries.Follows(m.chain, p)
		p.HoldTurn()
		m.busy = true
	}
	if !s.Publish(p) {
		t.Fatal("replacement was not registered")
	}
	m.live = p
}

// The retry was delivered and the process has gone quiet. Until the result
// handler ends the chain, the chain alone must prevent retirement.
func (m *roundHandover) recover(t rapid.TB) {
	if m.chain == nil {
		a, _ := m.now.at.recoveries.Next(m.now.owner, m.live, nil, NewFailure(failedWords, nil), failedVerdict())
		if a == nil {
			t.Fatal("missing recovery attempt")
		}
		a.Sent()
		a.Ended()
		m.chain = a.Recovery()
	}
	m.live.ReleaseTurn()
	m.busy = false
}

// Run the handover against the final settle decision, with no outer lock.
// If settlement wins the next seat must receive only the saved launch.
// Otherwise it must install the same process, with any ongoing recovery.
func (m *roundHandover) transfer(t rapid.TB, race bool) {
	s, p := m.now, m.live
	next := seatAt(s.at, "next")
	var result chan bool
	if race && p != nil {
		result = make(chan bool, 1)
		ready := make(chan struct{})
		go func() {
			result <- s.StopSettled(context.Background(), s.at.recoveries, p, 0, func(*Process) bool {
				ready <- struct{}{} // Rendezvous before either side takes the resident lock.
				return false
			})
		}()
		select {
		case <-ready:
		case <-result:
			t.Fatal("stopped checking a live process before probing activity")
		}
	}
	stopped := s.HandOver()
	taken := next.TakeOver()
	failed := next.owner.TakeCarried()
	if result != nil && <-result {
		if m.chain != nil {
			t.Fatal("settlement displaced a recovery")
		}
		m.retired(t)
	}
	if len(stopped)+len(failed) != 0 || s.owner.Session("conv") != nil || s.owner.Provisional("key") != nil {
		t.Fatal("unexpected handover effects or a name left on the previous connection")
	}
	if m.live == nil && len(taken) != 0 || m.live != nil && (len(taken) != 1 || taken[0] != m.live) {
		t.Fatalf("took over %v, want %p", taken, m.live)
	}
	if !m.busy {
		m.chain = nil // TakeOver ends a delivered chain with no work or pending failure.
	}
	m.now = next
}

func (m *roundHandover) step(t rapid.TB, action string) {
	if m.live == nil && action != "late exit" && action != "handover" && action != "replace" {
		m.replace(t)
	}
	s, p := m.now, m.live
	rs := s.at.recoveries
	switch action {
	case "replace":
		m.replace(t)
	case "late exit":
		if len(m.late) == 0 {
			return
		}
		old := m.late[0]
		m.late = m.late[1:]
		old.WaitedFor()
		s.Forget(old, false)
		if s.owner.Forget("conv", "key", old) {
			t.Fatal("exit removed a newer generation")
		}
		old.Ended()
		if look, current := s.letGo(rs, old, false, 0); current || !look.Stop || look.Alive {
			t.Fatal("late settle misidentified the exited generation")
		}
	case "handover", "race":
		m.transfer(t, action == "race")
	case "end recovery":
		if m.chain != nil {
			if _, ok := rs.End("conv", m.chain, p); !ok {
				t.Fatal("could not end the current recovery")
			}
			m.chain, m.busy = nil, false
		}
	case "settle", "held":
		held := action == "held"
		look, current := s.letGo(rs, p, held, 0)
		wantWork := held || m.chain != nil
		if !current || !look.Alive || look.Working != wantWork || look.Stop == wantWork {
			t.Fatalf("settle %+v, current %v, want held %v", look, current, wantWork)
		}
		if look.Stop {
			p.Stop()
			m.retired(t)
		}
	case "stop", "recover during probe", "replace during probe", "handover during probe":
		// Change the facts after StopSettled picks p but before its final look.
		want := action == "stop" && m.chain == nil
		got := s.StopSettled(context.Background(), rs, p, 0, func(*Process) bool {
			switch action {
			case "recover during probe":
				m.recover(t)
			case "replace during probe":
				m.replace(t)
			case "handover during probe":
				m.transfer(t, false)
			}
			return false
		})
		if got != want {
			t.Fatalf("%s stopped %v, want %v", action, got, want)
		}
		if got {
			m.retired(t)
		}
	default:
		t.Fatalf("unknown step %q", action)
	}
	m.check(t)
}

func TestRoundHandoverRemovalRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		m := roundHandover{now: seatAt(newTestResident(), "first")}
		m.replace(t)
		actions := []string{"settle", "stop", "held", "recover during probe", "end recovery", "replace",
			"replace during probe", "handover during probe", "late exit", "handover", "race"}
		for _, action := range rapid.SliceOfN(rapid.SampledFrom(actions), 1, 30).Draw(t, "actions") {
			m.step(t, action)
		}
		m.step(t, "handover")
	})
}

// The first process finally exits after the second handed the retry to a
// third. The second launch and the third process's recovery must both survive.
func TestRoundHandoverKeepsTheReplacementRecovery(t *testing.T) {
	m := roundHandover{now: seatAt(newTestResident(), "first")}
	for _, action := range []string{"recover during probe", "replace during probe", "handover",
		"replace", "late exit", "end recovery", "stop", "handover"} {
		m.step(t, action)
	}
}
