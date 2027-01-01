//go:build !node_shard || node_runtime

package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
)

func TestModelRunCodexHomeIsNotRemembered(t *testing.T) {
	isolateModelRunCodexEnv(t)
	node := remoteTestNode(t)
	home, err := modelpool.CodexRunHome(node.dir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	profile := t.TempDir()
	setProcesses(node, func() []codexdiscovery.Process { return []codexdiscovery.Process{{Home: home}, {Home: profile}} })
	node.codexPool.Discover()
	homes := node.codexPool.Inventory().Homes
	if slices.Contains(homes, evalPath(home)) || !slices.Contains(homes, evalPath(profile)) {
		t.Fatalf("discovery should retain only persistent homes: %v", homes)
	}
}

func evalPath(path string) string {
	path = filepath.Clean(path)
	rest := ""
	for dir := path; ; dir = filepath.Dir(dir) {
		if r, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(r, rest)
		}
		if filepath.Dir(dir) == dir {
			return path
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
}
