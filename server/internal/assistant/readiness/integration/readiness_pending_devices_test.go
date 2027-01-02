package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/readiness"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// readinessHub is the minimal assistant.Hub fake for readiness integration tests.
type readinessHub struct {
	mu      sync.Mutex
	hello   assistant.Hello
	devices []assistant.Device
}

func (h *readinessHub) Hello(context.Context) (assistant.Hello, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello, nil
}

func (h *readinessHub) DeviceCall(_ context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if p.Device == assistant.DeviceAll && p.Method == assistant.DeviceDevicesList {
		return json.Marshal(map[string]any{"devices": h.devices})
	}
	return nil, errors.New("the test hub has no node connection")
}

func (*readinessHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*readinessHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (*readinessHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{OK: true}, nil
}
func (*readinessHub) Broadcast(context.Context, assistant.Broadcast) {}
func (*readinessHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{OK: true}, nil
}
func (*readinessHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*readinessHub) Tell(string, any) error                                   { return nil }

// readinessDevicesHost waits for the real device layer to report its initial machine list.
type readinessDevicesHost struct {
	reported chan struct{}
	once     sync.Once
}

func (*readinessDevicesHost) Call(context.Context, string, any, any) error {
	return errors.New("the test hub has no node connection")
}

func (h *readinessDevicesHost) Notify(event string, _ any) error {
	if event == devicewire.EventState {
		h.once.Do(func() { close(h.reported) })
	}
	return nil
}

func newReadinessService(t *testing.T, hub assistant.Hub, d *devices.Devices) *assistant.Service {
	t.Helper()
	store := &platformtest.MemStore{}
	s := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: d,
		Trust:   d,
		Store:   func() assistant.Store { return store },
		Logf:    func(string, ...any) {},
	})
	t.Cleanup(s.Close)
	return s
}

func getReadiness(t *testing.T, s *assistant.Service, query, lang string) readiness.Readiness {
	t.Helper()
	target := "/api/v1/assistant/readiness"
	if query != "" {
		target += "?" + query
	}
	req := httptest.NewRequest(http.MethodGet, target, nil)
	if lang != "" {
		req.Header.Set("Accept-Language", lang)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("readiness: %d %s", w.Code, w.Body.String())
	}
	var out readiness.Readiness
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("readiness: %s", w.Body.String())
	}
	return out
}

func readinessStep(t *testing.T, r readiness.Readiness, id string) readiness.ReadinessStep {
	t.Helper()
	for _, st := range r.Steps {
		if st.ID == id {
			return st
		}
	}
	t.Fatalf("no step %s in %+v", id, r.Steps)
	return readiness.ReadinessStep{}
}

func serveJSON(t *testing.T, s *assistant.Service, method, path, lang, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set(assistantwire.RoleHeader, "full")
	if lang != "" {
		req.Header.Set("Accept-Language", lang)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s %s: %s", method, path, w.Body.String())
	}
	return w.Code, out
}

// The hub hands every pending ID to a manager, including computers another manager owns. Readiness must take
// names only from its own device layer, and follow a new handover immediately after confirmation.
func TestReadinessPendingDeviceHandover(t *testing.T) {
	host := &readinessDevicesHost{reported: make(chan struct{})}
	d := devices.New(devices.Options{Hub: host})
	cfg := devicewire.Config{HubID: "test-hub", Machines: []json.RawMessage{
		json.RawMessage(`{"id":"own-laptop","name":"Example Laptop","kind":"link"}`),
	}, Pending: []string{"another-manager", "own-laptop"}}
	d.Configure(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = d.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("device layer did not stop")
		}
	})
	select {
	case <-host.reported:
	case <-time.After(5 * time.Second):
		t.Fatal("device layer did not report its machines")
	}

	f := &readinessHub{}
	s := newReadinessService(t, f, d)
	check := func(wantCode, wantMachine string) {
		t.Helper()
		r := getReadiness(t, s, "probe=1", "en")
		step := readinessStep(t, r, readiness.StepComputer)
		if r.Ready || r.Mode != readiness.ReadinessSetup || step.Code != wantCode || step.Machine != wantMachine || r.Probe != nil {
			t.Fatalf("readiness after handover: %+v", r)
		}
		if wantMachine != "" && (r.Machine == nil || r.Machine.ID != wantMachine || r.Machine.Name != "Example Laptop") {
			t.Fatalf("readiness lost the owned computer's identity: %+v", r.Machine)
		}
		if wantCode == proto.CodeMachinePending && (step.Action == nil || step.Action.ID != "confirm_computer") {
			t.Fatalf("pending action: %+v", step)
		}
	}
	check(proto.CodeMachinePending, "own-laptop")
	status, body := serveJSON(t, s, "POST", "/api/v1/assistant/conversations", "en", `{"prompt":"Hello","main":true}`)
	if status != 409 || body["code"] != proto.CodeMachinePending {
		t.Fatalf("starting before confirmation: %d %v", status, body)
	}

	// A failed trust read must not keep offering the previous confirmation target.
	cfg.PendingUnknown = true
	d.Configure(cfg)
	check(proto.CodeNoMachine, "")
	// Another manager's pending computer does not become this manager's confirmation target.
	cfg.PendingUnknown, cfg.Pending = false, []string{"another-manager"}
	d.Configure(cfg)
	check(proto.CodeNoMachine, "")

	cfg.Pending = []string{"another-manager", "own-laptop"}
	d.Configure(cfg)
	check(proto.CodeMachinePending, "own-laptop")
	// Confirmation changes the handover and the hub's filtered list. The same computer may still be offline.
	cfg.Pending = []string{"another-manager"}
	d.Configure(cfg)
	f.mu.Lock()
	f.hello.Assistant.MachineID = "own-laptop"
	f.devices = []assistant.Device{{ID: "own-laptop", Name: "Example Laptop", Kind: "link"}}
	f.mu.Unlock()
	check(readiness.CodeNodeUnreachable, "own-laptop")
}
