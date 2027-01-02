package sandbox

import (
	"runtime"
	"strings"
	"testing"
)

func TestPreviewUsesEmptyMountsAndNoLiveBroker(t *testing.T) {
	dir := t.TempDir()
	plan := Plan{ID: "sample", Pkg: "/package", Self: "/program", Data: "/persistent-data", Run: "/persistent-run", ProxySocket: "/persistent-run/live.sock", AllowedSockets: []string{"/api.sock"}}
	if PreviewWrapper(Support{}, plan) != nil {
		t.Fatal("missing OS sandbox accepted")
	}
	wrap := PreviewWrapper(Support{OS: runtime.GOOS, Bwrap: "bwrap", SandboxExec: true}, plan)
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		if wrap != nil {
			t.Fatal("unsupported host accepted")
		}
		return
	}
	_, args, env, err := wrap(dir, "/package/run", nil)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(append(args, env...), " ")
	if !strings.Contains(joined, dir) || strings.Contains(joined, "persistent-") || strings.Contains(joined, "/api.sock") {
		t.Fatal("preview used live mounts")
	}
	if runtime.GOOS == "linux" && (!strings.Contains(joined, "--unshare-net") || !strings.Contains(joined, "--remount-ro /") || strings.Contains(joined, "--bind ") || strings.Contains(joined, "--proxy-socket")) {
		t.Fatal("preview can reach a writable mount or broker")
	}
}

func TestDarwinPreviewHasNoLoopbackOrWriteGrant(t *testing.T) {
	dir := t.TempDir()
	plan := Plan{Data: dir, Run: dir, Pkg: "/package", Command: "/package/run", preview: true}
	_, args, _ := Darwin(plan)
	if !strings.Contains(args[1], "(deny network*)") || strings.Contains(args[1], "(allow network") || strings.Contains(args[1], "(allow file-write") {
		t.Fatal(args[1])
	}
	plan.preview = false
	_, args, _ = Darwin(plan)
	if strings.Contains(args[1], "localhost:0") {
		t.Fatal(args[1])
	}
}
