//go:build darwin

package portscan

import (
	"context"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// lsof exits 1 when a pid it was given is gone or a zombie (an agent's short command that exited between ps and
// lsof); the others' listeners are still found (#541).
func TestLsofListenersWithAGonePid(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	reaped := exec.Command("true")
	if err := reaped.Run(); err != nil {
		t.Fatal(err)
	}
	zombie := exec.Command("true")
	if err := zombie.Start(); err != nil {
		t.Fatal(err)
	}
	defer zombie.Wait()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for deadline := time.Now().Add(5 * time.Second); ; <-tick.C {
		out, _ := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(zombie.Process.Pid)).Output()
		if strings.HasPrefix(strings.TrimSpace(string(out)), "Z") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d is not a zombie: %q", zombie.Process.Pid, out)
		}
	}
	ls, err := LsofListeners(context.Background(), []int{os.Getpid(), zombie.Process.Pid, reaped.Process.Pid})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(ls, func(l Listener) bool { return l.pid == os.Getpid() && l.port == port }) {
		t.Fatalf("port %d not found in %+v", port, ls)
	}
}
