package sandbox

import (
	"strings"
	"testing"
)

func TestPreviewUsesEmptyMountsAndNoLiveBroker(t *testing.T) {
	dir := t.TempDir()
	plan := Plan{ID: "sample", Pkg: "/package", Self: "/program", Data: "/persistent-data", Run: "/persistent-run", ProxySocket: "/persistent-run/live.sock", AllowedSockets: []string{"/api.sock"}}
	wrap := PreviewWrapper(Support{Bwrap: "bwrap"}, plan)
	_, args, env, err := wrap(dir, "/package/run", nil)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(append(args, env...), " ")
	if !strings.Contains(joined, dir) || strings.Contains(joined, "persistent-") || strings.Contains(joined, "/api.sock") {
		t.Fatal("preview used live mounts")
	}
}
