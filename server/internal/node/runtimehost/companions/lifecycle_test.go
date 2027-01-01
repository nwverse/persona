package companions

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/sessionhost"
	"pgregory.net/rapid"
)

// Hold either the initial generation snapshot or the supervisor's next read.
// Attachment always fails, so a second attempt can verify that the adoption
// channel is available without manufacturing a runner.
type generation struct {
	Runners
	snapshot         sessionhost.Hosted
	block            int32
	entered, release chan struct{}
	calls, attaches  atomic.Int32
}

func pendingGeneration(t *testing.T, block int32) *generation {
	raw, err := (agy.CompanionState{Instance: "inherited", AgyBin: "/bin/agy", Socket: "runtime.sock"}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	return &generation{snapshot: sessionhost.Hosted{Runtime: agy.CompanionRuntime, Conv: "agyc-from-slot", AdapterBlob: raw, ChildPID: 123}, block: block, entered: make(chan struct{}), release: make(chan struct{})}
}

func (g *generation) Pending() ([]sessionhost.Hosted, bool) {
	if g.calls.Add(1) == g.block {
		close(g.entered)
		<-g.release
	}
	return []sessionhost.Hosted{g.snapshot}, true
}

func (g *generation) Attach(sessionhost.Hosted, *noderunner.Client, runnerproto.Metadata) (*assistant.Runner, error) {
	g.attaches.Add(1)
	return nil, errors.New("stream unavailable")
}

func testAgyToggle(t *testing.T, block int32) {
	f := newFixture(t, "runtime.sock")
	g := pendingGeneration(t, block)
	f.run.runners = g
	begin := func(on bool) <-chan struct{} {
		done := make(chan struct{})
		go func() { defer close(done); f.agy.enable(on) }()
		return done
	}
	await := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatal("lifecycle transition did not finish")
		}
	}
	first := begin(true)
	await(g.entered)
	stopped := begin(false)
	select {
	case <-stopped:
		close(g.release)
		t.Fatal("stop passed a blocked generation")
	case <-time.After(35 * time.Millisecond):
	}
	var restarted <-chan struct{}
	if block == 2 {
		restarted = begin(true)
		select {
		case <-restarted:
			close(g.release)
			t.Fatal("restart passed a blocked stop")
		case <-time.After(35 * time.Millisecond):
		}
	}
	close(g.release)
	await(first)
	await(stopped)
	if restarted == nil {
		restarted = begin(true)
	}
	await(restarted)
	defer f.agy.enable(false)
	if at := f.AgyStatus(); at.Instance() != "inherited" || at.PID() != 123 || at.Expected() != "agyc-from-slot" {
		t.Fatalf("missing restarted generation: %+v", at)
	}
	for i := int32(1); i <= 2; i++ {
		if err := f.Adopt(g.snapshot, agy.CompanionState{Instance: "inherited"}, nil, runnerproto.Metadata{}); err == nil || g.attaches.Load() != i {
			t.Fatalf("failed attachment occupied the channel: %v", err)
		}
	}
	await(begin(false))
	if err := f.Adopt(g.snapshot, agy.CompanionState{}, nil, runnerproto.Metadata{}); err == nil || g.attaches.Load() != 2 {
		t.Fatalf("stopped bridge accepted a stream: %v", err)
	}
	if at := f.AgyStatus(); at.Instance() != "" || at.Expected() != "" || at.PID() != 0 {
		t.Fatalf("stopped bridge still owns a generation: %+v", at)
	}
}

func TestSetAgyBridgeStartConcurrentStopAndRestart(t *testing.T)   { testAgyToggle(t, 1) }
func TestSetAgyBridgeStopDoesNotWipeRestartedAdopted(t *testing.T) { testAgyToggle(t, 2) }

func configureLaunches(f *fixture, launch func(context.Context)) {
	for _, b := range []*cliBridge{f.kiro, f.opencode} {
		b.findBin = func() string { return "/bin/cli" }
		b.command = func(ctx context.Context, _ Run, _, _ string) (*exec.Cmd, error) { launch(ctx); return nil, ctx.Err() }
	}
	f.desktop.platform = "linux"
	f.desktop.startSettle = 0
	f.desktop.find = func() (agy.DesktopBridgeHub, bool) { return agy.DesktopBridgeHub{PID: 123, HTTPPort: 9999}, true }
	f.desktop.command = func(ctx context.Context, _ Run, _ agy.DesktopBridgeHub, _ string) (*exec.Cmd, error) {
		launch(ctx)
		return nil, ctx.Err()
	}
}

func TestBridgeLifecycleConcurrentStopAndToggle(t *testing.T) {
	t.Setenv("PERSONA_BUILTIN_OPENCODE", "")
	t.Setenv("PERSONA_BUILTIN_KIRO", "")
	for _, id := range []string{"kiro", "opencode", desktopID} {
		t.Run(id, func(t *testing.T) {
			f := newFixture(t, "runtime.sock")
			b := map[string]bridge{"kiro": f.kiro, "opencode": f.opencode, desktopID: f.desktop}[id]
			launched, stopping := make(chan struct{}, 2), make(chan struct{}, 2)
			release := make(chan struct{})
			configureLaunches(f, func(ctx context.Context) {
				launched <- struct{}{}
				<-ctx.Done()
				stopping <- struct{}{}
				<-release
			})
			b.enable(true)
			<-launched
			stop := make(chan struct{})
			go func() { defer close(stop); b.enable(false) }()
			<-stopping
			next := make(chan struct{})
			go func() { defer close(next); b.enable(true) }()
			select {
			case <-next:
				close(release)
				t.Fatal("restart overlapped a stopping child")
			case <-time.After(40 * time.Millisecond):
			}
			close(release)
			<-stop
			<-next
			select {
			case <-launched:
			case <-time.After(3 * time.Second):
				t.Fatal("restart lost")
			}
			b.enable(false)
			select {
			case <-stopping:
			default:
				t.Fatal("restarted child lost")
			}
		})
	}
}

func TestCompanionLifecycleRapid(t *testing.T) {
	t.Setenv("PERSONA_BUILTIN_OPENCODE", "")
	t.Setenv("PERSONA_BUILTIN_KIRO", "")
	rapid.Check(t, func(rt *rapid.T) {
		f := newFixture(t, "runtime.sock")
		f.run.runners = pendingGeneration(t, 0)
		var live, starts atomic.Int32
		started := make(chan struct{}, 8)
		configureLaunches(f, func(ctx context.Context) {
			live.Add(1)
			starts.Add(1)
			started <- struct{}{}
			<-ctx.Done()
			live.Add(-1)
		})
		var active [4]bool
		var total int32
		for step := range rapid.IntRange(15, 45).Draw(rt, "steps") {
			index := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("bridge%d", step))
			on := rapid.Bool().Draw(rt, fmt.Sprintf("enable%d", step))
			newLaunch := index != 0 && on && !active[index]
			if newLaunch {
				total++
			}
			active[index] = on
			f.order[index].enable(on)
			if newLaunch {
				select {
				case <-started:
				case <-time.After(time.Second):
					rt.Fatal("missed launch")
				}
			}
			var want int32
			for _, running := range active[1:] {
				if running {
					want++
				}
			}
			if got := f.AgyStatus().Expected(); (got != "") != active[0] || live.Load() != want || starts.Load() != total {
				rt.Fatalf("step %d, pending %q, alive %d/%d, launches %d/%d", step, got, live.Load(), want, starts.Load(), total)
			}
		}
		for _, b := range f.order {
			b.enable(false)
		}
		if live.Load() != 0 || f.AgyStatus().Expected() != "" {
			rt.Fatal("shutdown leaked a generation")
		}
	})
}
