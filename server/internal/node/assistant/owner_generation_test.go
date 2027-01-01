package assistant

import (
	"sync"
	"testing"
)

func TestOwnerRecoveriesStayPrivateAndStable(t *testing.T) {
	owners := [2]Owner{}
	var wg sync.WaitGroup
	for i := range owners {
		for range 8 {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				first := owners[i].Recoveries()
				if first == nil {
					t.Error("nil recovery table")
					return
				}
				if got := owners[i].Recoveries(); got != first {
					t.Errorf("recovery table changed: %p, want %p", got, first)
				}
				_ = first.Of("conversation")
			}(i)
		}
	}
	wg.Wait()
	if owners[0].Recoveries() == owners[1].Recoveries() {
		t.Fatal("two owners share their private recovery table")
	}
}

func TestOwnerJoinResidentUsesItsRecoveryTable(t *testing.T) {
	recoveries := NewRecoveries()
	resident := NewResident(recoveries, NewWarmPool())
	owner := new(Owner)
	owner.JoinResident(resident)
	if got := owner.Resident(); got != resident {
		t.Fatalf("resident = %p, want %p", got, resident)
	}
	if got := owner.Recoveries(); got != recoveries {
		t.Fatalf("recovery table = %p, want %p", got, recoveries)
	}
}

func TestOwnerRecoveryTableChangesWhenTheConnectionJoins(t *testing.T) {
	owner := new(Owner)
	local := owner.Recoveries()
	resident := NewResident(NewRecoveries(), NewWarmPool())
	owner.JoinResident(resident)
	if got := owner.Recoveries(); got != resident.recoveries {
		t.Fatalf("joined recovery table = %p, want %p", got, resident.recoveries)
	}
	if local == resident.recoveries {
		t.Fatal("standalone and resident connections share a private recovery table")
	}
}

func TestOwnerConsumesAnAdoptedFailureOnlyOnce(t *testing.T) {
	resident := newTestResident()
	before := seatAt(resident, "before")
	p := runningOn(before.owner, "conv", "primary")
	before.Keep(p)
	if parked, here := before.Park(p, nil, NewFailure("API Error: 503", nil), resident.recoveries); !parked || !here {
		t.Fatalf("handover-gap failure = parked %v, here %v", parked, here)
	}

	next := seatAt(resident, "next")
	next.owner.JoinResident(resident)
	if taken := next.Seat.TakeOver(); len(taken) != 1 || taken[0] != p {
		t.Fatalf("taken = %v, want the live process", taken)
	}
	carried := next.owner.TakeCarried()
	if len(carried) != 1 {
		t.Fatalf("carried failures = %d, want 1", len(carried))
	}
	process, chain, text, _ := carried[0].Resume()
	if process != p || chain == nil || text == "" {
		t.Fatalf("resume = process %p, chain %p, text %q", process, chain, text)
	}
	if again := next.owner.TakeCarried(); len(again) != 0 {
		t.Fatalf("the failure was carried again: %d", len(again))
	}
}

func TestOwnerRecoveryCloseIsVisibleToConcurrentReaders(t *testing.T) {
	owner := new(Owner)

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				_ = owner.RecoveryClosed()
			}
		}()
	}
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			owner.CloseRecovery()
			_ = owner.RecoveryClosed()
		}()
	}
	wg.Wait()
	if !owner.RecoveryClosed() {
		t.Fatal("recovery was not closed")
	}
}
