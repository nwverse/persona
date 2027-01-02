package previewhost_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	_ "github.com/nwverse/persona/server/internal/modules/all/node" // the screen-share module, as the node runs it
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/preview"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
)

const previewRTCFakeBrowserEnv = "PERSONA_TEST_PREVIEW_RTC_FAKE_BROWSER"

// TestPreviewRTCFakeBrowserProcess is the fake preview browser the integration tests run through PERSONA_CHROME: it
// speaks Chrome DevTools Protocol over the browser's fd 3 (commands) and fd 4 (responses), each message ending in a
// NUL, and answers only the browser and target setup preview.open needs.
func TestPreviewRTCFakeBrowserProcess(t *testing.T) {
	if os.Getenv(previewRTCFakeBrowserEnv) != "1" {
		t.Skip("fake preview browser helper process")
	}
	in := os.NewFile(3, "cdp-in")
	out := os.NewFile(4, "cdp-out")
	if in == nil || out == nil {
		t.Fatal("fake preview browser needs fds 3 and 4")
	}
	r := bufio.NewReaderSize(in, 64<<10)
	for {
		msg, err := previewRTCReadNul(r)
		if err != nil {
			return
		}
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		if json.Unmarshal(msg, &req) != nil || req.ID == 0 {
			continue
		}
		var result any = map[string]any{}
		switch req.Method {
		case "Browser.getVersion":
			result = map[string]any{"product": "Chrome/131.0", "userAgent": "Mozilla/5.0 HeadlessChrome/131.0.0.0"}
		case "Target.getTargets":
			result = map[string]any{"targetInfos": []any{}}
		case "Target.createTarget":
			result = map[string]any{"targetId": "target-1"}
		case "Target.attachToTarget":
			result = map[string]any{"sessionId": "session-1"}
		case "Browser.getWindowForTarget":
			result = map[string]any{"windowId": 1}
		case "Page.getFrameTree":
			result = map[string]any{"frameTree": map[string]any{"frame": map[string]any{"id": "frame-1"}}}
		}
		reply, err := json.Marshal(map[string]any{"id": req.ID, "result": result})
		if err != nil {
			return
		}
		if _, err := out.Write(append(reply, 0)); err != nil {
			return
		}
	}
}

func previewRTCReadNul(r *bufio.Reader) ([]byte, error) {
	var out []byte
	for {
		b, err := r.ReadByte()
		if err != nil {
			return nil, err
		}
		if b == 0 {
			return out, nil
		}
		out = append(out, b)
	}
}

func previewRTCShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func previewRTCInstallFakeBrowser(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("preview local browser pipes need Unix")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(t.TempDir(), "fake-preview-browser")
	body := "#!/bin/sh\nexec " + previewRTCShellQuote(self) +
		" -test.run '^TestPreviewRTCFakeBrowserProcess$' -- \"$@\"\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_CHROME", script)
	t.Setenv(previewRTCFakeBrowserEnv, "1")
	t.Setenv("XDG_CACHE_HOME", filepath.Join(t.TempDir(), ".cache"))
}

func previewRTCExtractCode(err error) string {
	var rpcErr *rpc.Error
	if errors.As(err, &rpcErr) {
		return rpcErr.Code
	}
	return ""
}

// previewRTCStartNode runs a real node with the exported standalone transport and returns the hub-side peer, the
// hub-side stream mux and the node.info the node announces.
func previewRTCStartNode(t *testing.T) (*rpc.Peer, *streams.Mux, proto.NodeInfo) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("preview local browser pipes need Unix")
	}
	home, err := os.MkdirTemp("", "pvh-rtc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("PERSONA_HOME", "")

	n, err := node.New("test")
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	cfg := node.LocalConfig{
		DataDir:     filepath.Join(home, "data"),
		AttachPath:  filepath.Join(home, "a.sock"),
		HookPath:    filepath.Join(home, "h.sock"),
		RuntimePath: filepath.Join(home, "r.sock"),
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	readNode, writeNode := io.Pipe()
	readHub, writeHub := io.Pipe()
	peer := rpc.New("test-hub", writeNode)
	hubMux := streams.New(func(event string, params any) error { return peer.Notify(event, params) })
	peer.OnEvent = func(event string, params json.RawMessage) { hubMux.Event(event, params) }
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	t.Cleanup(func() {
		cancel()
		_ = writeNode.Close()
		_ = writeHub.Close()
		_ = readNode.Close()
		_ = readHub.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("standalone node did not stop")
		}
	})
	go func() { _ = peer.Serve(ctx, readHub) }()
	go func() { done <- node.ServeStandalone(ctx, n, cfg, readNode, writeHub) }()

	callCtx, cancelCall := context.WithTimeout(ctx, 10*time.Second)
	defer cancelCall()
	var info proto.NodeInfo
	if err := peer.Call(callCtx, "node.info", map[string]any{}, &info); err != nil {
		t.Fatalf("node.info: %v", err)
	}
	return peer, hubMux, info
}

func previewRTCSignalParams(session, tab string, epoch, generation uint64) nodeproto.PreviewRTCSignal {
	mid := "0"
	idx := uint16(0)
	return nodeproto.PreviewRTCSignal{
		Version: nodeproto.PreviewRTCSignalVersion,
		Kind:    nodeproto.PreviewRTCSignalCandidate,
		Session: nodeproto.PreviewSessionID(session), Tab: nodeproto.PreviewTabID(tab), Epoch: epoch, Generation: generation,
		Candidate: &nodeproto.PreviewRTCICECandidate{
			Candidate: "candidate:1 1 udp 2122260223 127.0.0.1 54400 typ host", SDPMid: mid, SDPMLineIndex: &idx,
		},
	}
}

// A preview.open stream's ready frame exposes the node-side session id, and a signaling envelope using that id
// reaches the active tab binding registered by preview.open. The node's signal handler rejects an unbound session or
// tab with not_found, so the accepted result proves HasPreviewTab is true for the ready frame's session.
func TestPreviewReadySessionDrivesRTCSignal(t *testing.T) {
	previewRTCInstallFakeBrowser(t)
	peer, hubMux, info := previewRTCStartNode(t)
	if !containsString(info.Capabilities, nodeproto.PreviewWebRTCV1) {
		t.Fatalf("node with active screen-share missing %s: %v", nodeproto.PreviewWebRTCV1, info.Capabilities)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	const session = "v-session-ready"
	if err := hubMux.Open(session); err != nil {
		t.Fatal(err)
	}
	var opened struct {
		Browser string `json:"browser"`
	}
	if err := peer.Call(ctx, "preview.open", map[string]any{
		"id": session, "port": ln.Addr().(*net.TCPAddr).Port, "path": "/", "tab": "tab-1", "w": 800, "h": 600,
	}, &opened); err != nil {
		t.Fatalf("preview.open: %v", err)
	}
	if opened.Browser == "" {
		t.Fatal("preview.open returned no browser")
	}
	mine, theirs := net.Pipe()
	hubMux.Start(session, theirs)
	defer mine.Close()
	_ = mine.SetReadDeadline(time.Now().Add(10 * time.Second))
	br := bufio.NewReaderSize(mine, 64<<10)
	var ready struct {
		T       string `json:"t"`
		Browser string `json:"browser"`
		Session string `json:"session"`
	}
	for {
		kind, body, err := preview.ReadFrame(br)
		if err != nil {
			t.Fatalf("read ready frame: %v", err)
		}
		if kind != preview.Text {
			continue
		}
		if json.Unmarshal(body, &ready) == nil && ready.T == "ready" {
			break
		}
	}
	if ready.Session != session {
		t.Fatalf("ready frame session = %q, want %q", ready.Session, session)
	}

	var result nodeproto.PreviewRTCSignalResult
	if err := peer.Call(ctx, "preview.rtc.signal", previewRTCSignalParams(ready.Session, "tab-1", 1, 1), &result); err != nil {
		t.Fatalf("preview.rtc.signal with the ready frame session: %v", err)
	}
	if !result.OK || !result.Accepted {
		t.Fatalf("preview.rtc.signal result = %+v, want ok and accepted", result)
	}
	if err := peer.Call(ctx, "preview.rtc.signal", previewRTCSignalParams(ready.Session, "tab-2", 1, 2), &result); previewRTCExtractCode(err) != "not_found" {
		t.Fatalf("preview.rtc.signal for an unbound tab error = %v, want not_found", err)
	}
	if err := peer.Call(ctx, "preview.rtc.signal", previewRTCSignalParams("v-other-session", "tab-1", 1, 1), &result); previewRTCExtractCode(err) != "not_found" {
		t.Fatalf("preview.rtc.signal for an unbound session error = %v, want not_found", err)
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// node.info before the handoff node.configure announces preview_webrtc_v1, the configure disabling screen-share
// withdraws it and makes preview.rtc.signal fail closed as unavailable, and a runtime enable restores both.
func TestPreviewRTCCapabilityFollowsNodeConfigure(t *testing.T) {
	peer, _, info := previewRTCStartNode(t)
	if !containsString(info.Capabilities, nodeproto.PreviewWebRTCV1) {
		t.Fatalf("initial node.info missing %s: %v", nodeproto.PreviewWebRTCV1, info.Capabilities)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := peer.Call(ctx, "node.configure", map[string]any{"hub_features": []string{"modules"}}, nil); err != nil {
		t.Fatalf("node.configure disable screen-share: %v", err)
	}
	var disabled proto.NodeInfo
	if err := peer.Call(ctx, "node.info", map[string]any{}, &disabled); err != nil {
		t.Fatalf("node.info after disable: %v", err)
	}
	if containsString(disabled.Capabilities, nodeproto.PreviewWebRTCV1) {
		t.Fatalf("node.info still announces %s after screen-share disable: %v", nodeproto.PreviewWebRTCV1, disabled.Capabilities)
	}
	var result nodeproto.PreviewRTCSignalResult
	if err := peer.Call(ctx, "preview.rtc.signal", previewRTCSignalParams("s", "tab-1", 1, 1), &result); previewRTCExtractCode(err) != "unavailable" {
		t.Fatalf("disabled preview.rtc.signal error = %v, want unavailable", err)
	}
	if err := peer.Call(ctx, "node.configure", map[string]any{"hub_features": []string{"modules", "module.screen-share"}}, nil); err != nil {
		t.Fatalf("node.configure enable screen-share: %v", err)
	}
	var enabled proto.NodeInfo
	if err := peer.Call(ctx, "node.info", map[string]any{}, &enabled); err != nil {
		t.Fatalf("node.info after enable: %v", err)
	}
	if !containsString(enabled.Capabilities, nodeproto.PreviewWebRTCV1) {
		t.Fatalf("node.info missing %s after screen-share enable: %v", nodeproto.PreviewWebRTCV1, enabled.Capabilities)
	}
	if err := peer.Call(ctx, "preview.rtc.signal", previewRTCSignalParams("s", "tab-1", 1, 1), &result); previewRTCExtractCode(err) != "not_found" {
		t.Fatalf("enabled preview.rtc.signal for an unbound tab error = %v, want not_found", err)
	}
}
