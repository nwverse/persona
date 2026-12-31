package keepawake

import (
	"io"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"
)

// inhibitAnswer is how long systemd-inhibit may take to get its lock from logind.
const inhibitAnswer = 5 * time.Second

// holdInhibit keeps a systemd-inhibit lock until released. logind refuses a block "sleep" lock to a process outside a login
// session (a node run as a service), so the idle lock alone is asked for next. It asks in the background: a slow
// logind must not delay the screen's connection. nil: a program it needs is not there; refused: ended.
func holdInhibit(ended func()) (release func()) {
	path, err := exec.LookPath("systemd-inhibit")
	if err != nil {
		return nil
	}
	for _, needed := range []string{"sh", "cat"} {
		if _, err := exec.LookPath(needed); err != nil {
			return nil
		}
	}
	stop := make(chan struct{})
	go func() {
		defer ended()
		for _, what := range []string{"idle:sleep", "idle"} {
			select {
			case <-stop:
				return
			default:
			}
			if inhibit(path, what, stop) {
				return
			}
		}
	}()
	return sync.OnceFunc(func() { close(stop) })
}

// inhibit runs one systemd-inhibit around a cat of our pipe until it ends: closing the pipe, which also happens however
// this node exits, ends cat and with it the lock. The line echoed first says the lock was granted; false: it was not.
// A request still unanswered at stop is abandoned.
func inhibit(path, what string, stop <-chan struct{}) (granted bool) {
	cmd := exec.Command(path, "--what="+what, "--who=Persona", "--why=Screen in use", "--mode=block",
		"sh", "-c", "echo; exec cat >/dev/null")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return false
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return false
	}
	if err := cmd.Start(); err != nil {
		return false
	}
	var answered atomic.Bool
	exited := make(chan struct{})
	defer close(exited)
	go func() {
		select {
		case <-stop:
			_ = stdin.Close()
			if !answered.Load() {
				_ = cmd.Process.Kill()
			}
		case <-exited:
		}
	}()
	giveUp := time.AfterFunc(inhibitAnswer, func() { _ = cmd.Process.Kill() })
	_, err = io.ReadFull(stdout, make([]byte, 1))
	giveUp.Stop()
	if err == nil {
		answered.Store(true)
	}
	_ = cmd.Wait()
	return err == nil
}
