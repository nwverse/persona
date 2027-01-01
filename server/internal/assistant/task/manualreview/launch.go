package manualreview

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/proto"
)

// Launches bridges the node start receipt and the durable reviewer link.
// A waiter always rechecks the link. A pending request alone grants no access.
type Launches struct {
	mu     sync.Mutex
	active map[*launch]bool
}

type launch struct {
	machine, session   string
	identified, linked chan struct{}
}

func (b *Launches) begin(machine string) *launch {
	f := &launch{machine: machine, identified: make(chan struct{}), linked: make(chan struct{})}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active == nil {
		b.active = make(map[*launch]bool)
	}
	b.active[f] = true
	return f
}

func (b *Launches) release(f *launch) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.active, f)
	close(f.linked)
}

// Wait snapshots only starts already in flight. A different session on the
// same machine is released as soon as the node identifies the new reviewer.
func (b *Launches) Wait(ctx context.Context, machine, session string, known func() bool) {
	b.mu.Lock()
	var pending []*launch
	for f := range b.active {
		if f.machine == machine {
			pending = append(pending, f)
		}
	}
	b.mu.Unlock()
	if len(pending) == 0 || known != nil && known() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for _, f := range pending {
		select {
		case <-ctx.Done():
			return
		case <-f.linked:
			continue
		case <-f.identified:
		}
		if f.session == session {
			select {
			case <-ctx.Done():
			case <-f.linked:
			}
			return
		}
	}
}

var errExistingSession = errors.New("review requires a new independent session")

// Launch closes only a fresh reviewer. An invalid node receipt naming a
// pre-existing author must never turn a binding refusal into an author stop.
func (h Host) Launch(ctx context.Context, pending *Launches, parent book.Todo, ref Ref, machine, cwd string, start func() (proto.Session, error)) error {
	f := pending.begin(machine)
	defer pending.release(f)
	started, err := start()
	f.session = started.SessionID
	close(f.identified)
	if f.session == "" {
		return errors.Join(err, errors.New("reviewer did not start"))
	}
	if parent.Supervision != nil && parent.Supervision.Supervisor == f.session {
		return errExistingSession
	}
	for _, a := range parent.Agents {
		if a.SessionID == f.session {
			return errExistingSession
		}
	}
	ref = ref.WithSession(machine, f.session)
	if err == nil && started.StartError != "" {
		err = fmt.Errorf("review start failed: %s", started.StartError)
	}
	if err == nil {
		err = h.Bind(ctx, ref, cwd, started.Agent)
	}
	if err != nil && !errors.Is(err, errExistingSession) {
		err = errors.Join(err, cleanup(ctx, h.runner, ref))
	}
	return err
}

func cleanup(ctx context.Context, runner codereview.RunnerHost, ref Ref) error {
	if runner == nil || ref.session == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	params := map[string]any{"session_id": ref.session}
	closeCtx, stop := context.WithTimeout(ctx, 5*time.Second)
	err := runner.Call(closeCtx, ref.machine, "session.close", params, nil)
	stop()
	if err != nil {
		if stopErr := runner.Call(ctx, ref.machine, "session.stop", params, nil); stopErr != nil {
			return fmt.Errorf("reviewer cleanup failed: %w", errors.Join(err, stopErr))
		}
	}
	runner.EndSessionCards(ref.machine, ref.session)
	return nil
}
