package dispatchguard

import (
	"context"
	"strconv"
	"strings"
	"sync"
)

// WakeBook keeps the current manager's per-Agent wake serialization and recovery budget. Its zero value is usable.
// The state is deliberately process-local: a manager restart starts a new budget and reconciles connected Agents.
type WakeBook struct {
	mu              sync.Mutex
	locks           map[string]*sync.Mutex
	recovery        map[string]map[string]wakeRecovery
	parkGenerations map[string]string
}

type wakeRecovery struct {
	attempts int
	done     bool
	err      error
}

func wakeKey(machine, session string) string { return machine + "\x00" + session }

// Lock serializes recovery and delivery for one Agent across task and send paths.
func (b *WakeBook) Lock(machine, session string) func() {
	key := wakeKey(machine, session)
	b.mu.Lock()
	if b.locks == nil {
		b.locks = map[string]*sync.Mutex{}
	}
	mu := b.locks[key]
	if mu == nil {
		mu = &sync.Mutex{}
		b.locks[key] = mu
	}
	b.mu.Unlock()
	mu.Lock()
	return mu.Unlock
}

// RememberPark ties later wake attempts to the park generation that asked for recovery.
func (b *WakeBook) RememberPark(machine, session, generation string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.parkGenerations == nil {
		b.parkGenerations = map[string]string{}
	}
	b.parkGenerations[wakeKey(machine, session)] = generation
}

// Generation returns the stable wake episode for the latest observed park.
func (b *WakeBook) Generation(machine, session string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.generationLocked(machine, session)
}

func (b *WakeBook) generationLocked(machine, session string) string {
	if generation := b.parkGenerations[wakeKey(machine, session)]; generation != "" {
		return "wake:" + generation
	}
	return "wake:manual"
}

// RetryGeneration keeps a successful episode stable, but gives a later explicit delivery one fresh three-attempt
// budget after terminal failure. The caller invokes this only for an actual wake send, not unrelated task updates.
func (b *WakeBook) RetryGeneration(machine, session string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := wakeKey(machine, session)
	generation := b.generationLocked(machine, session)
	state, ok := b.recovery[key][generation]
	if ok && state.done && state.err != nil {
		base := strings.Split(generation, ":retry")[0]
		for attempt := 2; ; attempt++ {
			next := base + ":retry" + strconv.Itoa(attempt)
			if _, exists := b.recovery[key][next]; !exists {
				generation = next
				if b.parkGenerations == nil {
					b.parkGenerations = map[string]string{}
				}
				b.parkGenerations[key] = strings.TrimPrefix(next, "wake:")
				break
			}
		}
	}
	return generation
}

// KnownPark reports whether this manager observed a park for the Agent. It keeps post-wake review states, where the
// ledger is no longer reviewParked, on the recovery path without gating unrelated Codex sends.
func (b *WakeBook) KnownPark(machine, session string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.parkGenerations[wakeKey(machine, session)]
	return ok
}

// State returns the attempts already made and whether this generation reached a terminal result.
func (b *WakeBook) State(machine, session, generation string) (attempts int, done bool, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	state, ok := b.recovery[wakeKey(machine, session)][generation]
	if !ok {
		return 0, false, nil
	}
	return state.attempts, state.done, state.err
}

// Save records one failed attempt or the terminal result for a wake generation.
func (b *WakeBook) Save(machine, session, generation string, attempts int, done bool, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := wakeKey(machine, session)
	if b.recovery == nil {
		b.recovery = map[string]map[string]wakeRecovery{}
	}
	byGeneration := b.recovery[key]
	if byGeneration == nil {
		byGeneration = map[string]wakeRecovery{}
		b.recovery[key] = byGeneration
	}
	byGeneration[generation] = wakeRecovery{attempts: attempts, done: done, err: err}
}

// WakeRequired decides whether an open task's send belongs to a park/structured-wake episode. knownPark covers the
// review already moved back to pending; paused covers a node whose goal metadata survived but manager state did not.
// A missing Goal alone must not gate ordinary Codex sends.
func WakeRequired(waiting, knownPark, goalPaused bool) bool {
	return waiting || knownPark || goalPaused
}

type wakeBypassKey struct{}

// WithWakeBypass keeps the goal-sync RPC itself out of the send barrier.
func WithWakeBypass(ctx context.Context) context.Context {
	return context.WithValue(ctx, wakeBypassKey{}, true)
}

// WakeBypassed reports whether this call is the recovery RPC rather than a wake delivery.
func WakeBypassed(ctx context.Context) bool {
	bypass, _ := ctx.Value(wakeBypassKey{}).(bool)
	return bypass
}
