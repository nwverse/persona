package keepawake

import (
	"os"
	"os/exec"
	"strconv"
)

// holdCaffeinate runs one caffeinate -dimsu for secs; -w ties it to this node. nil: it did not start.
func holdCaffeinate(path string, secs int, ended func()) (release func()) {
	cmd := exec.Command(path, "-dimsu", "-t", strconv.Itoa(secs), "-w", strconv.Itoa(os.Getpid()))
	if err := cmd.Start(); err != nil {
		return nil
	}
	go func() {
		_ = cmd.Wait()
		ended()
	}()
	return func() { _ = cmd.Process.Kill() }
}
