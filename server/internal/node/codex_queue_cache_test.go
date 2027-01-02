//go:build !node_shard || node_codex

package node

import (
	"reflect"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/node/transcriptindex/metadata"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexQueueFirstActiveProjection(t *testing.T) {
	n, q := workingCodexQueue(t, queuedEntryFixture("qa", "A"))
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	q.BeforeList = func() { <-release }
	row := func() proto.Session {
		s := proto.Session{SessionID: q.id, Agent: "codex", Capabilities: &proto.SessionCapabilities{}}
		n.codexPaneControls(&s, metadata.Meta{})
		return s
	}
	for range 3 {
		if s := row(); !s.Capabilities.QueueUnverified || len(s.Queued) != 0 {
			t.Fatalf("unread active queue: %v %+v", s.Queued, s.Capabilities)
		}
	}
	unblock()
	waitFor(t, "first queue read", func() bool { return !row().Capabilities.QueueUnverified })
	if s := row(); s.Capabilities.QueueUnverified || s.Capabilities.QueueRevision == "" || !reflect.DeepEqual(s.Queued, []string{"A"}) || q.Count("thread/queue/list") != 1 {
		t.Fatalf("active queue after verification: %v %+v", s.Queued, s.Capabilities)
	}
}

func TestCodexQueueIdleDiscovery(t *testing.T) {
	n, home := remoteTestNode(t), t.TempDir()
	f, _ := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.codexPool.Register(home, remoteRaw, "")
	s := proto.Session{SessionID: id, Agent: "codex", Capabilities: &proto.SessionCapabilities{}}
	n.codexPaneControls(&s, metadata.Meta{})
	if s.Capabilities.QueueUnverified || f.Count("thread/queue/list") != 0 {
		t.Fatal("discovering idle history triggered a queue read")
	}
}
