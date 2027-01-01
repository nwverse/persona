package registry

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// entryWriteGate blocks the first real setting write. Recovery must read
// the saved value only after that write completes.
type entryWriteGate struct {
	reportTestHost
	started, readStarted, release chan struct{}
	reads, machineWrites          atomic.Int32
	once                          sync.Once
	raw                           json.RawMessage
}

func newEntryWriteGate() (*entryWriteGate, *Service[string, *busConnStub]) {
	g := &entryWriteGate{started: make(chan struct{}), readStarted: make(chan struct{}, 1), release: make(chan struct{})}
	s := &Service[string, *busConnStub]{host: g}
	s.devices.started, s.devices.keptRead, s.devices.reportedRead = true, true, true
	return g, s
}

func (g *entryWriteGate) EntryStore() SettingsStore { return g }
func (g *entryWriteGate) Setting(_ context.Context, key string, out any) (bool, error) {
	if key != MachineEntriesKey {
		return false, nil
	}
	g.reads.Add(1)
	select {
	case g.readStarted <- struct{}{}:
	default:
	}
	return true, json.Unmarshal(g.raw, out)
}
func (g *entryWriteGate) PutSetting(_ context.Context, key string, value any) error {
	if key != MachineEntriesKey {
		return nil
	}
	g.machineWrites.Add(1)
	g.once.Do(func() { close(g.started); <-g.release })
	var err error
	g.raw, err = json.Marshal(value)
	return err
}

func TestEntriesRecoveryReadWaitsForWrite(t *testing.T) {
	ctx := context.Background()
	gated, service := newEntryWriteGate()
	var once sync.Once
	release := func() { once.Do(func() { close(gated.release) }) }
	defer release()

	saved := make(chan struct{})
	go func() {
		defer close(saved)
		service.SaveMachineEntries(ctx)
	}()
	select {
	case <-gated.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the entries write did not begin")
	}
	loaded := make(chan error, 1)
	go func() { loaded <- service.LoadMachineEntries(ctx) }()
	select {
	case <-gated.readStarted:
		t.Fatal("a recovery read ran during the write")
	case <-time.After(100 * time.Millisecond): // a blocked read has no event; release it after this deadlock guard
	}
	if got := gated.reads.Load(); got != 0 {
		t.Fatalf("a recovery read ran during the write: %d reads", got)
	}
	release()
	select {
	case <-saved:
	case <-time.After(5 * time.Second):
		t.Fatal("the entries write did not finish")
	}
	select {
	case err := <-loaded:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the recovery read did not finish after the write")
	}
	if got := gated.reads.Load(); got != 1 {
		t.Fatalf("recovery reads after the write = %d, want 1", got)
	}
}

func TestSaveMachineEntriesAfterLockWait(t *testing.T) {
	for _, expired := range []bool{true, false} {
		name := "live context still writes"
		if expired {
			name = "expired context does not write"
		}
		t.Run(name, func(t *testing.T) {
			st, service := newEntryWriteGate()
			firstSave := make(chan struct{})
			go func() {
				service.SaveMachineEntries(context.Background())
				close(firstSave)
			}()
			select {
			case <-st.started:
			case <-time.After(time.Second):
				t.Fatal("the first report write did not begin")
			}
			st.machineWrites.Store(0)
			unlock := sync.OnceFunc(func() { close(st.release) })
			defer func() { unlock(); <-firstSave }()
			ctx, cancel := context.WithCancel(context.Background())
			if expired {
				cancel()
			} else {
				t.Cleanup(cancel)
			}
			done := make(chan struct{})
			go func() {
				service.SaveMachineEntries(ctx)
				close(done)
			}()
			unlock()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("SaveMachineEntries did not finish")
			}
			want := int32(1)
			if expired {
				want = 0
			}
			if got := st.machineWrites.Load(); got != want {
				t.Fatalf("machine-entry writes = %d, want %d", got, want)
			}
		})
	}
}

func TestMissingEntryIsTheFirstWithoutAMachine(t *testing.T) {
	s := New[string, *busConnStub](&reportTestHost{})
	s.ReplaceConfigEntries([]Entry{{ID: "here"}, {ID: ""}, {ID: "later"}}, true)
	s.AddRosterMachine("here", "here")
	if id, missing := s.MissingEntry(); !missing || id != "" {
		t.Fatalf("missing %q, %v: an entry without an id is missing too", id, missing)
	}
	s.ReplaceConfigEntries([]Entry{{ID: "here"}}, true)
	if id, missing := s.MissingEntry(); missing {
		t.Fatalf("%q is not missing", id)
	}
}
