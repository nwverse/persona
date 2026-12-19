package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/herdr"
	classicherdr "github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// The classic-Herdr start/probe/environment mechanics live in
// agentexec/termhost/herdr (launcher.go, launcher_unix.go). This file keeps the
// Node-bound orchestration, the replaceable test seams and the package's
// historical symbol names as aliases/thin delegates so callers and white-box
// tests keep working. The Node owns the host registry, the start lock and the
// self-started socket; the extracted core owns probing, waiting, env/argv and
// the starter state machine.

type herdrRecycleFlight = herdr.RecycleFlight

type herdrStarter = herdr.Starter

// Timing vars stay package-level so tests can shorten them; the core reads the
// same defaults through the wait helper below.
var (
	herdrReadyWait = herdr.ReadyWait
	herdrDialWait  = herdr.DialWait
	herdrStartWait = herdr.StartWait
)

// launchHerdr starts herdr's server detached (herdrstart_unix.go / the Windows
// stub); tests replace it. findHerdr resolves the binary; dialHerdr connects.
var launchHerdr = launchHerdrServer
var findHerdr = herdrBinary
var dialHerdr = classicherdr.Dial

// Err identities are the core's sentinels so errors.Is keeps working.
var (
	errHerdrNotInstalled = herdr.ErrNotInstalled
	errHerdrBusy         = herdr.ErrBusy
)

// setHerdrAutostart is the hub's word (node.configure herdr_autostart).
func (n *Node) setHerdrAutostart(on bool) { n.hstart.SetAutostart(on) }

// herdrProbe distinguishes a live server, a definitively absent listener and an
// inconclusive probe under load; the dial seam is the node's replaceable var.
func herdrProbe(ctx context.Context, sock string) (running, known bool) {
	return herdr.Probe(ctx, sock, dialHerdr)
}

func isHerdrProbeInconclusive(parent, probe context.Context, err error) bool {
	return herdr.IsProbeInconclusive(parent, probe, err)
}

func herdrAlive(ctx context.Context, sock string) bool {
	running, _ := herdrProbe(ctx, sock)
	return running
}

// waitHerdr waits with the node-overridable readiness bound and dial seam.
func waitHerdr(ctx context.Context, sock string, exited <-chan error) error {
	return herdr.WaitForTimeout(ctx, sock, exited, herdrReadyWait, herdrAlive)
}

// herdrBinary resolves the herdr command: PATH hit, else the login shell's.
func herdrBinary(ctx context.Context, bin string) string {
	return herdr.Binary(ctx, bin, herdrBinaryDeps{})
}

var herdrServerKeep = herdr.ServerKeep

func personaHomeNames() []string { return herdr.PersonaHomeNames() }

func herdrServerEnv(environ []string, shell string, tools []string) []string {
	return herdr.ServerEnv(environ, shell, tools)
}

func withHerdrSession(env []string, session string) []string {
	return herdr.WithSession(env, session)
}

func herdrServerArgv(shell, bin string, env []string) []string {
	return herdr.ServerArgv(shell, bin, env, shellQuote)
}

func herdrMissingDetail(err, startErr error) string {
	return herdr.MissingDetail(err, startErr)
}

func sessionNote(session string) string { return herdr.SessionNote(session) }

// ensureHerdr starts herdr's server when the engine is classic herdr, starting
// it is on, and its socket does not answer.
func (n *Node) ensureHerdr(ctx context.Context, why string) error {
	if !n.hostEnabled(proto.EngineHerdr) {
		return nil
	}
	h, ok := n.hosts.Get(host.Herdr).(*herdrHost)
	if !ok || h.Client() == nil || n.hstart.AutostartOff() {
		return nil
	}
	return n.startOrInstallHerdr(ctx, h, why, n.hinstall.Auto())
}

// startHerdrServer is herdr.server.start: the user pressed Start.
func (n *Node) startHerdrServer(ctx context.Context) (map[string]any, error) {
	if !n.hostEnabled(proto.EngineHerdr) {
		return nil, fmt.Errorf("这台电脑没有启用 herdr 引擎")
	}
	h, ok := n.hosts.Get(host.Herdr).(*herdrHost)
	if !ok || h.Client() == nil {
		return nil, fmt.Errorf("这台电脑没有 herdr")
	}
	if err := n.startOrInstallHerdr(ctx, h, "the user asked for it", true); err != nil {
		return nil, err
	}
	return map[string]any{"running": herdrAlive(ctx, h.Client().Socket)}, nil
}

// startHerdr starts herdr's server unless it already answers or its probe timed
// out (busy), serialized by the starter lock and the config-dir flock.
func (n *Node) startHerdr(ctx context.Context, h *herdrHost, why string) error {
	sock := h.Client().Socket
	if running, known := herdrProbe(ctx, sock); running {
		return nil
	} else if !known {
		n.logf("herdr: probe timed out on %s (%s); leaving server alone", sock, why)
		return errHerdrBusy
	}
	n.hstart.Lock()
	defer n.hstart.Unlock()
	if running, known := herdrProbe(ctx, sock); running {
		return nil
	} else if !known {
		n.logf("herdr: probe timed out on %s (%s); leaving server alone", sock, why)
		return errHerdrBusy
	}
	dir := filepath.Dir(sock)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("herdr: %w", err)
	}
	unlock, err := lockHerdrDir(dir)
	if err != nil {
		return fmt.Errorf("herdr: lock %s: %w", dir, err)
	}
	defer unlock()
	if running, known := herdrProbe(ctx, sock); running {
		return nil
	} else if !known {
		n.logf("herdr: probe timed out on %s (%s); leaving server alone", sock, why)
		return errHerdrBusy
	}
	bin := findHerdr(ctx, h.Client().Bin)
	if bin == "" {
		n.logf("herdr: not running and not installed, not started (%s)", why)
		return errHerdrNotInstalled
	}
	n.logf("herdr: not running, starting its server (%s): %s%s", why, bin, sessionNote(h.Client().Session))
	start := time.Now()
	exited, err := launchHerdr(ctx, bin, sock)
	if err != nil {
		n.logf("herdr: could not start: %v", err)
		return err
	}
	if err := waitHerdr(ctx, sock, exited); err != nil {
		n.logf("herdr: started but not ready: %v", err)
		return err
	}
	n.logf("herdr: server running after %s", time.Since(start).Round(10*time.Millisecond))
	n.hstart.SetStartedSocketLocked(sock)
	return nil
}

// herdrAtStart starts herdr's server once the node serves, after a reboot where
// nothing else did, waiting for the hub's autostart word.
func (n *Node) herdrAtStart(ctx context.Context) {
	select {
	case <-n.hstart.SaidCh():
	case <-time.After(herdrStartWait):
	case <-ctx.Done():
		return
	}
	if err := n.ensureHerdr(ctx, "node started"); err != nil && !errors.Is(err, errHerdrNotInstalled) &&
		!errors.Is(err, errHerdrInstalling) {
		n.logf("herdr: not started at node start: %v", err)
	}
}

// StopUnusedHerdr stops the self-started server when nothing is open in it.
func (n *Node) StopUnusedHerdr(ctx context.Context) {
	n.hstart.Lock()
	defer n.hstart.Unlock()
	sock := n.hstart.StartedSocketLocked()
	if sock == "" {
		return
	}
	c := &classicherdr.Client{Bin: "herdr", Socket: sock}
	panes, err := c.PaneCount(ctx)
	switch {
	case err != nil:
		n.logf("herdr: the server this node started (%s) did not say what is open in it, left running: %v", sock, err)
		return
	case panes > 0:
		n.logf("herdr: the server this node started (%s) has %d panes, left running", sock, panes)
		return
	}
	if err := c.ServerStop(ctx); err != nil {
		n.logf("herdr: could not stop the unused server this node started (%s): %v", sock, err)
		return
	}
	n.hstart.SetStartedSocketLocked("")
	n.logf("herdr: stopped the server this node started (%s): nothing was open in it", sock)
}
