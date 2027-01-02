package runtimehost

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/t3code"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

type bridgeGate struct {
	calls     atomic.Int32
	active    atomic.Int32
	maxActive atomic.Int32

	entered1 chan struct{}
	entered2 chan struct{}

	release1     chan struct{}
	release1Once sync.Once
	release2     chan struct{}
	release2Once sync.Once
}

func newBridgeGate() *bridgeGate {
	return &bridgeGate{
		entered1: make(chan struct{}),
		entered2: make(chan struct{}),
		release1: make(chan struct{}),
		release2: make(chan struct{}),
	}
}

func (g *bridgeGate) releaseFirst()  { g.release1Once.Do(func() { close(g.release1) }) }
func (g *bridgeGate) releaseSecond() { g.release2Once.Do(func() { close(g.release2) }) }
func (g *bridgeGate) releaseAll() {
	g.releaseFirst()
	g.releaseSecond()
}

func (g *bridgeGate) hold() {
	n := g.calls.Add(1)
	cur := g.active.Add(1)
	for {
		prev := g.maxActive.Load()
		if cur <= prev || g.maxActive.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer g.active.Add(-1)

	switch n {
	case 1:
		close(g.entered1)
		<-g.release1
	case 2:
		close(g.entered2)
		<-g.release2
	}
}

func waitBridgeCond(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		runtime.Gosched()
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func bridgeCancelClear(mu *sync.Mutex, cancel *context.CancelFunc) bool {
	mu.Lock()
	defer mu.Unlock()
	return *cancel == nil
}

func TestBridgeLifecycleConcurrentStopAndToggle(t *testing.T) {
	type bridgeCase struct {
		name          string
		setup         func(t *testing.T, gate *bridgeGate) *Host
		start         func(rh *Host)
		stop          func(rh *Host)
		cancelCleared func(rh *Host) bool
	}

	cases := []bridgeCase{
		{
			name: "paseo",
			setup: func(t *testing.T, gate *bridgeGate) *Host {
				t.Cleanup(gate.releaseAll)
				rh := testRuntimeHost(t, "test", filepath.Join(t.TempDir(), "runtime.sock"))
				rh.programs = gatedPrograms{gate, filepath.Join(t.TempDir(), "missing-orca-meta.json")}
				return rh
			},
			start: func(rh *Host) { rh.setPaseoBridge(true) },
			stop:  func(rh *Host) { rh.stopPaseoBridge("test stop") },
			cancelCleared: func(rh *Host) bool {
				return bridgeCancelClear(&bridgeState[paseoBridge](rh, proto.EnginePaseo).mu, &bridgeState[paseoBridge](rh, proto.EnginePaseo).cancel)
			},
		},
		{
			name: "orca",
			setup: func(t *testing.T, gate *bridgeGate) *Host {
				t.Cleanup(gate.releaseAll)
				rh := testRuntimeHost(t, "test", filepath.Join(t.TempDir(), "runtime.sock"))
				rh.programs = gatedPrograms{gate, filepath.Join(t.TempDir(), "missing-orca-meta.json")}
				return rh
			},
			start: func(rh *Host) { rh.setOrcaBridge(true) },
			stop:  func(rh *Host) { rh.stopOrcaBridge("test stop") },
			cancelCleared: func(rh *Host) bool {
				return bridgeCancelClear(&bridgeState[orcaBridgeState](rh, proto.EngineOrca).mu, &bridgeState[orcaBridgeState](rh, proto.EngineOrca).cancel)
			},
		},
		{
			name: "cindy",
			setup: func(t *testing.T, gate *bridgeGate) *Host {
				home := t.TempDir()
				t.Setenv("CINDY_HOME", home)
				t.Setenv("CINDY_BIN", "")
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/health" {
						_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "service": "cindy-host"})
						return
					}
					w.WriteHeader(http.StatusNotFound)
				}))
				t.Cleanup(srv.Close)
				epBytes, _ := json.Marshal(map[string]any{"pid": os.Getpid(), "baseUrl": srv.URL})
				if err := os.WriteFile(filepath.Join(home, "host-endpoint.json"), epBytes, 0o600); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(gate.releaseAll)
				rh := testRuntimeHost(t, "test", filepath.Join(t.TempDir(), "runtime.sock"))
				rh.programs = gatedPrograms{gate, filepath.Join(t.TempDir(), "missing-orca-meta.json")}
				return rh
			},
			start: func(rh *Host) { rh.setCindyBridge(true) },
			stop:  func(rh *Host) { rh.stopCindyBridge("test stop") },
			cancelCleared: func(rh *Host) bool {
				return bridgeCancelClear(&bridgeState[cindyBridgeState](rh, proto.EngineCindy).mu, &bridgeState[cindyBridgeState](rh, proto.EngineCindy).cancel)
			},
		},
		{
			name: "t3code",
			setup: func(t *testing.T, gate *bridgeGate) *Host {
				home := t.TempDir()
				t.Setenv("T3CODE_HOME", home)
				userDir := filepath.Join(home, "userdata")
				if err := os.MkdirAll(userDir, 0o700); err != nil {
					t.Fatal(err)
				}
				stateBytes, _ := json.Marshal(map[string]any{
					"version": 1,
					"pid":     os.Getpid(),
					"port":    1,
					"origin":  "http://127.0.0.1:1",
				})
				if err := os.WriteFile(filepath.Join(userDir, "server-runtime.json"), stateBytes, 0o600); err != nil {
					t.Fatal(err)
				}
				swap(t, &t3code.Alive, func(int) bool { return true })
				swap(t, &t3code.Run, func(context.Context, string, ...string) ([]byte, error) {
					gate.hold()
					return nil, errors.New("test stop")
				})
				t.Cleanup(gate.releaseAll)
				rh := testRuntimeHost(t, "test", filepath.Join(t.TempDir(), "runtime.sock"))
				rh.programs = gatedPrograms{gate, filepath.Join(t.TempDir(), "missing-orca-meta.json")}
				return rh
			},
			start: func(rh *Host) { rh.setT3CodeBridge(true) },
			stop:  func(rh *Host) { rh.stopT3CodeBridge("test stop") },
			cancelCleared: func(rh *Host) bool {
				return bridgeCancelClear(&bridgeState[t3codeBridgeState](rh, proto.EngineT3Code).mu, &bridgeState[t3codeBridgeState](rh, proto.EngineT3Code).cancel)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name+"/concurrent_stop_waits", func(t *testing.T) {
			gate := newBridgeGate()
			rh := tc.setup(t, gate)
			t.Cleanup(func() {
				gate.releaseAll()
				tc.stop(rh)
				rh.WaitDone()
			})

			tc.start(rh)
			select {
			case <-gate.entered1:
			case <-time.After(5 * time.Second):
				t.Fatalf("%s bridge did not start", tc.name)
			}

			stop1Done := make(chan struct{})
			go func() {
				defer close(stop1Done)
				tc.stop(rh)
			}()
			waitBridgeCond(t, 5*time.Second, tc.name+" first stop to clear cancel", func() bool {
				return tc.cancelCleared(rh)
			})

			stop2Done := make(chan struct{})
			go func() {
				defer close(stop2Done)
				tc.stop(rh)
			}()

			select {
			case <-stop2Done:
				t.Fatalf("%s concurrent stop returned before active bridge loop exited (active=%d)", tc.name, gate.active.Load())
			case <-time.After(30 * time.Millisecond):
			}

			gate.releaseFirst()
			select {
			case <-stop1Done:
			case <-time.After(5 * time.Second):
				t.Fatalf("%s first stop did not finish", tc.name)
			}
			select {
			case <-stop2Done:
			case <-time.After(5 * time.Second):
				t.Fatalf("%s second stop did not finish", tc.name)
			}
			if got := gate.active.Load(); got != 0 {
				t.Fatalf("%s bridge still active after both stops returned: active=%d", tc.name, got)
			}
		})

		t.Run(tc.name+"/concurrent_restart_does_not_overlap", func(t *testing.T) {
			gate := newBridgeGate()
			rh := tc.setup(t, gate)
			t.Cleanup(func() {
				gate.releaseAll()
				tc.stop(rh)
				rh.WaitDone()
			})

			tc.start(rh)
			select {
			case <-gate.entered1:
			case <-time.After(5 * time.Second):
				t.Fatalf("%s bridge did not start", tc.name)
			}

			stopDone := make(chan struct{})
			go func() {
				defer close(stopDone)
				tc.stop(rh)
			}()
			waitBridgeCond(t, 5*time.Second, tc.name+" stop to clear cancel", func() bool {
				return tc.cancelCleared(rh)
			})

			restartDone := make(chan struct{})
			go func() {
				defer close(restartDone)
				tc.start(rh)
			}()

			select {
			case <-gate.entered2:
				t.Fatalf("%s restarted bridge loop overlapped with stopping loop (maxActive=%d)", tc.name, gate.maxActive.Load())
			case <-time.After(30 * time.Millisecond):
			}

			gate.releaseFirst()
			select {
			case <-stopDone:
			case <-time.After(5 * time.Second):
				t.Fatalf("%s stop did not finish", tc.name)
			}
			select {
			case <-restartDone:
			case <-time.After(5 * time.Second):
				t.Fatalf("%s restart did not finish", tc.name)
			}
			select {
			case <-gate.entered2:
			case <-time.After(5 * time.Second):
				t.Fatalf("%s second bridge run did not start after first exited", tc.name)
			}
			if got := gate.maxActive.Load(); got != 1 {
				t.Fatalf("%s bridge loops overlapped: maxActive=%d, want 1", tc.name, got)
			}
		})
	}
}

type gatedPrograms struct {
	gate    *bridgeGate
	missing string
}

func (g gatedPrograms) Paseo(context.Context, PaseoLaunch) (*exec.Cmd, error) {
	g.gate.hold()
	return nil, errors.New("test stop")
}
func (g gatedPrograms) Orca() (*orcahost.Runtime, string, time.Duration, time.Duration) {
	g.gate.hold()
	return &orcart.Client{MetaPath: g.missing}, "", time.Second, time.Second
}
func (g gatedPrograms) CindyBin() string { g.gate.hold(); return "" }
func swap[T any](t testing.TB, target *T, value T) {
	old := *target
	*target = value
	t.Cleanup(func() { *target = old })
}
