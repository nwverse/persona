package local

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

func newBridgeTab(t *testing.T, remote, allowPrivate bool) (*previewTab, *nopWriteCloser, *nopWriteCloser) {
	t.Helper()
	in, browser := io.Pipe()
	t.Cleanup(func() {
		_ = browser.Close()
		_ = in.Close()
	})
	wire, panel := &nopWriteCloser{}, &nopWriteCloser{}
	cdp := newCDPConn(in, wire, nil)
	tab := &previewTab{
		b:            &previewBrowser{cdp: cdp},
		conn:         panel,
		wake:         make(chan struct{}, 1),
		vp:           previewViewport{w: 600, h: 800, dpr: 1},
		remote:       remote,
		allowPrivate: allowPrivate,
	}
	return tab, wire, panel
}

func drainPostedInput(tab *previewTab) int {
	count := 0
	for _, item := range tab.take() {
		if item.in != nil {
			tab.fromWeb(item.in)
			count++
		}
	}
	return count
}

func TestRemoteBrowserArgsKeepGuestWebRTCIsolation(t *testing.T) {
	args := remoteBrowserArgs("/tmp/profile", "127.0.0.1:12345")
	for _, flag := range []string{
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--disable-quic",
		"--proxy-server=http://127.0.0.1:12345",
		"--proxy-bypass-list=<-loopback>",
	} {
		if !slices.Contains(args, flag) {
			t.Fatalf("remoteBrowserArgs missing %q: %v", flag, args)
		}
	}
}

func TestPreviewInputBridgeParityWithWebInput(t *testing.T) {
	cases := []struct {
		name      string
		remote    bool
		allow     bool
		webJSON   string // message on the existing preview stream
		inputJSON string // equivalent DataChannel message
		setup     func(*previewTab)
	}{
		{
			name:      "mouse down",
			webJSON:   `{"t":"mouse","type":"down","x":10,"y":20,"button":"left","buttons":1,"clicks":1}`,
			inputJSON: `{"t":"mouse","type":"down","x":10,"y":20,"button":"left","buttons":1,"clicks":1}`,
		},
		{
			name:      "mouse up",
			webJSON:   `{"t":"mouse","type":"up","x":12,"y":22,"button":"left","buttons":0}`,
			inputJSON: `{"t":"mouse","type":"up","x":12,"y":22,"button":"left","buttons":0}`,
		},
		{
			name:      "mouse move",
			webJSON:   `{"t":"mouse","type":"move","x":14,"y":24,"button":"none","buttons":1}`,
			inputJSON: `{"t":"mouse","type":"move","x":14,"y":24,"button":"none","buttons":1}`,
		},
		{
			name:      "wheel",
			webJSON:   `{"t":"wheel","x":10,"y":20,"dx":0,"dy":120,"mods":8}`,
			inputJSON: `{"t":"wheel","x":10,"y":20,"dx":0,"dy":120,"mods":8}`,
		},
		{
			name:      "key down with text",
			webJSON:   `{"t":"key","type":"down","key":"a","code":"KeyA","key_code":65,"text":"a","location":0}`,
			inputJSON: `{"t":"key","type":"down","key":"a","code":"KeyA","key_code":65,"text":"a","location":0}`,
		},
		{
			name:      "key up",
			webJSON:   `{"t":"key","type":"up","key":"a","code":"KeyA","key_code":65}`,
			inputJSON: `{"t":"key","type":"up","key":"a","code":"KeyA","key_code":65}`,
		},
		{
			name:      "text",
			webJSON:   `{"t":"text","text":"hello world"}`,
			inputJSON: `{"t":"text","text":"hello world"}`,
		},
		{
			name:      "reload",
			webJSON:   `{"t":"reload"}`,
			inputJSON: `{"t":"reload"}`,
		},
		{
			name:      "dialog",
			webJSON:   `{"t":"dialog","accept":true,"text":"ok"}`,
			inputJSON: `{"t":"dialog","accept":true,"text":"ok"}`,
		},
		{
			name:      "resize maps to size",
			webJSON:   `{"t":"size","w":500,"h":600,"dpr":2,"mobile":true}`,
			inputJSON: `{"t":"resize","w":500,"h":600,"dpr":2,"mobile":true}`,
		},
		{
			name:      "select close",
			webJSON:   `{"t":"select_close","id":7}`,
			inputJSON: `{"t":"select_close","id":7}`,
			setup:     func(tab *previewTab) { tab.selectID = 7; tab.selectToken = 3 },
		},
		{
			name:      "select choose",
			webJSON:   `{"t":"select_choose","id":3,"index":0}`,
			inputJSON: `{"t":"select_choose","id":3,"index":0}`,
			setup: func(tab *previewTab) {
				tab.selectID, tab.selectToken, tab.selectValid = 3, 11, map[int]struct{}{0: {}}
			},
		},
		{
			name:      "local nav external policy",
			webJSON:   `{"t":"nav","url":"https://example.com/away"}`,
			inputJSON: `{"t":"nav","url":"https://example.com/away"}`,
		},
		{
			name:      "remote nav private blocked",
			remote:    true,
			webJSON:   `{"t":"nav","url":"http://10.0.0.5/"}`,
			inputJSON: `{"t":"nav","url":"http://10.0.0.5/"}`,
		},
		{
			name:      "remote nav metadata blocked even with private allowance",
			remote:    true,
			allow:     true,
			webJSON:   `{"t":"nav","url":"http://169.254.169.254/latest/meta-data/"}`,
			inputJSON: `{"t":"nav","url":"http://169.254.169.254/latest/meta-data/"}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			webTab, webWire, webPanel := newBridgeTab(t, tc.remote, tc.allow)
			bridgeTab, bridgeWire, bridgePanel := newBridgeTab(t, tc.remote, tc.allow)
			var webIn previewIn
			if err := json.Unmarshal([]byte(tc.webJSON), &webIn); err != nil {
				t.Fatal(err)
			}
			var ev nodeproto.PreviewInputEvent
			if err := json.Unmarshal([]byte(tc.inputJSON), &ev); err != nil {
				t.Fatal(err)
			}
			if tc.setup != nil {
				tc.setup(webTab)
				tc.setup(bridgeTab)
			}
			bridge := newPreviewInputBridge()
			if err := bridge.registerPreviewTab("s1", "tab-1", bridgeTab); err != nil {
				t.Fatal(err)
			}
			if err := bridge.DeliverPreviewInput("s1", "tab-1", ev); err != nil {
				t.Fatalf("DeliverPreviewInput: %v", err)
			}
			// Existing web path: readWeb assigns mouseSequence then posts to the tab queue.
			if webIn.T == "mouse" {
				webIn.mouseSequence = webTab.mouseSequence.Add(1)
			}
			webTab.post(tabItem{in: &webIn})
			if got := drainPostedInput(webTab); got != 1 {
				t.Fatalf("web path drained %d inputs, want 1", got)
			}
			if got := drainPostedInput(bridgeTab); got != 1 {
				t.Fatalf("bridge path drained %d inputs, want 1", got)
			}
			if webWire.String() != bridgeWire.String() {
				t.Fatalf("CDP commands differ:\nweb:    %s\nbridge: %s", webWire.String(), bridgeWire.String())
			}
			if webPanel.String() != bridgePanel.String() {
				t.Fatalf("panel messages differ:\nweb:    %s\nbridge: %s", webPanel.String(), bridgePanel.String())
			}
			if tc.name == "local nav external policy" && !strings.Contains(bridgePanel.String(), `"t":"external"`) {
				t.Fatalf("local nav did not reuse external policy: %s", bridgePanel.String())
			}
			if strings.Contains(tc.name, "remote nav") && !strings.Contains(bridgePanel.String(), `"t":"blocked"`) {
				t.Fatalf("remote nav did not reuse remoteTopError policy: %s", bridgePanel.String())
			}
			if strings.Contains(tc.name, "remote nav") && strings.Contains(bridgeWire.String(), "Page.navigate") {
				t.Fatalf("blocked remote nav bypassed policy to CDP: %s", bridgeWire.String())
			}
		})
	}
}

func TestPreviewInputBridgeReusesMouseSequenceAndDeferral(t *testing.T) {
	tab, wire, _ := newBridgeTab(t, false, false)
	bridge := newPreviewInputBridge()
	if err := bridge.registerPreviewTab("s1", "tab-1", tab); err != nil {
		t.Fatal(err)
	}
	// mouseSequence is assigned by the bridge exactly as readWeb does, and dropMouseThrough still drops older input.
	tab.dropMouseThrough = 1
	if err := bridge.DeliverPreviewInput("s1", "tab-1", nodeproto.PreviewInputEvent{Kind: "mouse", Type: "down", X: 1, Y: 2, Button: "left"}); err != nil {
		t.Fatal(err)
	}
	if got := drainPostedInput(tab); got != 1 {
		t.Fatal("first mouse not posted")
	}
	if wire.Len() != 0 {
		t.Fatalf("dropped mouse reached CDP: %s", wire.String())
	}
	if err := bridge.DeliverPreviewInput("s1", "tab-1", nodeproto.PreviewInputEvent{Kind: "mouse", Type: "up", X: 1, Y: 2, Button: "left"}); err != nil {
		t.Fatal(err)
	}
	if got := drainPostedInput(tab); got != 1 {
		t.Fatal("second mouse not posted")
	}
	if got := tab.mouseSequence.Load(); got != 2 {
		t.Fatalf("mouseSequence = %d, want 2", got)
	}
	if wire.Len() == 0 {
		t.Fatal("second mouse was not dispatched to CDP")
	}

	// selectActivating defers pointer/key/select input through the existing fromWeb deferral unchanged.
	deferTab, deferWire, _ := newBridgeTab(t, false, false)
	deferTab.selectActivating = true
	if err := bridge.registerPreviewTab("s1", "tab-2", deferTab); err != nil {
		t.Fatal(err)
	}
	if err := bridge.DeliverPreviewInput("s1", "tab-2", nodeproto.PreviewInputEvent{Kind: "mouse", Type: "down", X: 1, Y: 2, Button: "left"}); err != nil {
		t.Fatal(err)
	}
	if err := bridge.DeliverPreviewInput("s1", "tab-2", nodeproto.PreviewInputEvent{Kind: "select_choose", ID: 1, Index: intPtrValue(0)}); err != nil {
		t.Fatal(err)
	}
	if got := drainPostedInput(deferTab); got != 2 {
		t.Fatalf("deferred input count = %d, want 2", got)
	}
	if len(deferTab.deferredInput) != 2 {
		t.Fatalf("deferredInput = %d, want 2", len(deferTab.deferredInput))
	}
	if deferWire.Len() != 0 {
		t.Fatalf("input during select activation reached CDP: %s", deferWire.String())
	}

	// noteUserInput still clears capture-echo suppression for a real WebRTC input.
	echoTab, _, _ := newBridgeTab(t, false, false)
	echoTab.stillEchoBudget = 3
	echoTab.stillEchoUntil = time.Now().Add(time.Minute)
	if err := bridge.registerPreviewTab("s1", "tab-3", echoTab); err != nil {
		t.Fatal(err)
	}
	if err := bridge.DeliverPreviewInput("s1", "tab-3", nodeproto.PreviewInputEvent{Kind: "text", Text: "x"}); err != nil {
		t.Fatal(err)
	}
	if got := drainPostedInput(echoTab); got != 1 {
		t.Fatal("text input not posted")
	}
	if echoTab.stillEchoBudget != 0 || !echoTab.stillEchoUntil.IsZero() {
		t.Fatalf("noteUserInput not called: budget=%d until=%v", echoTab.stillEchoBudget, echoTab.stillEchoUntil)
	}
}

func intPtrValue(v int) *int { return &v }

func TestPreviewInputBridgeTabLifecycleAndPeerClose(t *testing.T) {
	host := &Host{remote: nil}
	host.bridge = newPreviewInputBridge()
	tab, _, _ := newBridgeTab(t, false, false)
	effective, err := host.bindPreviewTab("v1", "", tab)
	if err != nil {
		t.Fatal(err)
	}
	if effective != defaultPreviewTabID || tab.tabID != defaultPreviewTabID || tab.streamID != "v1" {
		t.Fatalf("default tab binding = %q/%q/%q", effective, tab.streamID, tab.tabID)
	}
	if !host.bridge.HasPreviewTab("v1", defaultPreviewTabID) {
		t.Fatal("bound tab not visible to the bridge")
	}
	if err := host.bridge.registerPreviewTab("v1", defaultPreviewTabID, tab); err == nil {
		t.Fatal("duplicate tab registration accepted")
	}
	if _, err := host.bridge.BindPreviewRTCPeer("v1", "missing", func() {}); !errors.Is(err, errPreviewTabNotFound) {
		t.Fatalf("bind unknown tab = %v, want not found", err)
	}
	closed := 0
	release, err := host.bridge.BindPreviewRTCPeer("v1", defaultPreviewTabID, func() { closed++ })
	if err != nil {
		t.Fatal(err)
	}
	// Binding a second peer is allowed; tab close closes both hooks exactly once.
	secondClosed := 0
	if _, err := host.bridge.BindPreviewRTCPeer("v1", defaultPreviewTabID, func() { secondClosed++ }); err != nil {
		t.Fatal(err)
	}
	release() // peer closed first; its hook is removed
	tab.stopInputBridge()
	if closed != 0 || secondClosed != 1 {
		t.Fatalf("tab close hooks = %d/%d, want 0/1", closed, secondClosed)
	}
	if host.bridge.HasPreviewTab("v1", defaultPreviewTabID) {
		t.Fatal("closed tab still registered")
	}
	if err := host.bridge.DeliverPreviewInput("v1", defaultPreviewTabID, nodeproto.PreviewInputEvent{Kind: "heartbeat"}); !errors.Is(err, errPreviewTabNotFound) {
		t.Fatalf("deliver after tab close = %v, want not found", err)
	}
	tab.stopInputBridge() // idempotent
	if !tab.stillEchoUntil.IsZero() || tab.stillEchoBudget != 0 {
		t.Fatal("unexpected echo state mutation")
	}
}

func TestPreviewInputBridgeControlEventsAndUnknownTab(t *testing.T) {
	bridge := newPreviewInputBridge()
	tab, wire, panel := newBridgeTab(t, true, false)
	if err := bridge.registerPreviewTab("s1", "tab-1", tab); err != nil {
		t.Fatal(err)
	}
	for _, ev := range []nodeproto.PreviewInputEvent{
		{Kind: "heartbeat", Seq: 4},
		{Kind: "degrade", Reason: nodeproto.PreviewRTCDegradeError, Detail: "viewer chose cdp"},
	} {
		if err := bridge.DeliverPreviewInput("s1", "tab-1", ev); err != nil {
			t.Fatalf("DeliverPreviewInput(%q): %v", ev.Kind, err)
		}
	}
	if len(tab.take()) != 0 || wire.Len() != 0 || panel.Len() != 0 {
		t.Fatal("transport control events emitted page input")
	}
	if err := bridge.DeliverPreviewInput("s1", "unknown", nodeproto.PreviewInputEvent{Kind: "heartbeat"}); !errors.Is(err, errPreviewTabNotFound) {
		t.Fatalf("unknown tab = %v, want not found", err)
	}
	if err := bridge.DeliverPreviewInput("s1", "tab-1", nodeproto.PreviewInputEvent{Kind: "unknown"}); err == nil {
		t.Fatal("unknown input event accepted")
	}
}

func TestHostsInputBridgeIsSharedByLocalAndRemoteHosts(t *testing.T) {
	var hosts Hosts
	bridge := hosts.inputBridge()
	if bridge == nil {
		t.Fatal("Hosts.inputBridge returned nil")
	}
	if hosts.local.bridge != hosts.remote.bridge || hosts.remote.bridge != hosts.remotePrivate.bridge || hosts.local.bridge != bridge {
		t.Fatal("Hosts did not share one input bridge across local and remote hosts")
	}
	if hosts.inputBridge() != bridge {
		t.Fatal("Hosts.inputBridge is not idempotent")
	}
	if hosts.HasPreviewTab("s1", "tab-1") {
		t.Fatal("empty Hosts has an active preview tab")
	}
	if err := hosts.DeliverPreviewInput("s1", "tab-1", nodeproto.PreviewInputEvent{Kind: "heartbeat"}); !errors.Is(err, errPreviewTabNotFound) {
		t.Fatalf("DeliverPreviewInput on empty Hosts = %v, want not found", err)
	}
	if _, err := hosts.BindPreviewRTCPeer("s1", "tab-1", func() {}); !errors.Is(err, errPreviewTabNotFound) {
		t.Fatalf("BindPreviewRTCPeer on empty Hosts = %v, want not found", err)
	}
}

func TestPreviewTabNormalizationUsesSignalingContract(t *testing.T) {
	if got, err := normalizePreviewTab(""); err != nil || got != defaultPreviewTabID {
		t.Fatalf("default tab = %q/%v, want %q", got, err, defaultPreviewTabID)
	}
	for _, valid := range []string{"tab-1", "A_b.c:d", strings.Repeat("a", nodeproto.PreviewRTCBindingMaxBytes)} {
		if got, err := normalizePreviewTab(valid); err != nil || string(got) != valid {
			t.Fatalf("valid tab %q = %q/%v", valid, got, err)
		}
	}
	badTabs := []struct {
		name string
		tab  string
	}{
		{"slash", "tab/1"},
		{"space", "tab 1"},
		{"control_tab", "tab\t1"},
		{"control_newline", "tab\n1"},
		{"control_nul", "tab\x001"},
		{"illegal_character", "tab?1"},
		{"overlong", strings.Repeat("a", nodeproto.PreviewRTCBindingMaxBytes+1)},
	}
	for _, tc := range badTabs {
		t.Run("normalize_"+tc.name, func(t *testing.T) {
			got, err := normalizePreviewTab(tc.tab)
			if err == nil || got != "" || err.Error() != "preview.open: invalid tab" {
				t.Fatalf("normalizePreviewTab(%q) = %q/%v, want static invalid tab error", tc.tab, got, err)
			}
			if strings.Contains(err.Error(), tc.tab) {
				t.Fatalf("normalizePreviewTab error echoed the raw tab: %v", err)
			}
		})
	}
}

func TestPreviewOpenRejectsInvalidTabsBeforeLaunch(t *testing.T) {
	badTabs := []struct {
		name string
		tab  string
	}{
		{"slash", "tab/1"},
		{"space", "tab 1"},
		{"control_tab", "tab\t1"},
		{"control_newline", "tab\n1"},
		{"control_nul", "tab\x001"},
		{"overlong", strings.Repeat("a", nodeproto.PreviewRTCBindingMaxBytes+1)},
	}
	oldLocalStart := startPreviewBrowserFn
	oldRemoteStart := startRemoteBrowserFn
	t.Cleanup(func() {
		startPreviewBrowserFn = oldLocalStart
		startRemoteBrowserFn = oldRemoteStart
	})
	for _, tc := range badTabs {
		t.Run(tc.name, func(t *testing.T) {
			local := Host{}
			local.bridge = newPreviewInputBridge()
			localStarts := 0
			startPreviewBrowserFn = func(context.Context) (*previewBrowser, error) {
				localStarts++
				return nil, errors.New("local browser must not start for an invalid tab")
			}
			localBody, err := json.Marshal(map[string]any{"id": "s1", "tab": tc.tab, "port": 5173})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := OpenPreview(context.Background(), localBody, nil, noopPreviewLog, &local, nil, nil); err == nil ||
				err.Error() != "preview.open: invalid tab" || strings.Contains(err.Error(), tc.tab) {
				t.Fatalf("local preview.open invalid tab = %v", err)
			}
			if localStarts != 0 {
				t.Fatalf("local browser start count = %d, want 0", localStarts)
			}
			if len(local.bridge.tabs) != 0 {
				t.Fatalf("local bridge registered %d tabs, want 0", len(local.bridge.tabs))
			}
			localTab, _, _ := newBridgeTab(t, false, false)
			if _, err := local.bindPreviewTab("s1", nodeproto.PreviewTabID(tc.tab), localTab); err == nil || err.Error() != "preview.open: invalid tab" {
				t.Fatalf("bindPreviewTab invalid tab = %v", err)
			}
			if localTab.bridge != nil || localTab.tabID != "" || len(local.bridge.tabs) != 0 {
				t.Fatal("bindPreviewTab mutated the tab or registered an invalid tab")
			}

			remote := NewRemoteHost(false)
			remote.bridge = newPreviewInputBridge()
			remoteStarts := 0
			startRemoteBrowserFn = func(context.Context, bool) (*previewBrowser, error) {
				remoteStarts++
				return nil, errors.New("remote browser must not start for an invalid tab")
			}
			remoteBody, err := json.Marshal(map[string]any{"id": "s1", "tab": tc.tab, "url": "https://example.com/"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := OpenPreview(context.Background(), remoteBody, nil, noopPreviewLog, nil, &remote, nil); err == nil ||
				err.Error() != "preview.open: invalid tab" || strings.Contains(err.Error(), tc.tab) {
				t.Fatalf("remote preview.open invalid tab = %v", err)
			}
			if remoteStarts != 0 {
				t.Fatalf("remote browser start count = %d, want 0", remoteStarts)
			}
			if len(remote.bridge.tabs) != 0 {
				t.Fatalf("remote bridge registered %d tabs, want 0", len(remote.bridge.tabs))
			}
		})
	}
}
