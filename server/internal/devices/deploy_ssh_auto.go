package devices

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// Updates over ssh or tailcat of a node with no update RPC: the node the hub starts as `personad node --stdio`
// (#24458, #23086). Such a node ends with its connection, so the restart that brings it onto a new build stops the
// conversations it runs headless. Terminal Agents are other processes and keep running.
//
// An automatic update (Devices.updateNodes, Machine.updateOnConnect) therefore waits, as the update RPC path does
// (waitNodeIdle), until the node says a restart would cut nothing: before the transfer, and again after the install,
// right before the reconnect that restarts it. It waits in the waiting_idle phase without pausing headless turns
// (no update_handoff), for as long as the node stays busy. A manual Redeploy never waits, and one started while an
// automatic update waits takes it over (startDeployOf). A wait that ends because the machine went away, automatic
// updates were turned off or the hub's version changed is deferred: nothing is installed and no outcome is kept, so the
// next connection or fleet update tries again.
//
// Both kinds roll back: when the node does not come back after the install (the machine stays offline for deployWait),
// the build it had is put back from <remote_bin>.prev over ssh, but only while the installed file still answers
// `version` with the build this deploy installed, and the machine is reconnected.

// errUpdateDeferred: an automatic update stopped waiting for idle before it installed anything.
var errUpdateDeferred = errors.New("automatic update deferred")

// errIdleWaitOver ends a wait for idle as if the node were idle: a manual Redeploy took the update over.
var errIdleWaitOver = errors.New("the wait for idle is over")

// autoWaitGoesOn says whether an automatic update waiting for idle before its transfer should keep waiting: nil, or
// errIdleWaitOver (taken over by a Redeploy), or errUpdateDeferred with why it stops.
func (m *Machine) autoWaitGoesOn(target string) error {
	m.mu.Lock()
	waiting, online := m.deployAutoWait, m.online
	m.mu.Unlock()
	if !waiting {
		return errIdleWaitOver
	}
	cfg := m.d.config()
	switch {
	case !online:
		return errors.Join(errUpdateDeferred, errors.New("the computer went offline"))
	case !cfg.AutoUpdateNodes:
		return errors.Join(errUpdateDeferred, errAutoNodeUpdatesDisabled)
	case cfg.HubVersion != target:
		return errors.Join(errUpdateDeferred, errors.New("the hub's version changed"))
	}
	return nil
}

// waitIdleBeforeTransfer holds an automatic update in waiting_idle until the node is idle (nil), a Redeploy took it
// over (nil), or it is deferred (errUpdateDeferred). A look that fails while the machine is still there is repeated.
func (m *Machine) waitIdleBeforeTransfer(ctx context.Context, target string) error {
	return m.waitIdleWhile(ctx, m.heldWhenAskedAgain(func() error { return m.autoWaitGoesOn(target) }))
}

// heldWhenAskedAgain wraps goesOn, which a wait asks before every look: asked again, the last look found the node busy
// (or failed), so the machine is marked held and the fleet update goes on to the others (Devices.updateNodes).
func (m *Machine) heldWhenAskedAgain(goesOn func() error) func() error {
	looks := 0
	return func() error {
		if looks++; looks > 1 {
			m.mu.Lock()
			m.deployIdleHeld = m.deploying
			m.mu.Unlock()
		}
		return goesOn()
	}
}

// waitIdleBeforeRestart is the second look of an automatic update, after the install and before the reconnect that
// restarts the node (shown as waiting_idle again, then restarting). The new build is in place by then, and the next
// connection runs it whatever happens, so nothing defers here: a machine gone, automatic updates turned off, a node
// that does not answer or a Redeploy all end the wait and the update finishes.
func (m *Machine) waitIdleBeforeRestart(ctx context.Context) {
	m.setDeployPhaseIf(func() bool { return m.deployAutoWait }, "waiting_idle")
	_ = m.waitIdleWhile(ctx, m.heldWhenAskedAgain(func() error {
		m.mu.Lock()
		goOn := m.deployAutoWait && m.online
		m.mu.Unlock()
		if !goOn || !m.d.config().AutoUpdateNodes {
			return errIdleWaitOver
		}
		return nil
	}))
	m.setDeployPhaseIf(func() bool { m.deployIdleHeld = false; return true }, "restarting")
}

// setDeployPhaseIf shows phase on the machine's card while a deploy runs and when (asked under m.mu) holds.
func (m *Machine) setDeployPhaseIf(when func() bool, phase string) {
	m.mu.Lock()
	set := m.deploying && when()
	if set {
		m.deployPhase = phase
	}
	m.mu.Unlock()
	if set {
		m.d.changed()
	}
}

// maxFailedLooks is how many looks at the node may fail in one wait for idle before the wait gives up: the first
// wait defers the update, the second goes on with it.
const maxFailedLooks = 5

func (m *Machine) waitIdleWhile(ctx context.Context, goesOn func() error) error {
	for failed := 1; ; failed++ {
		err := m.waitNodeIdleWhile(ctx, time.Time{}, goesOn)
		switch {
		case err == nil, ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, errUpdateDeferred):
			return err
		case failed >= maxFailedLooks:
			return errors.Join(errUpdateDeferred, fmt.Errorf("the node did not say whether it is busy: %w", err))
		}
		// The look itself failed (a slow answer, a connection that is being replaced): ask again while it goes on.
		m.d.logf("[%s] update: %v; asking again", m.cfg.ID, err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(m.deployRetry):
		}
	}
}

// takeOverAutoUpdateLocked lets a manual Redeploy started while an automatic update waits for idle go on at once.
// Caller holds m.mu.
func (m *Machine) takeOverAutoUpdateLocked() {
	if m.deployAutoWait {
		m.deployAutoWait = false
		if m.deployPhase == "waiting_idle" {
			m.deployPhase = "transferring"
		}
	}
}

// rollbackExitNoPrev and rollbackExitReplaced are the rollback script's exits when it leaves the installed file:
// there is no .prev, or the file is not the build this deploy installed (another deploy replaced it since).
const (
	rollbackExitNoPrev   = 6
	rollbackExitReplaced = 7
)

// rollbackScript puts <bin>.prev back over bin when bin still answers `version` with target, and prints the build
// put back. It resolves bin as deployScript does.
func rollbackScript(bin, target string) string {
	return posixCommand("set -e; " + resolveDeployTarget(bin) +
		`if [ ! -f "$b.prev" ]; then echo "no $b.prev to put back" >&2; exit ` + strconv.Itoa(rollbackExitNoPrev) + `; fi; ` +
		`v=$("$b" version 2>/dev/null | head -n 1) || v=; ` +
		`if [ "$v" != ` + shellQuote(target) + ` ]; then echo "$b is not the build this deploy installed ($v): leaving it" >&2; exit ` +
		strconv.Itoa(rollbackExitReplaced) + `; fi; ` +
		`mv -f "$b.prev" "$b"; "$b" version 2>/dev/null | head -n 1 || true`)
}

// rollbackWait bounds the rollback's ssh. A variable so tests shorten it.
var rollbackWait = 60 * time.Second

// rollBackMissedReturn puts the previous build back when the node did not come back after an ssh install: only when
// the wait ended with the machine offline (a node back on another build is not this case), and only over ssh. It
// says whether it did; then the machine is reconnected onto the build put back.
func (m *Machine) rollBackMissedReturn(ctx context.Context, host, remote, target string) bool {
	m.mu.Lock()
	online := m.online
	m.mu.Unlock()
	if online || ctx.Err() != nil {
		return false
	}
	rctx, cancel := context.WithTimeout(ctx, rollbackWait)
	defer cancel()
	out, err := exec.CommandContext(rctx, "ssh", sshArgs(host, rollbackScript(remote, target))...).CombinedOutput()
	said := strings.TrimSpace(string(out))
	if err != nil {
		m.d.logf("[%s] rollback of %s to %s.prev not done: %v %s", m.cfg.ID, remote, remote, err, said)
		return false
	}
	m.d.logf("[%s] node did not come back on %s: put %s back from .prev (%s)", m.cfg.ID, target, remote, said)
	m.reconnect()
	return true
}

// rolledBackErr is the outcome of a deploy rolled back by rollBackMissedReturn.
func rolledBackErr(missed error) error {
	return explain(i18n.Err("devices-deploy.put_back_prev", i18n.Args{"wait": waitText(i18n.Default, deployWait)}), missed)
}
