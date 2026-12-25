package federation

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type stateOwnerRecordStore struct {
	mu       sync.Mutex
	settings map[string][]byte
	putErr   error
	puts     int
}

func newStateOwnerRecordStore() *stateOwnerRecordStore {
	return &stateOwnerRecordStore{settings: map[string][]byte{}}
}

func (s *stateOwnerRecordStore) Setting(_ context.Context, key string, dst any) (bool, error) {
	s.mu.Lock()
	raw, ok := s.settings[key]
	s.mu.Unlock()
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, dst)
}

func (s *stateOwnerRecordStore) PutSetting(_ context.Context, key string, v any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.puts++
	if s.putErr != nil {
		return s.putErr
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.settings[key] = raw
	return nil
}

type stateOwnerView struct {
	reachable map[string]bool
}

func (v *stateOwnerView) Available() bool          { return v != nil }
func (v *stateOwnerView) Reachable(id string) bool { return v != nil && v.reachable[id] }
func (v *stateOwnerView) Next(string) string       { return "" }
func (v *stateOwnerView) Name(string) string       { return "" }
func (v *stateOwnerView) RouteHubs() []RouteHub    { return nil }

type stateOwnerHost struct {
	electionWriteHost
	recStore          RecordStore
	view              atomic.Pointer[stateOwnerView]
	deferPersist      atomic.Bool
	onStopHandover    func()
	onMeshRebuild     func()
	onSyncRevocations func(from *Link, rec *Record)
}

func (h *stateOwnerHost) RecordStore() RecordStore { return h.recStore }
func (h *stateOwnerHost) View() View               { return h.view.Load() }
func (h *stateOwnerHost) IsDeviceRevoked(string) bool {
	return false
}
func (h *stateOwnerHost) RememberDRCenterInstance(string, string) {}
func (h *stateOwnerHost) MeshRebuild() {
	if h.onMeshRebuild != nil {
		h.onMeshRebuild()
	}
}
func (h *stateOwnerHost) BeginMeshPersist(onDefer func()) (func(), bool) {
	if h.deferPersist.Load() {
		if onDefer != nil {
			onDefer()
		}
		return nil, false
	}
	return func() {}, true
}
func (h *stateOwnerHost) MaybeSyncCenterRevocations(from *Link, rec *Record) {
	if h.onSyncRevocations != nil {
		h.onSyncRevocations(from, rec)
	}
}
func (h *stateOwnerHost) StopHandoverRetry() {
	if h.onStopHandover != nil {
		h.onStopHandover()
	}
}

func TestPeerZeroStateSafeBeforeStartState(t *testing.T) {
	st := newRecordingElectionStore()
	host := &stateOwnerHost{
		electionWriteHost: electionWriteHost{
			id:        "hub-a",
			store:     st,
			peerStore: &electionMemPeerStore{testPeerMemStore: newTestPeerMemStore(), rec: st},
		},
		recStore: newStateOwnerRecordStore(),
	}
	p := NewPeer(host, &TunnelState{}, nil)

	if p.Running() {
		t.Fatal("fresh Peer must not report running")
	}
	if p.RecordOf("hub-b") != nil {
		t.Fatal("fresh Peer must not have records")
	}
	if _, ok := p.PairedWith("hub-b"); ok {
		t.Fatal("fresh Peer must not have paired peers")
	}
	if p.PeerLinkTo("hub-b") != nil {
		t.Fatal("fresh Peer must not have active links")
	}

	ctx, cancel := context.WithCancel(t.Context())
	untrack := p.TrackProxied(&cancel)
	p.DropProxied()
	if ctx.Err() == nil {
		t.Fatal("DropProxied must cancel tracked context even before StartState")
	}
	untrack()

	ch := p.Wait()
	if ch == nil {
		t.Fatal("Wait must return a non-nil channel")
	}
	p.MeshRecord(nil, &Record{HubID: "hub-b", Name: "HubB", Epoch: 1, Rev: 1})
	if got := p.RecordOf("hub-b"); got == nil || got.Name != "HubB" {
		t.Fatalf("MeshRecord before StartState = %+v, want HubB", got)
	}
	p.MeshPersist(true)
}

func TestStopPeerLinksUnlocksBeforeStopHandoverRetry(t *testing.T) {
	st := newRecordingElectionStore()
	recStore := newStateOwnerRecordStore()
	var p *peer
	var muUnlockedInStopHandover bool
	var stopHandoverCalls int

	host := &stateOwnerHost{
		electionWriteHost: electionWriteHost{
			id:        "hub-a",
			store:     st,
			peerStore: &electionMemPeerStore{testPeerMemStore: newTestPeerMemStore(), rec: st},
		},
		recStore: recStore,
		onStopHandover: func() {
			stopHandoverCalls++
			if p.mu.TryLock() {
				muUnlockedInStopHandover = true
				p.mu.Unlock()
			}
		},
	}
	p = NewPeer(host, &TunnelState{}, nil)
	p.StartState(t.Context())
	p.SetRecord("hub-b", &Record{HubID: "hub-b", Name: "B", Epoch: 1, Rev: 1}, time.Now())

	linkCtx, linkCancel := context.WithCancelCause(t.Context())
	dialCtx, dialCancel := context.WithCancel(t.Context())
	defer dialCancel()
	p.SetLink("hub-b", &Link{HubID: "hub-b", Ctx: linkCtx, Cancel: linkCancel})
	p.mu.Lock()
	p.dialers["hub-b"] = &Dialer{credential: "cred-1", cancel: dialCancel, Done: make(chan struct{})}
	p.dirty = true
	p.mu.Unlock()

	p.StopPeerLinks()

	if stopHandoverCalls != 1 {
		t.Fatalf("StopHandoverRetry calls = %d, want 1", stopHandoverCalls)
	}
	if !muUnlockedInStopHandover {
		t.Fatal("p.mu was still held when Host.StopHandoverRetry ran")
	}
	if p.Running() {
		t.Fatal("StopPeerLinks must mark running=false")
	}
	if linkCtx.Err() == nil || dialCtx.Err() == nil {
		t.Fatalf("StopPeerLinks must cancel links and dialers: link=%v dial=%v", linkCtx.Err(), dialCtx.Err())
	}
	var kept map[string]KeptRecord
	ok, err := recStore.Setting(t.Context(), "mesh.records", &kept)
	if err != nil || !ok || kept["hub-b"].Record == nil {
		t.Fatalf("StopPeerLinks did not persist mesh.records: ok=%t err=%v kept=%+v", ok, err, kept)
	}
}

func TestMeshPersistQuiesceDeferAndRetryRecovery(t *testing.T) {
	st := newRecordingElectionStore()
	recStore := newStateOwnerRecordStore()
	host := &stateOwnerHost{
		electionWriteHost: electionWriteHost{
			id:        "hub-a",
			store:     st,
			peerStore: &electionMemPeerStore{testPeerMemStore: newTestPeerMemStore(), rec: st},
		},
		recStore: recStore,
	}
	p := NewPeer(host, &TunnelState{}, nil)
	p.StartState(t.Context())
	p.MeshRecord(nil, &Record{HubID: "hub-b", Name: "B", Epoch: 1, Rev: 1})

	// 1. Quiesce pause defers persist, preserving dirty and arming TakeDeferredPersist.
	host.deferPersist.Store(true)
	p.MeshPersist(false)
	if !p.Dirty() {
		t.Fatal("deferred persist cleared dirty flag")
	}
	if !p.TakeDeferredPersist() {
		t.Fatal("TakeDeferredPersist returned false after quiesce deferral")
	}
	if p.TakeDeferredPersist() {
		t.Fatal("TakeDeferredPersist did not clear deferred flag atomically")
	}

	// 2. Store failure keeps dirty=true for retry.
	host.deferPersist.Store(false)
	recStore.putErr = errors.New("disk full")
	p.MeshPersist(true)
	if !p.Dirty() {
		t.Fatal("failed PutSetting cleared dirty flag")
	}

	// 3. Recovery persists records and clears dirty.
	recStore.putErr = nil
	p.MeshPersist(true)
	if p.Dirty() {
		t.Fatal("successful persist left dirty=true")
	}
	var kept map[string]KeptRecord
	ok, err := recStore.Setting(t.Context(), "mesh.records", &kept)
	if err != nil || !ok || kept["hub-b"].Record == nil || kept["hub-b"].Record.Name != "B" {
		t.Fatalf("persisted records after recovery = (ok=%t, err=%v, kept=%+v)", ok, err, kept)
	}
}

func TestFederationStateOwnerConcurrentRace(t *testing.T) {
	st := newRecordingElectionStore()
	recStore := newStateOwnerRecordStore()
	var p *peer
	host := &stateOwnerHost{
		electionWriteHost: electionWriteHost{
			id:        "hub-a",
			store:     st,
			peerStore: &electionMemPeerStore{testPeerMemStore: newTestPeerMemStore(), rec: st},
		},
		recStore: recStore,
		onMeshRebuild: func() {
			p.RebuildTopology(nil, func(own *Record, records map[string]*Record, keep func(id string, reachable bool) bool) {
				for id := range records {
					_ = keep(id, id != "hub-stale")
				}
			})
		},
	}
	host.view.Store(&stateOwnerView{reachable: map[string]bool{"hub-b": true}})
	p = NewPeer(host, &TunnelState{}, nil)
	p.StartState(t.Context())
	p.SetGroupState(Group{Center: "hub-a", Term: 1})
	p.SetPeer(db.Peer{HubID: "hub-b", Name: "B", CredentialID: "cred-b"})
	p.SetCommittedPeers(map[string]string{"hub-b": "cred-b"})

	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 30 {
			p.MeshRecord(nil, &Record{
				HubID:  "hub-b",
				Name:   "B",
				Epoch:  1,
				Rev:    int64(i + 1),
				Center: "hub-a",
				Term:   1,
			})
		}
	})
	wg.Go(func() {
		for range 30 {
			p.MeshPublishRecord(true, func() *Record {
				neighbors, center, term := p.RecordHeader()
				return &Record{HubID: "hub-a", Name: "A", Neighbors: neighbors, Center: center, Term: term}
			})
		}
	})
	wg.Go(func() {
		for range 30 {
			lctx, cancel := context.WithCancelCause(t.Context())
			l := &Link{H: p, HubID: "hub-b", Dialer: "hub-a", Credential: "cred-b", Ctx: lctx, Cancel: cancel, Out: make(chan peerOut, 64)}
			_ = p.RegisterLink(l)
			_ = p.IsInstalledLink("hub-b", l)
			p.UnregisterLink(l)
		}
	})
	wg.Go(func() {
		for i := range 30 {
			p.AdoptGroup("hub-a", int64(i+1), "race")
			_, _ = p.SetGroup("hub-a", int64(i+1), "race")
		}
	})
	wg.Go(func() {
		for range 30 {
			_, cancel := context.WithCancel(t.Context())
			untrack := p.TrackProxied(&cancel)
			_ = p.PeersSnapshot()
			_ = p.MemberRecords()
			_ = p.RecordsForCenter("hub-a")
			_ = p.MemberAndPeerHubIDs("hub-a")
			_ = p.KnownHubName("hub-b")
			_, _ = p.SettleStatus(time.Second)
			_ = p.Wait()
			p.DropProxied()
			untrack()
			p.MeshPersist(true)
		}
	})
	wg.Wait()
}
