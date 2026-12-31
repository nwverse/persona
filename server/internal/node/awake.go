package node

// The node core's side of keeping this computer awake (machineops/keepawake holds it while it is operated or watched),
// and the Mac-only holds: idle sleep while the node runs, no auto-lock, and locking.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/machineops/keepawake"
)

var caffeinatePath = "/usr/bin/caffeinate"

var pmsetPath = "/usr/bin/pmset"

// StartIdleSleepHold keeps the system awake while the opted-in Mac's resident node runs.
// The assertion leaves display sleep and locking to macOS. Stop waits for caffeinate to exit,
// including before an in-place node update that would otherwise leave caffeinate watching the same PID.
func StartIdleSleepHold(ctx context.Context, logger *log.Logger) (stop func()) {
	if installOS != "darwin" || os.Getenv("PERSONA_NODE_PREVENT_IDLE_SLEEP") != "1" {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		const retry = 30 * time.Second
		pid := strconv.Itoa(os.Getpid())
		for ctx.Err() == nil {
			err := exec.CommandContext(ctx, caffeinatePath, "-i", "-w", pid).Run()
			if ctx.Err() != nil {
				return
			}
			logger.Printf("idle sleep hold ended unexpectedly (%v); retrying in %s", err, retry)
			select {
			case <-ctx.Done():
				return
			case <-time.After(retry):
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// lockScreen puts the display to sleep now (pmset displaysleepnow): with macOS asking for the password once the
// display sleeps (the default), the Mac locks. The operations' hold goes first; a screen still watched keeps its own
// (the Mac is locked behind it all the same).
func lockScreen(ctx context.Context) error {
	if installOS != "darwin" {
		return errors.New("只有 Mac 能锁上")
	}
	awake.Forget()
	if out, err := exec.CommandContext(ctx, pmsetPath, "displaysleepnow").CombinedOutput(); err != nil {
		return fmt.Errorf("没锁上：%s", strings.TrimSpace(string(out)))
	}
	return nil
}

// awake is held for 10 minutes past the last operation and for as long as the live screen has a viewer.
var awake = keepawake.New(installOS, caffeinatePath, 10*time.Minute)

// watchedConn is the live screen's connection (port.dial of 5900 with keep_awake): closing it ends the watch.
type watchedConn struct {
	net.Conn
	done func()
}

func (c *watchedConn) Close() error {
	c.done()
	return c.Conn.Close()
}

// noLockFor: how long "Don't auto-lock while the extension is on" holds without the hub saying so again (it does every few minutes,
// computer.nolock), so the Mac goes back to locking by itself that long after the hub is gone.
var noLockFor = 30 * time.Minute

// lockHold is caffeinate -dims for noLockFor (no -u: a display already off stays off), renewed by each computer.nolock
// with on, let go with off.
type lockHold struct {
	mu   sync.Mutex
	proc *exec.Cmd
}

var noLock lockHold

func (l *lockHold) set(on bool) {
	if installOS != "darwin" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	old := l.proc
	l.proc = nil
	if on {
		cmd := exec.Command(caffeinatePath, "-dims", "-t", strconv.Itoa(int(noLockFor/time.Second)), "-w", strconv.Itoa(os.Getpid()))
		if cmd.Start() == nil {
			l.proc = cmd
			go func() {
				_ = cmd.Wait()
				l.mu.Lock()
				if l.proc == cmd {
					l.proc = nil
				}
				l.mu.Unlock()
			}()
		}
	}
	if old != nil && old.Process != nil {
		_ = old.Process.Kill()
	}
}

func (l *lockHold) held() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.proc != nil
}
