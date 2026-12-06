//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type devicesCacheHub struct {
	*fakeHub
	reads atomic.Int32
	list  func(read int32) (json.RawMessage, error)
}

func (h *devicesCacheHub) DeviceCall(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
	if p.Device == DeviceAll && p.Method == DeviceDevicesList {
		read := h.reads.Add(1)
		if h.list != nil {
			return h.list(read)
		}
	}
	return h.fakeHub.DeviceCall(ctx, p)
}

func newDevicesCacheService(t *testing.T) (*Service, *devicesCacheHub) {
	t.Helper()
	h := &devicesCacheHub{fakeHub: newFakeHub()}
	s := New(Options{Hub: h, Logf: testLogf(t)})
	now := time.Now()
	s.devicesList = devicelist.New[devicesListReply](func() time.Time { return now })
	return s, h
}

func devicesCacheReply(name string, online bool) (json.RawMessage, error) {
	return json.Marshal(devicesListReply{
		Devices:     []Device{{ID: "server", Name: name, Online: online, Reachable: online}},
		PhoneOnline: online,
		Apps:        []ClientApp{{Platform: "ios", Version: name}},
	})
}

func requireCachedDevice(t *testing.T, s *Service, ctx context.Context, name string, online bool) {
	t.Helper()
	if d, ok := s.device(ctx, "server"); !ok || d.Name != name || d.Online != online || d.Reachable != online {
		t.Fatalf("device = %+v, found %v; want %s with online and reachable %v", d, ok, name, online)
	}
}

func TestDevicesListCacheReturnsCopies(t *testing.T) {
	s, h := newDevicesCacheService(t)
	ctx := withCachedDevices(t.Context())
	h.list = func(int32) (json.RawMessage, error) { return devicesCacheReply("host-a", true) }
	s.devices(ctx)[0].Name = "changed by caller"
	devices, phone, apps := s.devicesAndPhone(ctx)
	if devices[0].Name != "host-a" || !phone || apps[0].Version != "host-a" {
		t.Fatalf("cached reply = %+v, %v, %+v", devices, phone, apps)
	}
	devices[0].Name, apps[0].Version = "changed by caller", "changed by caller"
	if again, _, apps := s.devicesAndPhone(ctx); again[0].Name != "host-a" || apps[0].Version != "host-a" || h.reads.Load() != 1 {
		t.Fatalf("cached inventory = %+v, %+v after %d reads", again, apps, h.reads.Load())
	}
}

func TestDevicesListCacheFleetChanges(t *testing.T) {
	s, h := newDevicesCacheService(t)
	ctx := withCachedDevices(t.Context())
	now := time.Now()
	s.nodeRecovery.nodeInfoHook = func(string) (string, string, int64, time.Time, bool) {
		return "computer", "", 0, now, true
	}
	online := false
	h.list = func(int32) (json.RawMessage, error) { return devicesCacheReply("computer", online) }
	requireCachedDevice(t, s, ctx, "computer", false)
	online = true
	s.NodeConnected(ctx, "server")
	requireCachedDevice(t, s, ctx, "computer", true)
	online = false
	s.NodeDetached("server")
	requireCachedDevice(t, s, ctx, "computer", false)
	if got := h.reads.Load(); got != 3 {
		t.Fatalf("devices.list calls = %d; want one per connection state", got)
	}
}

func TestDevicesListCacheRedeploy(t *testing.T) {
	s, h := newDevicesCacheService(t)
	h.devices = []Device{{ID: "server", Name: "computer", Online: true, Reachable: true}}
	d := &machineRedeployDevices{fleetDevs: newFleetDevs(), results: make(map[string]error)}
	s.devs = d
	ctx := t.Context()
	cached := withCachedDevices(ctx)
	version := func(want string) {
		t.Helper()
		if m, ok := s.device(cached, "server"); !ok || m.Version != want {
			t.Fatalf("device = %+v, found %v; want version %q", m, ok, want)
		}
	}
	version("")
	d.results["server"] = errors.New("redeploy failed")
	if _, err := s.toolMachineRedeploy(ctx, "other", json.RawMessage(`{"machine":"server"}`)); err == nil {
		t.Fatal("redeploy should fail")
	}
	h.mu.Lock()
	h.devices[0].Version = "new"
	h.mu.Unlock()
	version("")
	delete(d.results, "server")
	if _, err := s.toolMachineRedeploy(ctx, "other", json.RawMessage(`{"machine":"server"}`)); err != nil {
		t.Fatal(err)
	}
	version("new")
}

type devicesCacheConfigWriter struct {
	fakeDevices
	err error
}

func (d *devicesCacheConfigWriter) Request(_ context.Context, method string, _ json.RawMessage) (any, bool, error) {
	switch method {
	case devicewire.MethodMachinesPut, devicewire.MethodMachinesRemove, devicewire.MethodEnginePut:
		return nil, true, d.err
	}
	return nil, false, nil
}

func (*devicesCacheConfigWriter) Event(name string, _ json.RawMessage) bool {
	return name == devicewire.EventConfig
}

func TestDevicesListCacheMachineWrite(t *testing.T) {
	for _, method := range []string{devicewire.MethodMachinesPut, devicewire.MethodMachinesRemove, devicewire.MethodEnginePut} {
		t.Run(method, func(t *testing.T) {
			s, h := newDevicesCacheService(t)
			ctx := t.Context()
			cached := withCachedDevices(ctx)
			d := &devicesCacheConfigWriter{err: errors.New("write failed")}
			b := NewBusHub(BusOptions{Devices: d})
			b.svc = s
			b.markHelloed()
			name := "first"
			h.list = func(int32) (json.RawMessage, error) { return devicesCacheReply(name, true) }
			requireCachedDevice(t, s, cached, "first", true)
			if _, err := b.request(ctx, method, json.RawMessage(`{}`)); err == nil {
				t.Fatal("machine write should fail")
			}
			name = "second"
			requireCachedDevice(t, s, cached, "first", true)
			d.err = nil
			if _, err := b.request(ctx, method, json.RawMessage(`{}`)); err != nil {
				t.Fatal(err)
			}
			requireCachedDevice(t, s, cached, "second", true)
			if got := h.reads.Load(); got != 2 {
				t.Fatalf("devices.list calls = %d; want a read only after the successful write", got)
			}
		})
	}
}

func TestDevicesListCacheBusUpdates(t *testing.T) {
	s, h := newDevicesCacheService(t)
	ctx := t.Context()
	cached := withCachedDevices(ctx)
	b := NewBusHub(BusOptions{Devices: &devicesCacheConfigWriter{}})
	b.svc, b.ctx = s, ctx
	name := "first"
	h.list = func(int32) (json.RawMessage, error) { return devicesCacheReply(name, true) }
	params := json.RawMessage(`{}`)
	requireCachedDevice(t, s, cached, "first", true)
	name = "after config"
	b.Client().OnConnecting()(devicewire.EventConfig, params)
	requireCachedDevice(t, s, cached, name, true)
	name = "after update"
	if err := b.event(ctx, busEvent{name: assistantwire.EventUpdated, params: params}); err != nil {
		t.Fatal(err)
	}
	requireCachedDevice(t, s, cached, name, true)
	name = "after hello"
	if err := b.onHello(params); err != nil {
		t.Fatal(err)
	}
	requireCachedDevice(t, s, cached, name, true)
	if got := h.reads.Load(); got != 4 {
		t.Fatalf("devices.list calls = %d; want one read per inventory state", got)
	}
}

func TestDevicesListCacheLinkChanges(t *testing.T) {
	s, h := newDevicesCacheService(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	cached := withCachedDevices(ctx)
	client := &bus.Client{Hub: "http://hub.example.com", HelloMethod: assistantwire.MethodHello, Uncompressed: true, HTTPClient: &http.Client{
		Transport: devicesCacheBusTransport(func(w http.ResponseWriter, r *http.Request) {
			ws, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer ws.CloseNow()
			conn := bus.NewConn(ctx, ws)
			peer := rpc.New("hub", conn)
			peer.OnRequest = func(context.Context, string, json.RawMessage) (any, error) { return struct{}{}, nil }
			_ = peer.Serve(ctx, conn)
		}),
	}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = client.Run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()
	if err := client.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	host := lazyHost{c: func() *bus.Client { return client }, devicesChanged: s.invalidateDevicesList}

	name := "first"
	h.list = func(int32) (json.RawMessage, error) { return devicesCacheReply(name, true) }
	requireCachedDevice(t, s, cached, name, true)
	for _, method := range []string{devicewire.MethodRename, devicewire.MethodLinkSwitchBegin, devicewire.MethodLinkSwitchEnd} {
		t.Run(method, func(t *testing.T) {
			name = method
			if err := host.Call(ctx, method, nil, nil); err != nil {
				t.Fatal(err)
			}
			requireCachedDevice(t, s, cached, name, true)
		})
	}
	if got := h.reads.Load(); got != 4 {
		t.Fatalf("devices.list calls = %d; want one read per inventory state", got)
	}
}

// Upgrade the test bus over an in-memory pipe without a listener.
type devicesCacheBusTransport http.HandlerFunc

func (h devicesCacheBusTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	client, server := net.Pipe()
	w := &devicesCacheBusWriter{ResponseRecorder: httptest.NewRecorder(), conn: server, ready: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer server.Close()
		h(w, r)
	}()
	select {
	case <-w.ready:
		return &http.Response{StatusCode: w.Code, Header: w.Header().Clone(), Body: client}, nil
	case <-done:
		_ = client.Close()
		return w.Result(), nil
	}
}

type devicesCacheBusWriter struct {
	*httptest.ResponseRecorder
	conn  net.Conn
	ready chan struct{}
}

func (w *devicesCacheBusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	close(w.ready)
	return w.conn, bufio.NewReadWriter(bufio.NewReader(w.conn), bufio.NewWriter(w.conn)), nil
}

func TestDevicesListCacheSkipsErrors(t *testing.T) {
	s, h := newDevicesCacheService(t)
	ctx := withCachedDevices(t.Context())
	h.list = func(read int32) (json.RawMessage, error) {
		if read == 1 {
			// Decoding can fail after some fields have already been filled.
			return json.RawMessage(`{"devices":[{"id":"server"}],"phone_online":"invalid","apps":[{"platform":"ios"}]}`), nil
		}
		return devicesCacheReply("recovered", true)
	}
	if d, phone, apps := s.devicesAndPhone(ctx); len(d) != 0 || phone || len(apps) != 0 {
		t.Fatalf("failed devices.list returned %+v, %v, %+v", d, phone, apps)
	}
	requireCachedDevice(t, s, ctx, "recovered", true)
	requireCachedDevice(t, s, ctx, "recovered", true)
	if got := h.reads.Load(); got != 2 {
		t.Fatalf("devices.list calls = %d; want 2", got)
	}
}

func TestDevicesListCacheTaskViewMemo(t *testing.T) {
	s, h := newDevicesCacheService(t)
	ctx := t.Context()
	first := withTaskViewMemo(ctx)
	name := "first"
	h.list = func(int32) (json.RawMessage, error) { return devicesCacheReply(name, true) }
	requireCachedDevice(t, s, first, "first", true)
	name = "second"
	requireCachedDevice(t, s, withTaskViewMemo(ctx), "first", true)
	s.invalidateDevicesList()
	requireCachedDevice(t, s, withTaskViewMemo(ctx), "second", true)
	requireCachedDevice(t, s, first, "first", true)
	if devices, phone, apps := s.devicesAndPhone(first); len(devices) != 1 || devices[0].Name != "first" ||
		!phone || len(apps) != 1 || apps[0].Version != "first" {
		t.Fatalf("memoized inventory = %+v, %v, %+v; want first reply", devices, phone, apps)
	}
	if got := h.reads.Load(); got != 2 {
		t.Fatalf("devices.list calls = %d; want 2", got)
	}
}

func TestDevicesListCacheAssistantView(t *testing.T) {
	s, h := newDevicesCacheService(t)
	h.withMachine()
	h.devices = []Device{{ID: "server", Name: "local", Online: true}, {ID: "other", Name: "remote", Online: true}}
	h.sessions["server"] = []proto.Session{{SessionID: "local-chat", MachineID: "server", Assistant: true}}
	h.sessions["other"] = []proto.Session{{SessionID: "remote-chat", MachineID: "other", Assistant: true}}

	w := serve(s, http.MethodGet, "/api/v1/assistant", "")
	var view assistantView
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &view) != nil {
		t.Fatalf("profile response = %d %s", w.Code, w.Body)
	}
	if len(view.Conversations) != 2 || view.Conversations[0].SessionID != "local-chat" ||
		view.Conversations[1].SessionID != "remote-chat" {
		t.Fatalf("profile conversations = %+v; want one from each machine", view.Conversations)
	}
	if got := h.reads.Load(); got != 1 {
		t.Fatalf("profile made %d devices.list calls; want 1", got)
	}
}

func TestDevicesListCacheReadRoutes(t *testing.T) {
	for _, route := range []struct{ name, path, want string }{
		{"launchers", "/api/v1/launchers", `"sync":`},
		{"machine-launchers", "/api/v1/machines/server/launchers", `"launchers":`},
		{"readiness", "/api/v1/assistant/readiness", `"name":"host-a"`},
		{"main-runtime", "/api/v1/assistant?view=main-runtime", `"state":"offline"`},
		{"models", "/api/v1/machines/server/launchers/claude/models", "example-model"},
	} {
		t.Run(route.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, h := newDevicesCacheService(t)
				h.withMachine()
				h.devices = []Device{{ID: "server", Name: "host-a", Online: route.name != "main-runtime", Version: "old"}}
				h.launcherList = []proto.Launcher{{Name: "claude"}}
				h.agentModels = map[string][]proto.AgentModel{"claude": {{ID: "example-model", Name: "Example Model"}}}
				if route.name == "main-runtime" {
					if _, err := s.updateSettings(t.Context(), func(v *Settings) error {
						v.Main, v.MainMachineID = "main-chat", "server"
						return nil
					}); err != nil {
						t.Fatal(err)
					}
				}
				for range 2 {
					w := serve(s, http.MethodGet, route.path, "")
					if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), route.want) {
						t.Fatalf("GET %s = %d %s; want %q", route.path, w.Code, w.Body, route.want)
					}
					synctest.Wait() // Include launcher refreshes started by the GET.
					if got := h.reads.Load(); got != 1 {
						t.Fatalf("devices.list calls = %d; want 1", got)
					}
				}
			})
		})
	}
}

func TestDevicesListCacheItemsRelay(t *testing.T) {
	s, h := newDevicesCacheService(t)
	h.withMachine()
	h.sessions["server"] = []proto.Session{{SessionID: "main-chat", Assistant: true, Rev: 1}}
	st := newMemHistoryStore()
	s.setStore(func() Store { return st })
	if err := st.PutConversationPage(t.Context(), db.ConversationPage{
		MachineID: "server", SessionID: "main-chat", History: "h1", Revision: 1, ThroughSeq: 1, Tail: true,
		Items: []proto.Item{{ID: "u1", Seq: 1, Kind: proto.KindText, Role: "user", Text: "hello"}},
	}); err != nil {
		t.Fatal(err)
	}
	b := NewBusHub(BusOptions{Devices: &fakeDevices{}})
	b.svc = s
	b.markHelloed()
	p := json.RawMessage(`{"machine_id":"server","method":"session.items","params":{"session_id":"main-chat","lazy_images":true}}`)
	for range 2 {
		out, err := b.request(t.Context(), devicewire.MethodReadCall, p)
		raw, ok := out.(json.RawMessage)
		var page historyPage
		if err != nil || !ok || json.Unmarshal(raw, &page) != nil || len(page.Items) != 1 || page.Items[0].ID != "u1" {
			t.Fatalf("items relay = %s, %v", raw, err)
		}
		if got := h.reads.Load(); got != 1 {
			t.Fatalf("devices.list calls = %d; want 1", got)
		}
	}
}

func TestDevicesListCacheProfileWriteReadsLive(t *testing.T) {
	s, h := newDevicesCacheService(t)
	h.devices = []Device{{ID: "server", Name: "host-a", Online: true, Reachable: true}}
	requireCachedDevice(t, s, withCachedDevices(t.Context()), "host-a", true)
	h.devices = []Device{}
	w := serve(s, http.MethodPut, "/api/v1/assistant", `{"machine_id":"server"}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "unknown machine") {
		t.Fatalf("settings write = %d %s; want unknown machine", w.Code, w.Body)
	}
	if got := h.reads.Load(); got != 2 {
		t.Fatalf("devices.list calls = %d; want warm-up and a live write check", got)
	}
}

func TestDevicesListCacheProviderModelsSelectsLiveMachine(t *testing.T) {
	s, h := newDevicesCacheService(t)
	h.withMachine()
	h.sessions["other"] = nil
	h.launcherList = []proto.Launcher{{Name: "claude"}}
	for i, machine := range []string{"server", "other"} {
		h.devices = []Device{{ID: machine, Online: true}}
		w := serve(s, http.MethodGet, "/api/v1/model-config/providers/launcher.claude/models?machine=server", "")
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"machine":"`+machine+`"`) {
			t.Fatalf("provider models = %d %s; want machine %q", w.Code, w.Body, machine)
		}
		if got := h.reads.Load(); got != int32(i+1) {
			t.Fatalf("devices.list calls = %d; want one live list per request", got)
		}
	}
}

func TestDevicesListCacheExternalAdvertisementReadsLive(t *testing.T) {
	s, h := newDevicesCacheService(t)
	h.withMachine()
	h.devices = []Device{{ID: "server", Online: true, ExternalInventory: true}}
	ctx := withRequestDeviceMemo(withCachedDevices(t.Context()))
	d, ok := s.device(ctx, "server")
	if !ok || !d.ExternalInventory {
		t.Fatalf("cached device = %+v, found %v; want an enabled adapter", d, ok)
	}
	h.devices[0].ExternalInventory = false
	h.answerNode(DeviceLaunchersList, func(string, json.RawMessage) (any, error) {
		t.Error("sent a source request after the node disabled its adapter")
		return nil, errors.New("unexpected source request")
	})
	var re *rpc.Error
	if err := s.models().SyncExternalDirectory(ctx, d, false); !errors.As(err, &re) || re.Code != "adapter_disabled" || h.reads.Load() != 2 {
		t.Fatalf("external directory = %v after %d inventory reads; want adapter_disabled after 2 reads", err, h.reads.Load())
	}
}
