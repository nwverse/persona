package codexdaemon

import (
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexQueueRefreshCoalescesBurstAndRepollsOnce(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, c := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.SessionIDFor(c.spec.Home, remoteRaw)

	started1 := make(chan struct{})
	release1 := make(chan struct{})
	var calls atomic.Int32
	var staleVisibleDuringRepoll atomic.Bool

	f.Mu.Lock()
	f.Response = func(method string, _ map[string]any) (any, bool) {
		if method != "thread/queue/list" {
			return nil, false
		}
		nCall := calls.Add(1)
		if nCall == 1 {
			close(started1)
			<-release1
			return map[string]any{"data": []any{queuedEntryFixture("q1", "stale-v1")}}, true
		}
		if nCall == 2 && len(c.cachedTexts(id)) > 0 {
			staleVisibleDuringRepoll.Store(true)
		}
		return map[string]any{"data": []any{queuedEntryFixture("q2", "fresh-v2")}}, true
	}
	f.Mu.Unlock()

	c.refreshTestQueue()
	<-started1
	done := c.queues.ActiveRefreshDone(id)
	if done == nil {
		t.Fatal("expected active refresh state while list RPC is in flight")
	}

	// Burst of refresh triggers while call #1 is in flight must coalesce into a single repoll.
	c.refreshTestQueue()
	c.refreshTestQueue()
	c.refreshTestQueue()

	close(release1)
	awaitCodexTaskSync(t, done)

	if staleVisibleDuringRepoll.Load() {
		t.Fatal("invalidated pre-repoll snapshot must not be committed before repoll finishes")
	}
	want := []string{"fresh-v2"}
	if got := c.cachedTexts(id); !reflect.DeepEqual(got, want) {
		t.Fatalf("queue projection = %v, want %v", got, want)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("expected 1 initial + 1 coalesced repoll list RPC, got %d", got)
	}
	if c.queues.ActiveRefreshDone(id) != nil {
		t.Fatal("refreshing entry must be cleared after completion")
	}
}

func TestCodexQueueRefreshCancelsWhenRemoteCloses(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, c := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.SessionIDFor(c.spec.Home, remoteRaw)

	started := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })

	f.Mu.Lock()
	f.Response = func(method string, _ map[string]any) (any, bool) {
		if method != "thread/queue/list" {
			return nil, false
		}
		close(started)
		<-release
		return map[string]any{"data": []any{}}, true
	}
	f.Mu.Unlock()

	c.refreshTestQueue()
	<-started
	done := c.queues.ActiveRefreshDone(id)
	if done == nil {
		t.Fatal("no active refresh")
	}

	// Closing the remote cancels c.ctx; the refresh must exit immediately rather than waiting 8s.
	c.close()
	awaitCodexTaskSync(t, done)
	if c.queues.ActiveRefreshDone(id) != nil {
		t.Fatal("refreshing entry must be cleared after cancellation")
	}
}

func (c *Remote) refreshTestQueue() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refreshQueueLocked(c.threads[remoteRaw])
}

func (c *Remote) cachedTexts(id string) []string {
	got, _ := c.queues.Cached(id, time.Now(), QueueCacheTTL)
	return got
}

func TestCodexQueueRetiresInventoryAndOldConnection(t *testing.T) {
	n, home := remoteTestNode(t), t.TempDir()
	f, old := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.Register(home, remoteRaw, "")
	old.queues.Remember(id, []string{"old"}, time.Now())
	f.Mu.Lock()
	f.Threads = nil
	f.Mu.Unlock()
	if err := old.refresh(); err != nil {
		t.Fatal(err)
	}
	old.message(agentexec.CodexMessage{Method: "thread/queue/changed", Params: agentexec.CodexPayload(`{"threadId":"` + remoteRaw + `"}`)})
	if len(old.cachedTexts(id)) != 0 || old.queues.ActiveRefreshDone(id) != nil || f.Count("thread/queue/list") != 0 {
		t.Fatal("late notification revived a removed thread")
	}
	_, current := connectRemoteFixture(t, n, home, "two", remoteRaw)
	current.queues.Remember(id, []string{"new"}, time.Now())
	old.close()
	if got := current.cachedTexts(id); !reflect.DeepEqual(got, []string{"new"}) {
		t.Fatal(got)
	}
}

// Two homes can hold a thread of the same id (a copied home): what waits in one is not shown, or sent, in the other.
func TestCodexQueueTextsStayWithTheirHome(t *testing.T) {
	n := remoteTestNode(t)
	row := func(id string) []string {
		s := proto.Session{SessionID: id, Agent: "codex", Capabilities: &proto.SessionCapabilities{}}
		if owner, th, err := n.Owner(id); err == nil {
			owner.ProjectQueue(&s, th)
		}
		return s.Queued
	}
	serve := func(name, text string) (*Remote, string) {
		home := t.TempDir()
		f, c := connectRemoteFixture(t, n, home, name, remoteRaw)
		f.Mu.Lock()
		f.Response = func(method string, _ map[string]any) (any, bool) {
			return map[string]any{"data": []any{queuedEntryFixture("q", text)}}, method == "thread/queue/list"
		}
		f.Mu.Unlock()
		return c, n.Register(home, remoteRaw, "")
	}
	first, firstID := serve("one", "waits in the first")
	second, secondID := serve("two", "waits in the second")

	first.message(agentexec.CodexMessage{Method: "thread/queue/changed", Params: agentexec.CodexPayload(`{"threadId":"` + remoteRaw + `"}`)})
	waitFor(t, "the first queue", func() bool { return len(row(firstID)) > 0 })
	if got := row(secondID); len(got) != 0 {
		t.Fatalf("the second home's session shows %q", got)
	}
	second.refreshTestQueue()
	waitFor(t, "the second queue", func() bool { return len(row(secondID)) > 0 })
	first.queues.Remember(firstID, row(firstID), time.Now().Add(-QueueCacheTTL-time.Second))
	second.queues.Append(secondID, "sent to the second", time.Now(), QueueCacheTTL)
	if got, want := row(firstID), []string{"waits in the first"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the first home's session shows %q, want %q", got, want)
	}
	if got, want := row(secondID), []string{"waits in the second", "sent to the second"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the second home's session shows %q, want %q", got, want)
	}
	waitFor(t, "first home renewal", func() bool { return len(first.cachedTexts(firstID)) == 1 })
	first.close()
	if got := first.cachedTexts(firstID); len(got) != 0 {
		t.Fatalf("disconnected queue = %v", got)
	}
}
