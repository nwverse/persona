//go:build unix && (!node_shard || node_codex)

package node

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/transcripttail"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/metadata"
)

func TestCodexSlowCardTailKeepsTerminalStatusAvailable(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	n := &Node{hosts: host.NewRegistry(&screenHost{bareHost: bareHost{kind: host.Herdr}, screen: "› \n"})}
	read := make(chan struct{})
	go func() {
		n.questionBook.TurnState("slow", fifo)
		close(read)
	}()
	// Keep the FIFO open without writing until both status probes finish.
	var writer *os.File
	t.Cleanup(func() {
		if writer != nil {
			writer.Close()
		}
		<-read
	})
	waitFor(t, "slow card tail to begin", func() bool {
		var err error
		writer, err = os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		return err == nil
	})
	healthy := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(healthy, []byte(cxSyncCall+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	working := metadata.FromTail(transcripttail.QuickMeta{TurnOpen: true, TurnActivityAt: now})
	result := make(chan bool, 1)
	go func() {
		// A blocked terminal with an unanswered question must remain blocked.
		result <- n.codexRolloutWorkingOverBlocked(context.Background(), "healthy", "w1:p1", healthy, working, now.Add(-time.Minute), now)
		result <- n.codexRolloutWorkingOverBlocked(context.Background(), "slow", "w1:p2", fifo, working, now.Add(-time.Minute), now)
	}()
	for _, session := range []string{"healthy", "slow"} {
		select {
		case changed := <-result:
			if changed {
				t.Fatalf("%s terminal lost its blocked state", session)
			}
		case <-time.After(time.Second):
			t.Fatalf("slow card read stalled status lookup for %s terminal", session)
		}
	}
}
