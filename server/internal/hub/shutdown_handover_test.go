package hub

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hub/machinecards/registry"
)

type handoverTestStore struct {
	*meshStore
	warmRelease    chan struct{}
	warmStarted    chan struct{}
	warmReturned   chan struct{}
	entriesStarted chan struct{}
	entriesRelease chan struct{}
	entriesHold    sync.Once
}

func newHandoverTestStore() *handoverTestStore {
	return &handoverTestStore{
		meshStore:    newMeshStore(),
		warmStarted:  make(chan struct{}),
		warmReturned: make(chan struct{}),
	}
}

func (s *handoverTestStore) PutSetting(ctx context.Context, key string, v any) error {
	switch key {
	case registry.DevicesWarmKey:
		close(s.warmStarted)
		if s.warmRelease != nil {
			<-s.warmRelease
		}
		err := ctx.Err()
		if err == nil {
			err = s.meshStore.PutSetting(ctx, key, v)
		}
		close(s.warmReturned)
		return err
	case registry.MachineEntriesKey:
		s.entriesHold.Do(func() {
			if s.entriesStarted != nil {
				close(s.entriesStarted)
			}
			if s.entriesRelease != nil {
				<-s.entriesRelease
			}
		})
	}
	return s.meshStore.PutSetting(ctx, key, v)
}

func newHandoverTestHub(t *testing.T, store Store) *Hub {
	t.Helper()
	h := newTestHub(t)
	h.store = store
	h.shutdown = newShutdownBudget(h.cfg)
	h.shutdown.timeout = 40 * time.Millisecond
	t.Cleanup(h.shutdown.close)
	return h
}

func waitHandover(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func TestBeginStopMachineHandoverBounded(t *testing.T) {
	t.Run("stalled store", func(t *testing.T) {
		st := newHandoverTestStore()
		st.warmRelease = make(chan struct{})
		release := sync.OnceFunc(func() { close(st.warmRelease) })
		t.Cleanup(release)
		h := newHandoverTestHub(t, st)
		returned := make(chan struct{})
		go func() {
			h.beginStop()
			close(returned)
		}()
		waitHandover(t, st.warmStarted, "the warm handover write")
		select {
		case <-returned:
		case <-time.After(500 * time.Millisecond):
			t.Error("beginStop still waits for a Store call after the shutdown budget")
		}
		release()
		waitHandover(t, st.warmReturned, "the stalled Store call to return")
		waitHandover(t, returned, "beginStop to return")
	})

	t.Run("handover lock contention", func(t *testing.T) {
		st := newHandoverTestStore()
		h := newHandoverTestHub(t, st)
		st.entriesStarted = make(chan struct{})
		st.entriesRelease = make(chan struct{})
		h.reg().SetReportedRead(true)
		h.restoreKeepers(nil)
		firstSave := make(chan struct{})
		go func() {
			h.reg().SaveMachineEntries(context.Background())
			close(firstSave)
		}()
		waitHandover(t, st.entriesStarted, "the first report write")
		unlock := sync.OnceFunc(func() { close(st.entriesRelease) })
		t.Cleanup(func() { unlock(); <-firstSave })
		returned := make(chan struct{})
		go func() {
			h.beginStop()
			close(returned)
		}()
		waitHandover(t, st.warmReturned, "the warm handover write")
		select {
		case <-returned:
		case <-time.After(500 * time.Millisecond):
			t.Error("beginStop still waits for reportedSave after the shutdown budget")
		}
		unlock()
		waitHandover(t, returned, "beginStop to return")
	})
}
