//go:build !node_shard || node_runtime

package node

import (
	"bytes"
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A start prepared for a connection must not reach it once its instance or
// either of the two generations used for admission changes.
func TestRuntimeAssistantPlainStartRechecksTarget(t *testing.T) {
	for _, change := range []string{"replace", "profile", "capabilities"} {
		t.Run(change, func(t *testing.T) {
			n, _ := testNode(t)
			n.runtimes = newRuntimeDir()
			var writes bytes.Buffer
			peer := rpc.New("r", &writes)
			defer peer.Close(io.EOF)
			hello := runtimewire.Hello{Runtime: "external", Instance: "one", Caps: runtimewire.HelloCaps{Start: true, Assistant: true}}
			h := linkRuntime(t, n.runtimes, peer, 0, hello)
			gen, capGen := h.CurrentProfileGen(), h.CurrentCapGen()
			switch change {
			case "replace":
				linkRuntime(t, n.runtimes, nil, 0, hello)
			case "profile":
				n.runtimes.InvalidateDataDir(h, t.TempDir())
			case "capabilities":
				n.runtimes.SetLaunchers(h, nil)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			_, _, err := n.runtimeStartWithAck(ctx, h, map[string]any{"assistant": true}, nil, "", gen, capGen, nil)
			if err == nil || writes.Len() != 0 {
				t.Fatalf("stale start: err=%v writes=%d", err, writes.Len())
			}
		})
	}
}

func TestRuntimeHostListenFailure(t *testing.T) {
	t.Run("listen_failure_leaves_runtimeHost_nil", func(t *testing.T) {
		blocker := filepath.Join(t.TempDir(), "not-a-dir")
		if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		n := &Node{
			logger: log.New(io.Discard, "", 0),
		}
		rh, err := listenNodeTestRuntime(context.Background(), n, filepath.Join(blocker, "runtimes.sock"))
		if err == nil {
			t.Fatalf("expected listenRuntimeSocket error for non-directory socket parent, got rh=%v", rh)
		}
		if n.runtimeHost != nil {
			t.Fatalf("n.runtimeHost = %p after Listen failure, want nil", n.runtimeHost)
		}
	})

}
