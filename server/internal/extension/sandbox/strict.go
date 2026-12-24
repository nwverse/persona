package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/osproc/sandboxinit"
)

// ProbeStrict tests real namespaces/mounts and independent memory/CPU delegation,
// including cgroup v1. A working systemd bus or accepted unit properties is not proof.
var strictProbes sync.Map // executable -> once-only capability probe; starts verify their fresh scope again

type strictProbeResult struct {
	once sync.Once
	err  error
}

func ProbeStrict(self string) error {
	value, _ := strictProbes.LoadOrStore(self, &strictProbeResult{})
	result := value.(*strictProbeResult)
	result.once.Do(func() { result.err = probeStrict(self) })
	return result.err
}

// ResourceUnavailable distinguishes missing independent resource controls from
// missing namespaces. Only the former may use the development-only fallback.
type ResourceUnavailable struct{ Cause error }

func (e *ResourceUnavailable) Error() string {
	return "independent resource enforcement unavailable: " + e.Cause.Error()
}
func (e *ResourceUnavailable) Unwrap() error { return e.Cause }

func probeStrict(self string) error {
	if err := ProbeNamespaces(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	unit := fmt.Sprintf("persona-ext-probe-%d.scope", time.Now().UnixNano())
	out, err := exec.CommandContext(ctx, "systemd-run", "--user", "--scope", "--quiet", "--collect", "--unit", unit,
		"-p", "MemoryMax=128M", "-p", "MemorySwapMax=0", "-p", "CPUQuota=20%", "--", initProgram(self), RunCommand, "--resource-check", "128", "20", unit, "--", "/bin/true").CombinedOutput()
	if err != nil {
		return &ResourceUnavailable{Cause: errors.New(firstLine(out, err))}
	}
	return nil
}

// ProbeNamespaces verifies the unchanged filesystem/network boundary separately.
func ProbeNamespaces() error {
	s := Probe()
	if s.OS != "linux" || !s.Available() {
		return errors.New("independent Linux sandbox unavailable: " + s.Why)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "persona-strict-probe-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	hidden := filepath.Join(dir, "hidden")
	if err := os.WriteFile(hidden, []byte("private"), 0o600); err != nil {
		return err
	}
	ns, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		return err
	}
	args := []string{"--unshare-user", "--unshare-ipc", "--unshare-pid", "--unshare-net", "--unshare-uts", "--cap-drop", "ALL"}
	for _, d := range sandboxSystemDirs() {
		args = append(args, "--ro-bind-try", d, d)
	}
	args = append(args, "--ro-bind", "/proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp", "--remount-ro", "/", "--", "/bin/sh", "-c",
		`test ! -e "$1" && test "$(readlink /proc/self/ns/net)" != "$2" && ! touch /persona-probe-write`, "probe", hidden, ns)
	if out, err := exec.CommandContext(ctx, s.Bwrap, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("namespace/read-only enforcement unavailable: %s", firstLine(out, err))
	}
	return nil
}

// VerifyResources checks the fresh scope before running a validator.
func VerifyResources(memoryMB, cpuPercent int, unit string) error {
	return sandboxinit.VerifyResources(memoryMB, cpuPercent, unit)
}
