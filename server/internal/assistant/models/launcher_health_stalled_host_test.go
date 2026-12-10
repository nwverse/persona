package models

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func TestStalledStartReportsDoNotChangeExistingHealth(t *testing.T) {
	s, f := launcherHealthHubOn(t, newStorelessService)
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		before := s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Err: "existing failure", Source: models.HealthSourceCheck})
		s.models().StartEnded(ctx, StartEnded{MachineID: "l4", Launcher: "work", Code: proto.CodeAgentStartStalled, Error: "stalled"})
		s.models().FollowStarts(ctx, DeviceSessions{MachineID: "l4", Sessions: []proto.Session{{SessionID: "pending", Launcher: "work", StartErrorCode: proto.CodeAgentStartStalled, StartError: "stalled"}}})
		synctest.Wait()
		if got := healthState(s, "l4", "work"); !reflect.DeepEqual(got, before) {
			t.Fatalf("stalled start changed existing health: before %+v, after %+v", before, got)
		}
		if len(f.checked) != 0 {
			t.Fatalf("stalled start checked: %v", f.checked)
		}
	})
}

func TestStartFailureAndDetourShareOneProbe(t *testing.T) {
	for _, pass := range []bool{false, true} {
		for _, completed := range []bool{false, true} {
			t.Run(fmt.Sprintf("pass=%v/completed=%v", pass, completed), func(t *testing.T) {
				s, f := launcherHealthHubOn(t, newStorelessService)
				synctest.Test(t, func(t *testing.T) {
					ctx := context.Background()
					f.checks["l4/work"] = proto.LauncherCheck{OK: pass, Error: "probe failed"}
					release := make(chan struct{})
					f.onCheck = func(*fakeHub) { <-release }
					s.models().RecordStartFailure(ctx, "l4", "work", errors.New("start failed"))
					if completed {
						close(release)
						synctest.Wait()
					}
					done := make(chan bool, 1)
					go func() { _, _, moved := s.models().HealthDetour(ctx, Device{ID: "l4"}, "work"); done <- moved }()
					if !completed {
						synctest.Wait()
						s.models().HealthState().Mu.Lock()
						rc := s.models().HealthState().Recheck[models.HealthKey("l4", "work")]
						joined := rc != nil && rc.Waiters == 1
						s.models().HealthState().Mu.Unlock()
						if !joined {
							t.Fatal("detour did not join the start's reserved probe")
						}
						close(release)
					}
					moved := <-done
					synctest.Wait()
					if moved == pass {
						t.Fatalf("probe pass=%v, moved=%v", pass, moved)
					}
					if len(f.checked) != 1 {
						t.Fatalf("one failure ran %d probes: %v", len(f.checked), f.checked)
					}
					r := healthState(s, "l4", "work")
					if r.Source != models.HealthSourceCheck || (r.State == models.HealthOK) != pass {
						t.Fatalf("probe result not recorded before detour: %+v", r)
					}
				})
			})
		}
	}
}

// An older node sends only text. The new hub must retain its generic failure handling.
func TestUncodedStalledStartKeepsLegacyHealthHandling(t *testing.T) {
	s, f := launcherHealthHubOn(t, newStorelessService)
	synctest.Test(t, func(t *testing.T) {
		err := &rpc.Error{Message: "agent opened but its session was not identified"}
		if models.StartStalled(err) {
			t.Fatal("uncoded error classified by its text")
		}
		s.models().RecordStartFailure(context.Background(), "l4", "work", err)
		synctest.Wait()
		if len(f.checked) != 1 || !healthState(s, "l4", "work").Unusable() {
			t.Fatal("legacy failure handling changed")
		}
	})
}

// A start whose own wait ran out (the node's link stuck, taskStartTimeout spent) or was cancelled learned nothing of the
// launcher: no failing record, no follow-up probe, and a record already there stays as it was. A node's own timeout
// text still counts (TestLauncherHealthRoundAndDetour).
func TestStartWaitEndedSaysNothingOfTheLauncher(t *testing.T) {
	for name, err := range map[string]error{
		"deadline":         fmt.Errorf("session.start: %w", context.DeadlineExceeded),
		"canceled":         context.Canceled,
		"relayed deadline": &rpc.Error{Message: context.DeadlineExceeded.Error()},
		"relayed canceled": &rpc.Error{Message: context.Canceled.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			s, f := launcherHealthHubOn(t, newStorelessService)
			synctest.Test(t, func(t *testing.T) {
				ctx := context.Background()
				s.models().RecordStartFailure(ctx, "l4", "work", err)
				synctest.Wait()
				if r, ok := s.models().LauncherHealth(ctx, "l4", "work"); ok {
					t.Fatalf("an ended wait counted: %+v", r)
				}
				before := s.models().RecordHealth(ctx, "box", "work", models.HealthResult{Ok: true, Source: models.HealthSourceCheck})
				s.models().RecordStartFailure(ctx, "box", "work", err)
				synctest.Wait()
				if got := healthState(s, "box", "work"); !reflect.DeepEqual(got, before) {
					t.Fatalf("an ended wait changed the record: before %+v, after %+v", before, got)
				}
				if len(f.checked) != 0 {
					t.Fatalf("an ended wait was probed: %v", f.checked)
				}
			})
		})
	}
	if models.StartWaitEnded(&rpc.Error{Message: "session.start: context deadline exceeded"}) || models.StartWaitEnded(errors.New("session.start: context deadline exceeded")) {
		t.Fatal("a node's own timeout text taken for the hub's ended wait")
	}
}
