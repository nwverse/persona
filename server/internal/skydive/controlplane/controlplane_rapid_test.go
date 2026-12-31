package controlplane

import (
	"context"
	"errors"
	"sync"
	"testing"

	"pgregory.net/rapid"

	skydivecore "github.com/nwverse/persona/server/internal/skydive/contract"
)

// TestRapidMachineGateNeverAllocatesUnknownMachines drives random mixes of canonical ids, name and ssh aliases and
// unknown valid-format identifiers through every service entry point, including concurrent callers, and checks that
// unknown machines always return machine_not_found without touching the controller map while aliases share exactly
// one canonical controller.
func TestRapidMachineGateNeverAllocatesUnknownMachines(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		host := &fakeHost{
			capable:   true,
			known:     map[string]bool{"mac-1": true},
			canonical: map[string]string{"MacBook": "mac-1", "mac-ssh": "mac-1"},
		}
		svc := NewService(host)
		known := []string{"mac-1", "MacBook", "mac-ssh"}
		steps := rapid.IntRange(1, 50).Draw(rt, "steps")
		for i := 0; i < steps; i++ {
			unknown := "unknown-" + rapid.StringMatching(`[a-z0-9]{1,12}`).Draw(rt, "unknown")
			if rapid.Bool().Draw(rt, "concurrent") {
				var wg sync.WaitGroup
				errs := make(chan error, 8)
				for j := 0; j < 4; j++ {
					wg.Add(1)
					go func() {
						defer wg.Done()
						if _, _, err := svc.State(unknown); !isMachineNotFound(err) {
							errs <- err
							return
						}
						if _, err := svc.HumanPreempted(unknown, 1); !isMachineNotFound(err) {
							errs <- err
							return
						}
						if _, err := svc.EmergencyStop(unknown, "owner"); !isMachineNotFound(err) {
							errs <- err
						}
					}()
				}
				wg.Wait()
				close(errs)
				for err := range errs {
					rt.Fatalf("concurrent unknown machine = %v, want machine_not_found", err)
				}
			} else {
				op := rapid.IntRange(0, 7).Draw(rt, "op")
				var err error
				switch op {
				case 0:
					_, _, err = svc.State(unknown)
				case 1:
					_, err = svc.SetMode(unknown, skydivecore.ModeCopilot, 0, 0, "")
				case 2:
					_, err = svc.EmergencyStop(unknown, "owner")
				case 3:
					_, err = svc.HumanPreempted(unknown, 3)
				case 4:
					_, err = svc.Reset(unknown)
				case 5:
					err = svc.AuthorizeBatch(unknown, validBatch(1, 1))
				case 6:
					_, err = svc.RegisterInFlight(unknown, func() {})
				default:
					_, err = svc.RunBatch(context.Background(), unknown, "s", "c", "", validBatch(1, 1))
				}
				if !isMachineNotFound(err) {
					rt.Fatalf("unknown %q op %d = %v, want machine_not_found", unknown, op, err)
				}
			}
			svc.mu.Lock()
			gotUnknown := len(svc.controllers)
			keys := make([]string, 0, len(svc.controllers))
			for k := range svc.controllers {
				keys = append(keys, k)
			}
			svc.mu.Unlock()
			if gotUnknown > 1 {
				rt.Fatalf("unknown ids allocated controllers: %v", keys)
			}
			for _, k := range keys {
				if k != "mac-1" {
					rt.Fatalf("controller keyed by non-canonical id %q", k)
				}
			}
			if rapid.Bool().Draw(rt, "touchKnown") {
				alias := rapid.SampledFrom(known).Draw(rt, "alias")
				if _, err := svc.SetMode(alias, skydivecore.ModeCopilot, 0, 0, ""); err != nil {
					var se *skydivecore.Error
					if !errors.As(err, &se) {
						rt.Fatalf("known alias %q SetMode: %v", alias, err)
					}
				}
				st, _, err := svc.State(alias)
				if err != nil || st.Mode != skydivecore.ModeCopilot {
					rt.Fatalf("known alias %q State = %+v, %v", alias, st, err)
				}
				svc.mu.Lock()
				_, canonical := svc.controllers["mac-1"]
				n := len(svc.controllers)
				svc.mu.Unlock()
				if !canonical || n != 1 {
					rt.Fatalf("alias %q allocation: canonical=%v entries=%d", alias, canonical, n)
				}
			}
		}
	})
}
