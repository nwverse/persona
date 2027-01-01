package httpauth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type helloRegistry struct {
	identity *db.BusIdentity
	err      error
}

func (s helloRegistry) BusIdentityByID(context.Context, string) (*db.BusIdentity, error) {
	return s.identity, s.err
}

func TestManagerHelloExpectedTopologies(t *testing.T) {
	for _, c := range []struct {
		name       string
		required   bool
		registered bool
		want       bool
	}{
		{"child cold start", true, false, false},
		{"independent built-in service", true, true, false},
		{"registered external manager", false, true, false},
		{"no configured or registered manager", false, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store := helloRegistry{}
				if c.registered {
					store.identity = &db.BusIdentity{ID: "default", Role: "manager"}
				}
				var gate ManagerHello[struct{}]
				gate.Configure(c.required, func(context.Context) (string, error) { return "default", nil }, store,
					func(string) (struct{}, bool, []string) { return struct{}{}, false, nil })
				start := time.Now()
				if got := gate.Await(t.Context()); got != c.want {
					t.Fatalf("admission = %v, want %v", got, c.want)
				}
				wantWait := time.Duration(0)
				if !c.want {
					wantWait = ManagerHelloWait
				}
				if waited := time.Since(start); waited != wantWait {
					t.Fatalf("waited %v, want %v", waited, wantWait)
				}
			})
		})
	}
}

func TestManagerHelloConcurrentArrivalAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var gate ManagerHello[struct{}]
		var mu sync.Mutex
		var live bool
		gate.Configure(true, func(context.Context) (string, error) { return "default", nil }, nil,
			func(string) (struct{}, bool, []string) { mu.Lock(); defer mu.Unlock(); return struct{}{}, live, nil })
		left, cancel := context.WithCancel(t.Context())
		canceled := make(chan bool, 1)
		go func() { canceled <- gate.Await(left) }()
		const clients = 32
		results := make(chan bool, clients)
		for range clients {
			go func() { results <- gate.Await(t.Context()) }()
		}
		synctest.Wait()
		if len(results) != 0 {
			t.Fatal("a cold client was admitted without authoritative capabilities")
		}
		cancel()
		if <-canceled {
			t.Fatal("a canceled handshake was admitted")
		}
		gate.Changed() // an unrelated manager or spurious wake cannot release clients
		synctest.Wait()
		if len(results) != 0 {
			t.Fatal("a wake without default-manager readiness admitted a client")
		}
		mu.Lock()
		live = true
		mu.Unlock()
		gate.Changed() // publication does not need an admission lock or a waiter to finish
		for range clients {
			if !<-results {
				t.Fatal("a client was not admitted after the manager arrived")
			}
		}
		if !gate.Await(t.Context()) {
			t.Fatal("a later client could not see the manager")
		}
	})
}

func TestManagerHelloTimeoutNeverOpensAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var gate ManagerHello[struct{}]
		live := false
		gate.Configure(true, func(context.Context) (string, error) { return "default", nil }, nil,
			func(string) (struct{}, bool, []string) { return struct{}{}, live, nil })
		for range 2 {
			started := time.Now()
			if gate.Await(t.Context()) || time.Since(started) != ManagerHelloWait {
				t.Fatal("timeout made unknown capabilities authoritative")
			}
		}
		live = true
		gate.Changed()
		if !gate.Await(t.Context()) {
			t.Fatal("an earlier timeout blocked manager recovery")
		}
	})
}

func TestManagerHelloChecksOnlyTheDefaultAndUsableSnapshots(t *testing.T) {
	for _, c := range []struct {
		name  string
		owner string
		err   error
		live  bool
		held  []string
		want  bool
	}{
		{"live default", "default", nil, true, nil, true},
		{"bounded retained modules", "default", nil, false, []string{"modules", "module.recording"}, true},
		{"authoritative recording off", "default", nil, true, nil, true},
		{"another manager is online", "other", nil, true, nil, false},
		{"unknown default", "", nil, true, nil, false},
		{"default lookup failed", "default", errors.New("synthetic lookup failure"), true, nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var gate ManagerHello[struct{}]
				gate.Configure(true, func(context.Context) (string, error) { return c.owner, c.err }, nil,
					func(id string) (struct{}, bool, []string) { return struct{}{}, id == "default" && c.live, c.held })
				if got := gate.Await(t.Context()); got != c.want {
					t.Fatalf("admission = %v, want %v", got, c.want)
				}
			})
		})
	}
}

func helloAdmission(await func(context.Context) bool) ClientAdmission[Principal] {
	return ClientAdmission[Principal]{
		Facts: func(p Principal) Principal { return p }, Bind: func(r *http.Request, _ Principal) *http.Request { return r },
		Stopping: func() bool { return false }, AwaitManager: func(context.Context) {}, AwaitHello: await,
		Check: func(context.Context) (string, error) { return "", nil },
	}
}

func TestRealtimeAdmissionTimeoutAndCancellationSendNoHello(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var gate ManagerHello[struct{}]
		gate.Configure(true, func(context.Context) (string, error) { return "default", nil }, nil,
			func(string) (struct{}, bool, []string) { return struct{}{}, false, nil })
		for _, canceled := range []bool{false, true} {
			ctx, cancel := context.WithCancel(t.Context())
			if canceled {
				cancel()
			}
			recorder := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/ws", nil).WithContext(ctx)
			admission := helloAdmission(gate.Await)
			if admission.Admit(recorder, req, Principal{Role: RoleFull}) != nil {
				t.Fatal("unsafe socket reached the hello writer")
			}
			cancel()
			if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" || recorder.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("unsafe response: %d %v %s", recorder.Code, recorder.Header(), recorder.Body)
			}
		}
	})
}

func TestRealtimeAdmissionLeavesRecoveryAndServiceRolesOpen(t *testing.T) {
	admission := helloAdmission(func(context.Context) bool { t.Fatal("unrelated route waited on realtime readiness"); return false })
	for _, role := range []string{"node", "manager", "peer", "extension"} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/bus", nil)
		if admission.Admit(httptest.NewRecorder(), r, Principal{Role: role}) == nil {
			t.Fatalf("service role %s was blocked", role)
		}
	}
	r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/browser-login/approve", nil)
	if admission.Admit(httptest.NewRecorder(), r, Principal{Role: RoleFull}) == nil {
		t.Fatal("recovery route was blocked")
	}
	var zero ManagerHello[struct{}]
	if !zero.Await(t.Context()) {
		t.Fatal("a zero-value no-manager fixture was blocked")
	}
}

func TestManagerHelloArrivalDuringSnapshotRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var gate ManagerHello[struct{}]
		reads := 0
		gate.Configure(true, func(context.Context) (string, error) { return "default", nil }, nil,
			func(string) (struct{}, bool, []string) {
				reads++
				if reads == 1 {
					gate.Changed() // publish after subscription, while this read still sees the older state
					return struct{}{}, false, nil
				}
				return struct{}{}, true, nil
			})
		started := time.Now()
		if !gate.Await(t.Context()) || time.Since(started) != 0 || reads != 2 {
			t.Fatal("arrival during a readiness read was lost or deadlocked")
		}
	})
}

func TestManagerHelloExternalRegistryFailureIsUnavailable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var gate ManagerHello[struct{}]
		gate.Configure(false, func(context.Context) (string, error) { return "default", nil },
			helloRegistry{err: errors.New("synthetic registry failure")},
			func(string) (struct{}, bool, []string) { return struct{}{}, false, nil })
		if gate.Await(t.Context()) {
			t.Fatal("failed identity lookup was treated as an explicit no-manager configuration")
		}
	})
}
