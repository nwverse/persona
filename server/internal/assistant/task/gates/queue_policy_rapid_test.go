package gates_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/gates"
	"pgregory.net/rapid"
)

// requestEntry is the saved queue entry of a request-gated start; nil once the start is over.
type requestEntry struct {
	key      string
	claimed  bool
	blockers []string
}

// requestWorker is one manager's start of the plan: what it read, and whether it holds the claim.
type requestWorker struct {
	reading, holds bool
	read           *requestEntry
	ownerStarted   bool
}

// requestMachine interleaves several managers over one saved entry. Every decision comes from the gate's own functions;
// the model keeps only the store and what each manager read.
type requestMachine struct {
	ids                     []string
	accepted                map[string]bool
	parentCancelled, ownerS bool
	saved                   *requestEntry
	workers                 [3]requestWorker
	claimLost               bool // the manager that held the claim is gone: the launch is unconfirmed and never replayed
	launches                int
}

func (m *requestMachine) blockers() []string {
	return gates.RequestBlockers("request", true, m.parentCancelled, true, true, true, m.ids, func(id string) bool { return m.accepted[id] })
}

func (m *requestMachine) write(w requestWorker, next *requestEntry, policy gates.QueuePolicy) bool {
	if !policy.Admits(reflect.DeepEqual(w.read, m.saved), m.ownerS, true) {
		return false
	}
	m.saved = next
	return true
}

// claim runs one claim attempt of w, as claimRequestStart does; w holds the claim when it was saved.
func (m *requestMachine) claim(w *requestWorker) {
	now := m.blockers()
	claim, requeue := gates.NextRequestStep(w.read.key, w.read.claimed, w.read.blockers, now)
	if requeue {
		m.write(*w, &requestEntry{key: gates.RequestGateKey, blockers: now}, gates.RequestWaitPolicy(w.ownerStarted))
	}
	if next := (&requestEntry{key: w.read.key, claimed: true}); claim && m.write(*w, next, gates.RequestClaimPolicy(w.ownerStarted)) {
		w.holds, w.read = true, next
	}
}

func (m *requestMachine) check(t *rapid.T) {
	var waits []string // what the rule says, apart from RequestBlockers: a cancelled request holds its pieces back
	for _, id := range m.ids {
		if m.parentCancelled {
			waits = []string{"request"}
		} else if !m.accepted[id] {
			waits = append(waits, id)
		}
	}
	if got := m.blockers(); !slices.Equal(got, waits) {
		t.Fatalf("blockers = %v, want %v", got, waits)
	}
	holders := 0
	for _, w := range m.workers {
		if w.holds {
			holders++
		}
	}
	if m.launches > 1 {
		t.Fatalf("the start was launched %d times", m.launches)
	}
	if claimed := m.saved != nil && m.saved.claimed; claimed != (holders == 1 || m.claimLost) || holders > 1 {
		t.Fatalf("saved entry %+v with %d claim holders, lost = %v", m.saved, holders, m.claimLost)
	}
	if m.saved == nil || m.saved.claimed {
		return
	}
	// A waiting entry always moves on: a manager that reads it now either claims it or leaves it showing what it waits for.
	next := *m
	w := requestWorker{read: m.saved, ownerStarted: m.ownerS}
	next.claim(&w)
	if blocked := m.blockers(); len(blocked) == 0 {
		if !w.holds {
			t.Fatalf("entry %+v is ready but cannot be claimed", m.saved)
		}
	} else if next.saved.claimed || !slices.Equal(next.saved.blockers, blocked) || next.saved.key != gates.RequestGateKey {
		t.Fatalf("entry %+v blocked by %v became %+v", m.saved, blocked, next.saved)
	}
}

// Whatever order the pieces change, the owner presses Start and the managers read, claim, dispatch and stop in, a
// request-gated start is claimed by one manager at a time, launches at most once and only with every piece accepted,
// and is never stuck: a claim whose pieces changed goes back to the queue, for an automatic release as for the owner's.
func TestRapidRequestGatedStart(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		m := &requestMachine{ids: []string{"api", "ui"}[:rapid.IntRange(0, 2).Draw(t, "pieces")], accepted: map[string]bool{},
			ownerS: rapid.Bool().Draw(t, "ownerStarted")}
		m.saved = &requestEntry{key: rapid.SampledFrom([]string{gates.RequestGateKey, "another wait"}).Draw(t, "queue"), blockers: m.blockers()}
		pick := func(t *rapid.T) *requestWorker {
			return &m.workers[rapid.IntRange(0, len(m.workers)-1).Draw(t, "manager")]
		}
		t.Repeat(map[string]func(*rapid.T){
			"": m.check,
			"a piece changes": func(t *rapid.T) {
				id := rapid.SampledFrom([]string{"api", "ui"}).Draw(t, "piece")
				m.accepted[id] = !m.accepted[id]
			},
			"the request is cancelled or reopened": func(*rapid.T) { m.parentCancelled = !m.parentCancelled },
			"the owner starts":                     func(*rapid.T) { m.ownerS = true },
			"a manager reads the plan": func(t *rapid.T) {
				if w := pick(t); !w.holds && m.saved != nil {
					*w = requestWorker{reading: true, read: m.saved, ownerStarted: m.ownerS}
				}
			},
			"a manager claims": func(t *rapid.T) {
				w := pick(t)
				if !w.reading || w.holds {
					return
				}
				blocked := m.blockers()
				if m.claim(w); w.holds && len(blocked) != 0 {
					t.Fatalf("claimed a start blocked by %v", blocked)
				}
				w.reading = false
			},
			"the holder dispatches": func(t *rapid.T) {
				w := pick(t)
				if !w.holds {
					return
				}
				if blocked := m.blockers(); len(blocked) != 0 {
					key := rapid.SampledFrom([]string{gates.RequestGateKey, "another wait"}).Draw(t, "queue")
					if !m.write(*w, &requestEntry{key: key, blockers: blocked}, gates.RequestWaitPolicy(w.ownerStarted)) {
						t.Fatalf("the holder's blocked start was not queued again (owner started = %v)", w.ownerStarted)
					}
				} else {
					m.launches, m.saved = m.launches+1, nil
				}
				*w = requestWorker{}
			},
			"a manager stops": func(t *rapid.T) {
				w := pick(t)
				m.claimLost = m.claimLost || w.holds
				*w = requestWorker{}
			},
		})
	})
}

// The interleaving that once left an automatic release claimed for good: a piece was reopened between the claim and the
// dispatch, and the owner-start policy refused to queue the start again.
func TestAutomaticRequestStartBlockedAfterItsClaimIsQueuedAgain(t *testing.T) {
	m := &requestMachine{ids: []string{"api"}, accepted: map[string]bool{"api": true}, saved: &requestEntry{key: gates.RequestGateKey}}
	w := requestWorker{read: m.saved}
	if m.claim(&w); !w.holds {
		t.Fatal("the ready start was not claimed")
	}
	m.accepted["api"] = false
	if !m.write(w, &requestEntry{key: gates.RequestGateKey, blockers: m.blockers()}, gates.RequestWaitPolicy(w.ownerStarted)) {
		t.Fatal("the blocked start stayed claimed")
	}
}

// Every policy needs the entry it read; the owner's needs the owner's start and the reconnect one the same attempt.
func TestQueuePolicyAdmits(t *testing.T) {
	for _, policy := range []gates.QueuePolicy{gates.QueueCAS(), gates.QueueOwnerStart(), gates.QueueQuotaStart(), gates.QueueDispatch(), gates.QueueReconnectWait()} {
		for bits := range 8 {
			same, owner, attempt := bits&1 != 0, bits&2 != 0, bits&4 != 0
			want := same
			switch policy {
			case gates.QueueOwnerStart():
				want = same && owner
			case gates.QueueReconnectWait():
				want = same && attempt
			}
			if got := policy.Admits(same, owner, attempt); got != want {
				t.Errorf("policy %v admits(%v, %v, %v) = %v", policy, same, owner, attempt, got)
			}
		}
	}
}

// Any one reason alone sends a plan to the owner's Start card, and no reason does not.
func TestRapidOwnerStartHardGate(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		r := rapid.SliceOfN(rapid.Bool(), 6, 6).Draw(t, "reasons")
		if got := gates.OwnerStartHardGate(r[0], r[1], r[2], r[3], r[4], r[5]); got != slices.Contains(r, true) {
			t.Fatalf("hard gate for %v = %v", r, got)
		}
	})
}
