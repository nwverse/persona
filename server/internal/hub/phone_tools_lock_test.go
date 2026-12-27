package hub

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// stalledToolsStore is a store whose phone tool write waits: for release, or for its context to end.
type stalledToolsStore struct {
	*meshStore
	started chan struct{}
	release chan struct{}
}

func (s *stalledToolsStore) ReplacePhoneTools(ctx context.Context, _ db.PhoneToolRegistration) error {
	close(s.started)
	select {
	case <-s.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func lockWithin(t *testing.T, h *Hub, d time.Duration) bool {
	t.Helper()
	got := make(chan struct{})
	go func() { h.mu.Lock(); h.mu.Unlock(); close(got) }()
	select {
	case <-got:
		return true
	case <-time.After(d):
		return false
	}
}

// A phone registering its tools while the database stalls holds up neither the hub's other work (broadcasts, client
// messages: all under h.mu) nor itself for good (#5358).
func TestPhoneToolsWriteStallsNothingElse(t *testing.T) {
	old := phoneToolsTimeout
	phoneToolsTimeout = 300 * time.Millisecond
	t.Cleanup(func() { phoneToolsTimeout = old })
	h := newTestHub(t)
	st := &stalledToolsStore{meshStore: newMeshStore(), started: make(chan struct{}), release: make(chan struct{})}
	h.store = st
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.setPhoneTools(db.PhoneToolRegistration{DeviceID: "d1", Tools: []proto.Tool{{Name: "phone_device_info"}}})
		h.waitHelloWrites()
	}()
	<-st.started
	if !lockWithin(t, h, time.Second) {
		close(st.release)
		<-done
		t.Fatal("h.mu is held while the phone tools are written")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		close(st.release)
		t.Fatal("the write did not give up at its timeout")
	}
	if got := h.phoneToolList(); len(got) != 2 || got[0].Name != "phone_write_queue_list" || got[1].Name != "phone_write_queue_cancel" {
		t.Fatalf("a registration that was not saved is listed: %+v", got)
	}
}

// A credential revoked while its phone's tools were being written does not get them listed afterwards.
func TestPhoneToolsRevokedDuringTheWrite(t *testing.T) {
	h := newTestHub(t)
	st := &stalledToolsStore{meshStore: newMeshStore(), started: make(chan struct{}), release: make(chan struct{})}
	h.store = st
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.setPhoneTools(db.PhoneToolRegistration{DeviceID: "d1", CredentialID: "dev_1", Tools: []proto.Tool{{Name: "phone_device_info"}}})
		h.waitHelloWrites()
	}()
	<-st.started
	revoked := make(chan struct{})
	go func() { h.revoked("dev_1"); close(revoked) }()
	select {
	case <-revoked:
	case <-time.After(2 * time.Second):
		close(st.release)
		t.Fatal("revoking waits for the phone tool write")
	}
	close(st.release)
	<-done
	if got := h.phoneToolList(); len(got) != 2 || got[0].Name != "phone_write_queue_list" || got[1].Name != "phone_write_queue_cancel" {
		t.Fatalf("a revoked device's tools are listed: %+v", got)
	}
}

// appsGateStore holds up the read of the apps' list, the first book the device hints come from.
type appsGateStore struct {
	*primaryQueueStore
	started, release chan struct{}
}

func (s *appsGateStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == clientAppsSetting {
		close(s.started)
		<-s.release
	}
	return s.primaryQueueStore.Setting(ctx, key, out)
}

// Choosing a phone reads the apps' and the pushes' books before it takes h.mu (their callbacks may take it): while the
// first of them is held up, h.mu is free.
func TestPhoneRoutingReadsDeviceHintsOutsideTheHubLock(t *testing.T) {
	const tool = "phone_health_write_sample"
	for name, route := range map[string]func(*Hub){
		"tool list":        func(h *Hub) { h.phoneToolList() },
		"client":           func(h *Hub) { h.phoneClient(tool) },
		"client of":        func(h *Hub) { h.phoneClientOf(tool, "") },
		"client preferred": func(h *Hub) { h.phoneClientPreferring(tool, "dev_iphone") },
		"primary":          func(h *Hub) { h.primaryPhoneFor(tool) },
		"queued write":     func(h *Hub) { h.queuedWriteClient(tool) },
		"enqueue":          func(h *Hub) { h.enqueuePhoneWrite(context.Background(), tool, nil) },
		"without the tool": func(h *Hub) { h.connectedPhoneWithout(tool) },
		"wake":             func(h *Hub) { h.requestPhoneWake(tool) },
		"only iPads":       func(h *Hub) { h.onlyIPadConnectedForHealth() },
	} {
		t.Run(name, func(t *testing.T) {
			h, store, _ := primaryPhoneHub(t, tool)
			gate := &appsGateStore{store, make(chan struct{}), make(chan struct{})}
			h.store, h.apps.loaded = gate, false
			done := make(chan struct{})
			go func() { route(h); close(done) }()
			<-gate.started
			if !lockWithin(t, h, 2*time.Second) {
				t.Error("h.mu is held while the device hints are read")
			}
			close(gate.release)
			<-done
		})
	}
}

// Which kind of device a client or a registration is, from what it said itself, the last hello of its credential, the
// apps' list and the kind it registered for pushes.
func TestPhoneDeviceKinds(t *testing.T) {
	h := newTestHub(t)
	h.apps.loaded, h.apps.byCred = true, map[string]assistantwire.ClientApp{"a": {OS: " iPadOS 26.0 "}, "b": {OS: "iOS 26.0"}, "blank": {OS: " "}}
	h.push.devices = map[string]Device{"1": {Kind: " iPad ", DeviceID: "push-1", CredentialID: "p"}, "2": {Kind: "iphone", DeviceID: "push-2", CredentialID: "q"}, "3": {Kind: "ipad"}}
	h.clientOS = map[string]string{"b": "iPadOS", "c": "Android"}
	hints := h.phoneDeviceHints()
	if len(hints.appsOS) != 2 || hints.appsOS["a"] != "iPadOS 26.0" || len(hints.pushPad) != 2 || !hints.pushPad["push-1"] || !hints.pushPad["p"] {
		t.Fatalf("hints = %+v", hints)
	}
	for _, c := range []struct {
		said, cred, device, os string
		iPad, iPhone           bool
	}{
		{"iOS", "a", "", "iOS", false, true},              // its own word first
		{"", "b", "", "iPadOS", true, false},              // then the last hello
		{"", "a", "", "iPadOS 26.0", true, false},         // then the apps' list
		{"", "c", "", "Android", false, false},            //
		{"", "", "", "", false, false},                    // nothing known
		{"", "nobody", "", "", false, false},              //
		{"iOS", "p", "", "iOS", true, false},              // the push kind overrules, by credential
		{"iOS", "x", "push-1", "iOS", true, false},        // and by push id
		{"iOS", "q", "push-2", "iOS", false, true},        //
		{" ios 26", "x", "", "ios 26", false, true},       //
		{"iPadOSish", "x", "", "iPadOSish", false, false}, //
	} {
		cl := &client{device: c.cred, phoneID: c.device}
		cl.meta.OS.Name = c.said
		if os, iPad, iPhone := h.clientOSLocked(cl, hints), h.isClientIPadLocked(cl, hints), h.isClientIOSPhoneLocked(cl, hints); os != c.os || iPad != c.iPad || iPhone != c.iPhone {
			t.Errorf("client %+v: %q %v %v", c, os, iPad, iPhone)
		}
		cl.phoneID, cl.pushDevice = "", c.device
		if h.isClientIPadLocked(cl, hints) != c.iPad {
			t.Errorf("client %+v by its push device: not %v", c, c.iPad)
		}
		if c.said != "" {
			continue // a registration says nothing itself
		}
		r := db.PhoneToolRegistration{DeviceID: c.device, CredentialID: c.cred}
		if os, iPad, iPhone := h.regOSLocked(r, hints), h.isRegIPadLocked(r, hints), h.isRegIOSPhoneLocked(r, hints); os != c.os || iPad != c.iPad || iPhone != c.iPhone {
			t.Errorf("registration %+v: %q %v %v", c, os, iPad, iPhone)
		}
	}
}

// Only iPads: one is connected and nothing else that could be a phone is connected, registered or known. The name is
// the connected iPad's that was active last, a real one before a simulator.
func TestOnlyIPadsConnected(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*Hub, *client)
		want   string
		only   bool
	}{
		"two iPads":             {func(*Hub, *client) {}, "Second", true},
		"the other active last": {func(_ *Hub, first *client) { first.activeAt = time.Now().Add(time.Hour) }, "First", true},
		"a simulator goes last": {func(_ *Hub, first *client) { first.activeAt, first.sim = time.Now().Add(time.Hour), true }, "Second", true},
		"an iPhone registered":  {func(h *Hub, _ *client) { h.phoneTools["x"] = db.PhoneToolRegistration{CredentialID: "x"} }, "", false},
		"an iPhone said hello":  {func(h *Hub, _ *client) { h.clientOS["x"] = "iOS" }, "", false},
		"an Android said hello": {func(h *Hub, _ *client) { h.clientOS["x"] = "Android 16" }, "", false},
		"a Mac said hello":      {func(h *Hub, _ *client) { h.clientOS["x"] = "macOS" }, "Second", true},
		"an iPhone in the apps": {func(h *Hub, _ *client) { h.apps.byCred["x"] = assistantwire.ClientApp{OS: "iOS 26.0"} }, "", false},
		"a revoked one": {func(h *Hub, _ *client) {
			h.clientOS["gone"], h.apps.byCred["gone"] = "iOS", assistantwire.ClientApp{OS: "iOS"}
		}, "Second", true},
		"something else is here": {func(_ *Hub, first *client) { first.meta.OS.Name = "Android" }, "", false},
		"nobody is here":         {func(h *Hub, _ *client) { h.mu.Lock(); clear(h.clients); h.mu.Unlock() }, "", false},
	} {
		h := newTestHub(t)
		h.apps.loaded, h.apps.byCred, h.clientOS = true, map[string]assistantwire.ClientApp{}, map[string]string{}
		h.devtok.revokedIDs, h.phoneTools = map[string]time.Time{"gone": time.Now()}, map[string]db.PhoneToolRegistration{}
		var first *client
		for i, n := range []string{"First", "Second"} {
			cl := &client{hub: h, name: n, phone: true, activeAt: time.Now().Add(time.Duration(i) * time.Minute), done: make(chan struct{})}
			cl.meta.OS.Name = "iPadOS"
			addTestClient(h, cl)
			if i == 0 {
				first = cl
			}
		}
		c.change(h, first)
		if got, only := h.onlyIPadConnectedForHealth(); got != c.want || only != c.only {
			t.Errorf("%s: %q %v, want %q %v", name, got, only, c.want, c.only)
		}
	}
}
