package models

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// successorRecheckRig is a box whose claude launcher just failed to start: launchers.check answers the first free
// checks at once and the others once release is closed, ok or with failure, and probes counts the checks.
type successorRecheckRig struct {
	c       *Component
	probes  atomic.Int32
	free    int32
	release chan struct{}
	delay   time.Duration // instead of release, when set: each check takes this long
	failure string
}

func newSuccessorRecheckRig(t *testing.T, failure string) *successorRecheckRig {
	t.Helper()
	c, h := newRoleLaunchComponent(t)
	r := &successorRecheckRig{c: c, release: make(chan struct{}), failure: failure}
	hello := assistantwire.Hello{Locale: string(i18n.En)}
	hello.Agents.LauncherHealth.Enabled = new(true)
	h.SetHello(hello)
	launchers := []proto.Launcher{{Name: "claude", Agent: "claude", Source: "zshrc"}, {Name: "codex", Agent: "codex", Source: "zshrc"}}
	h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		switch method {
		case assistantwire.DeviceLaunchersList:
			return map[string]any{"launchers": launchers}, nil
		case assistantwire.DeviceLaunchersCheck:
			if n := r.probes.Add(1); r.delay > 0 {
				time.Sleep(r.delay)
			} else if n > r.free {
				<-r.release
			}
			if r.failure != "" {
				return proto.LauncherCheck{Agent: "claude", Error: r.failure}, nil
			}
			return proto.LauncherCheck{OK: true, Agent: "claude", Model: "m", Answer: "ok"}, nil
		}
		return nil, assistantwire.ErrNoDevice
	})
	return r
}

func (r *successorRecheckRig) startFailed(ctx context.Context) {
	r.c.RecordStartFailure(ctx, "box", "claude", errors.New("the node could not start the agent"))
}

func (r *successorRecheckRig) successor(ctx context.Context) error {
	last := proto.Session{MachineID: "box", SessionID: "old", Agent: "claude", Launcher: "claude", Cwd: "/code/app"}
	got, _, err := r.c.ResolveTaskSuccessor(ctx, assistantwire.Device{ID: "box", Name: "box", Online: true, Reachable: true},
		last, "todo", "", nil, "", "", nil)
	if err == nil && got.Runtime != "claude" {
		return errors.New("resolved another runtime: " + got.Runtime)
	}
	return err
}

// The message right after a failed start waits for the start's recheck and, when it passes, starts the same launcher
// with one probe in all.
func TestSuccessorAfterFailedStartJoinsTheRecheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newSuccessorRecheckRig(t, "")
		r.startFailed(t.Context())
		done := make(chan error, 1)
		go func() { done <- r.successor(t.Context()) }()
		synctest.Wait()
		close(r.release)
		if err := <-done; err != nil {
			t.Fatalf("the message after a failed start that rechecked well: %v", err)
		}
		if n := r.probes.Load(); n != 1 {
			t.Fatalf("probes = %d, want the start's one recheck", n)
		}
	})
}

// A recheck that finds the launcher broken still refuses the message, with the reason the channel is unavailable.
func TestSuccessorAfterFailedStartRefusesWhenTheRecheckFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newSuccessorRecheckRig(t, "API Error: 400 Bare Claude model name cannot be routed")
		r.startFailed(t.Context())
		done := make(chan error, 1)
		go func() { done <- r.successor(t.Context()) }()
		synctest.Wait()
		close(r.release)
		err := <-done
		refusal, ok := errors.AsType[*assistantwire.LaunchRefusalError](err)
		if !ok || refusal.Code != assistantwire.LaunchFailChannelUnavailable || !strings.Contains(refusal.Message, "currently unavailable") {
			t.Fatalf("refusal after a failed recheck = %v", err)
		}
		if n := r.probes.Load(); n != 1 {
			t.Fatalf("probes = %d, want 1", n)
		}
	})
}

// A second failed start inside the recheck throttle starts no recheck of its own; the three messages after it share one
// new recheck and all follow its result.
func TestSuccessorMessagesShareOneRecheckAfterASecondFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newSuccessorRecheckRig(t, "")
		r.free = 1 // the first failure's recheck passes at once
		r.startFailed(t.Context())
		synctest.Wait()
		time.Sleep(5 * time.Second)
		r.startFailed(t.Context()) // within HealthRecheckThrottle of the first: no recheck of its own
		synctest.Wait()
		if n := r.probes.Load(); n != 1 {
			t.Fatalf("probes after the second failure = %d, want 1", n)
		}
		var wg sync.WaitGroup
		errs := make([]error, 3)
		for i := range errs {
			wg.Go(func() { errs[i] = r.successor(t.Context()) })
		}
		synctest.Wait()
		close(r.release)
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("message %d: %v", i, err)
			}
		}
		if n := r.probes.Load(); n != 2 {
			t.Fatalf("probes = %d, want one more for the three messages", n)
		}
	})
}

// A recheck that outlasts SuccessorRecheckWait refuses the message with words saying the start is being rechecked;
// the recheck runs on, and the next message has its result.
func TestSuccessorRecheckPastTheWaitRefusesThenTheNextMessageStarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newSuccessorRecheckRig(t, "")
		r.startFailed(t.Context())
		err := r.successor(t.Context())
		refusal, ok := errors.AsType[*assistantwire.LaunchRefusalError](err)
		if !ok || !strings.Contains(refusal.Message, "is being rechecked") {
			t.Fatalf("refusal while the recheck runs past the wait = %v", err)
		}
		close(r.release)
		synctest.Wait()
		if err := r.successor(t.Context()); err != nil {
			t.Fatalf("the next message after the recheck passed: %v", err)
		}
		if n := r.probes.Load(); n != 1 {
			t.Fatalf("probes = %d, want 1", n)
		}
	})
}

// Whatever the recheck answers and however long it takes, the messages waiting behind a failed start share its one
// probe: a pass inside SuccessorRecheckWait starts each of them, a failure refuses each as unavailable, and a recheck
// that outlasts the wait refuses each as being rechecked, after which the next message follows its result. Each case
// runs in a bubble of its own (rapid may not run inside one) and returns what went wrong, so rapid can shrink it.
func TestSuccessorRecheckProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		messages := rapid.IntRange(1, 4).Draw(rt, "messages")
		fail := rapid.Bool().Draw(rt, "fail")
		late := rapid.Bool().Draw(rt, "late")
		var problem string
		synctest.Test(t, func(t *testing.T) { problem = successorRecheckCase(t, messages, fail, late) })
		if problem != "" {
			rt.Fatal(problem)
		}
	})
}

func successorRecheckCase(t *testing.T, messages int, fail, late bool) string {
	r := newSuccessorRecheckRig(t, "")
	if fail {
		r.failure = "API Error: 400 Bare Claude model name cannot be routed"
	}
	r.delay = SuccessorRecheckWait / 2
	if late {
		r.delay = SuccessorRecheckWait * 2
	}
	defer func() { time.Sleep(r.delay); synctest.Wait() }() // a recheck still running ends inside the bubble
	r.startFailed(t.Context())
	errs := make([]error, messages)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { errs[i] = r.successor(t.Context()) })
	}
	wg.Wait()
	if n := r.probes.Load(); n != 1 {
		return fmt.Sprintf("probes while %d messages waited = %d, want 1", messages, n)
	}
	for i, err := range errs {
		refusal, refused := errors.AsType[*assistantwire.LaunchRefusalError](err)
		switch {
		case late:
			if !refused || !strings.Contains(refusal.Message, "is being rechecked") {
				return fmt.Sprintf("message %d past the wait: %v", i, err)
			}
		case fail:
			if !refused || !strings.Contains(refusal.Message, "currently unavailable") {
				return fmt.Sprintf("message %d after a failed recheck: %v", i, err)
			}
		case err != nil:
			return fmt.Sprintf("message %d after a passed recheck: %v", i, err)
		}
	}
	if !late {
		return ""
	}
	time.Sleep(r.delay) // the recheck finishes for the next message
	synctest.Wait()
	err := r.successor(t.Context())
	refusal, refused := errors.AsType[*assistantwire.LaunchRefusalError](err)
	if fail && (!refused || !strings.Contains(refusal.Message, "currently unavailable")) || !fail && err != nil {
		return fmt.Sprintf("the next message after a recheck that failed=%v: %v", fail, err)
	}
	if n := r.probes.Load(); n != 1 {
		return fmt.Sprintf("probes after the next message = %d, want the one recheck", n)
	}
	return ""
}
