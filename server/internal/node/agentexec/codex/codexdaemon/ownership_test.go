package codexdaemon

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/testkit/codexdriver"

	"github.com/nwverse/persona/server/internal/assistantwire"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRetiringConnectionCannotRemoveReplacement(t *testing.T) {
	r := remoteTestNode(t)
	ctx, cancel := context.WithCancel(t.Context())
	old := &Remote{pool: r, spec: proto.CodexServer{ID: "a", Endpoint: "invalid"}, ctx: ctx, cancel: cancel, done: make(chan struct{})}
	_, current := connectRemoteFixture(t, r, r.defaultHome(), "a", remoteRaw)
	old.run()
	if owner, _, err := r.Owner(remoteRaw); err != nil || owner != current {
		t.Fatalf("stale exit removed the current connection: %v", err)
	}
}

func TestPoolSnapshotDoesNotWaitForRemote(t *testing.T) {
	r := remoteTestNode(t)
	_, c := connectRemoteFixture(t, r, r.defaultHome(), "a", remoteRaw)
	c.mu.Lock()
	defer c.mu.Unlock()
	done := make(chan struct{})
	go func() { defer close(done); r.Connections(); r.ListSnapshot(r.Inventory()) }()
	awaitCodexTaskSync(t, done)
}

type observedImages struct{ entered chan struct{} }

func (p observedImages) PrepareImages(text string, _ []proto.Image) (string, []string, error) {
	close(p.entered)
	return text, nil, nil
}

func TestSendRechecksOwnerAfterSettingsWait(t *testing.T) {
	r := remoteTestNode(t)
	entered := make(chan struct{})
	r.media = observedImages{entered}
	f, c := connectRemoteFixture(t, r, r.defaultHome(), "one", remoteRaw)
	if err := c.Join(t.Context(), remoteRaw, false); err != nil {
		t.Fatal(err)
	}
	unlock, err := c.settings.Enter(t.Context(), remoteRaw)
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(unlock)
	defer release()
	sent := make(chan error, 1)
	go func() { sent <- r.Send(t.Context(), remoteRaw, "new turn", nil) }()
	awaitCodexTaskSync(t, entered)
	other, _ := connectRemoteFixture(t, r, r.defaultHome(), "one", remoteRaw)
	release()
	err = <-sent
	writes := func(server *codexdriver.Server) int {
		return server.Count("turn/start") + server.Count("turn/steer") + server.Count("thread/queue/add")
	}
	before, after := writes(f), writes(other)
	if before != 0 || after != 0 || err == nil {
		t.Fatalf("owner changed during settings wait: err=%v, writes=%d/%d", err, before, after)
	}
}

func notifyThread(c *Remote, method string) {
	raw, _ := json.Marshal(map[string]any{"threadId": remoteRaw, "turn": map[string]string{"id": "running"}})
	c.message(agentexec.CodexMessage{Method: method, Params: raw})
}

func TestRefreshKeepsNewerNotification(t *testing.T) {
	r := remoteTestNode(t)
	f, c := connectRemoteFixture(t, r, r.defaultHome(), "one", remoteRaw)
	f.Mu.Lock()
	f.Response = func(method string, _ map[string]any) (any, bool) {
		if method == "thread/read" {
			notifyThread(c, "turn/started")
		}
		return nil, false
	}
	f.Mu.Unlock()
	if err := c.refresh(); err != nil {
		t.Fatal(err)
	}
	if th := threadOf(c, remoteRaw); th.status != proto.StatusWorking || th.turn != "running" {
		t.Fatalf("refresh replaced a newer notification: status=%s turn=%s", th.status, th.turn)
	}
}

func TestRefreshCannotRegisterDiscardedStart(t *testing.T) {
	r := remoteTestNode(t)
	f, c := connectRemoteFixture(t, r, r.defaultHome(), "one", remoteRaw)
	prepared := PreparedThread{server: c, raw: remoteRaw, public: remoteRaw}
	discarded := make(chan struct{})
	f.Mu.Lock()
	f.Response = func(method string, _ map[string]any) (any, bool) {
		if method == "thread/read" {
			go func() { prepared.Discard(); close(discarded) }()
			waitFor(t, "discard to remove the registry source", func() bool { _, ok := r.Source(remoteRaw); return !ok })
		}
		return nil, false
	}
	f.Mu.Unlock()
	if err := c.refresh(); err != nil {
		t.Fatal(err)
	}
	awaitCodexTaskSync(t, discarded)
	if _, ok := r.Source(remoteRaw); ok || threadOf(c, remoteRaw).id != "" {
		t.Fatal("an in-flight refresh registered a discarded start")
	}
}

func TestMissingReceiptDoesNotResend(t *testing.T) {
	r := remoteTestNode(t)
	f, c := connectRemoteFixture(t, r, r.defaultHome(), "one", remoteRaw)
	if err := c.Join(t.Context(), remoteRaw, false); err != nil {
		t.Fatal(err)
	}
	notifyThread(c, "turn/started")
	f.Mu.Lock()
	f.Response = func(method string, _ map[string]any) (any, bool) {
		return map[string]any{}, method == "thread/queue/add"
	}
	f.Mu.Unlock()
	err := r.Send(sessionexec.WithSendTrace(t.Context(), "one-message"), remoteRaw, "only once", nil)
	if err == nil || f.Count("thread/queue/add") != 1 || f.Count("turn/steer")+f.Count("turn/start") != 0 || len(c.cachedTexts(remoteRaw)) != 0 {
		t.Fatalf("unconfirmed queue submission accepted or retried: err=%v queue=%d steer=%d start=%d", err, f.Count("thread/queue/add"), f.Count("turn/steer"), f.Count("turn/start"))
	}
}

func TestLateReceiptCannotPopulateReopenedQueue(t *testing.T) {
	r := remoteTestNode(t)
	f, c := connectRemoteFixture(t, r, r.defaultHome(), "one", remoteRaw)
	if err := c.Join(t.Context(), remoteRaw, false); err != nil {
		t.Fatal(err)
	}
	notifyThread(c, "turn/started")
	f.Mu.Lock()
	f.Response = func(method string, _ map[string]any) (any, bool) {
		if method == "thread/queue/add" {
			notifyThread(c, "thread/archived")
			notifyThread(c, "thread/unarchived")
			return map[string]any{"queuedSubmission": map[string]string{"id": "accepted"}}, true
		}
		return nil, false
	}
	f.Mu.Unlock()
	if err := r.Send(t.Context(), remoteRaw, "previous queue", nil); err != nil {
		t.Fatal(err)
	}
	if f.Count("thread/queue/add") != 1 {
		t.Fatal("the old submission never reached the server")
	}
	if got := c.cachedTexts(remoteRaw); len(got) != 0 {
		t.Fatalf("late receipt populated reopened queue: %q", got)
	}
}

func TestClaimEndsWhenInstanceOrRuntimeLeaves(t *testing.T) {
	r := remoteTestNode(t)
	spec := proto.CodexServer{ID: "daemon", Home: r.defaultHome(), Endpoint: "ws://127.0.0.1:1"}
	r.leaveClaimed(spec, "owner")
	r.AttachServers(t.Context(), nil)
	if _, noted := r.claimed["daemon"]; noted {
		t.Fatal("an instance that left inventory is still noted as claimed")
	}
	r.leaveClaimed(spec, "owner")
	r.claimEnded(spec)
	if _, noted := r.claimed["daemon"]; noted {
		t.Fatal("released claim still noted")
	}
}

func TestProvisionalThreadCannotConfirmOwnership(t *testing.T) {
	r := remoteTestNode(t)
	_, c := connectRemoteFixture(t, r, r.defaultHome(), "live", remoteRaw)
	c.mu.Lock()
	th := c.threads[remoteRaw]
	th.provisional = true
	c.threads[remoteRaw] = th
	c.mu.Unlock()
	if _, _, err := r.Owner(remoteRaw); err == nil {
		t.Fatal("an in-flight resume supplied a confirmed owner")
	}
}

func (observedImages) RelayID(ctx context.Context) assistantwire.RelayOnceID { return "" }

type probeScope struct {
	t      *testing.T
	remote *Remote
	seen   bool
}

func (p probeScope) SameHome(string) bool { return true }
func (p *probeScope) AllowsTranscript(string) bool {
	p.seen = true
	if !p.remote.mu.TryLock() {
		p.t.Fatal("remote locked during transcript probe")
	}
	p.remote.mu.Unlock()
	if !p.remote.pool.mu.TryLock() {
		p.t.Fatal("registry locked during transcript probe")
	}
	p.remote.pool.mu.Unlock()
	return true
}

func TestLoadedRegistrationProbesOutsideLocks(t *testing.T) {
	r := remoteTestNode(t)
	c := &Remote{pool: r, spec: proto.CodexServer{Home: r.defaultHome()}}
	probe := &probeScope{t: t, remote: c}
	r.scope = probe
	if id, discarded := c.registerLoaded(remoteRaw, "rollout"); discarded || id != remoteRaw || !probe.seen {
		t.Fatalf("registration = %q, discarded = %v", id, discarded)
	}
}
