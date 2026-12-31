package local

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestBrowserArgsSetsInitialWindowSize(t *testing.T) {
	args := browserArgs("/tmp/profile")
	if !slices.Contains(args, "--window-size="+previewWindowSize) {
		t.Fatalf("browserArgs missing --window-size=%s: %v", previewWindowSize, args)
	}
}

func wireCommands(t *testing.T, raw []byte) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, part := range bytes.Split(raw, []byte{0}) {
		if len(part) == 0 {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(part, &m); err != nil {
			t.Fatalf("wire command %q: %v", part, err)
		}
		out = append(out, m)
	}
	return out
}

func commandByMethod(cmds []map[string]any, method string) map[string]any {
	for _, c := range cmds {
		if c["method"] == method {
			return c
		}
	}
	return nil
}

func TestApplyViewportSyncsWindowBoundsAndScreencastSize(t *testing.T) {
	in, browser := io.Pipe()
	defer browser.Close()
	wire := &nopWriteCloser{}
	cdp := newCDPConn(in, wire, nil)
	tab := &previewTab{
		b:        &previewBrowser{cdp: cdp},
		conn:     &nopWriteCloser{},
		vp:       previewViewport{w: 600, h: 800, dpr: 2},
		windowID: 7,
	}
	tab.applyViewport(false)

	cmds := wireCommands(t, wire.Bytes())
	bounds := commandByMethod(cmds, "Browser.setWindowBounds")
	if bounds == nil {
		t.Fatalf("applyViewport did not sync Browser.setWindowBounds: %v", cmds)
	}
	params := bounds["params"].(map[string]any)
	if params["windowId"] != float64(7) {
		t.Fatalf("setWindowBounds windowId = %v, want 7", params["windowId"])
	}
	b := params["bounds"].(map[string]any)
	if b["width"] != float64(600) || b["height"] != float64(800) || b["windowState"] != "normal" {
		t.Fatalf("setWindowBounds bounds = %#v", b)
	}
	metrics := commandByMethod(cmds, "Emulation.setDeviceMetricsOverride")
	if metrics == nil {
		t.Fatalf("applyViewport did not set device metrics: %v", cmds)
	}
	mp := metrics["params"].(map[string]any)
	if mp["width"] != float64(600) || mp["height"] != float64(800) || mp["deviceScaleFactor"] != float64(2) {
		t.Fatalf("device metrics = %#v", mp)
	}
	screencast := commandByMethod(cmds, "Page.startScreencast")
	if screencast == nil {
		t.Fatalf("applyViewport did not start screencast: %v", cmds)
	}
	sp := screencast["params"].(map[string]any)
	if sp["maxWidth"] != float64(1200) || sp["maxHeight"] != float64(1600) {
		t.Fatalf("startScreencast max size = %#v, want 1200x1600", sp)
	}

	// Without a window id (browser cannot report the window) the emulated viewport still applies.
	wire.Reset()
	tab.windowID = 0
	tab.applyViewport(false)
	cmds = wireCommands(t, wire.Bytes())
	if commandByMethod(cmds, "Browser.setWindowBounds") != nil {
		t.Fatalf("unexpected setWindowBounds without window id: %v", cmds)
	}
	if commandByMethod(cmds, "Emulation.setDeviceMetricsOverride") == nil || commandByMethod(cmds, "Page.startScreencast") == nil {
		t.Fatalf("viewport setup skipped without window id: %v", cmds)
	}
}

type fakeBrowserCDP struct {
	b       *previewBrowser
	mu      sync.Mutex
	methods []string
	seen    chan string
	done    chan struct{}
	cleanup func()
}

func newFakeBrowserCDP(t *testing.T, results map[string]any, failMethods map[string]bool) *fakeBrowserCDP {
	t.Helper()
	clientRead, browserWrite := io.Pipe()
	browserRead, clientWrite := io.Pipe()
	f := &fakeBrowserCDP{seen: make(chan string, 256), done: make(chan struct{})}
	go func() {
		defer close(f.done)
		br := bufio.NewReader(browserRead)
		for {
			line, err := readCDPMessage(br)
			if err != nil {
				return
			}
			var req struct {
				ID     int64  `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(line, &req) != nil {
				continue
			}
			f.mu.Lock()
			f.methods = append(f.methods, req.Method)
			f.mu.Unlock()
			f.seen <- req.Method
			var resp []byte
			if failMethods[req.Method] {
				resp, _ = json.Marshal(map[string]any{"id": req.ID, "error": map[string]any{"code": -32601, "message": "Method not found"}})
			} else {
				res := results[req.Method]
				if res == nil {
					res = map[string]any{}
				}
				resp, _ = json.Marshal(map[string]any{"id": req.ID, "result": res})
			}
			if _, err := browserWrite.Write(append(resp, 0)); err != nil {
				return
			}
		}
	}()
	f.b = &previewBrowser{name: "fake", exited: make(chan struct{}), pages: map[string]*previewTab{}, targets: map[string]*previewTab{}}
	f.b.cdp = newCDPConn(clientRead, clientWrite, f.b.event)
	f.cleanup = func() {
		_ = browserWrite.Close()
		_ = clientWrite.Close()
		_ = browserRead.Close()
		_ = clientRead.Close()
		<-f.done
	}
	return f
}

func (f *fakeBrowserCDP) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.methods)
}

func (f *fakeBrowserCDP) waitFor(t *testing.T, methods ...string) []string {
	t.Helper()
	pending := map[string]bool{}
	for _, m := range methods {
		pending[m] = true
	}
	for _, m := range f.recorded() {
		delete(pending, m)
	}
	deadline := time.After(2 * time.Second)
	for len(pending) > 0 {
		select {
		case m := <-f.seen:
			delete(pending, m)
		case <-deadline:
			missing := make([]string, 0, len(pending))
			for m := range pending {
				missing = append(missing, m)
			}
			slices.Sort(missing)
			t.Fatalf("timed out waiting for %v; recorded %v", missing, f.recorded())
		}
	}
	return f.recorded()
}

func TestNewTabSyncsWindowBoundsGracefully(t *testing.T) {
	baseResults := func() map[string]any {
		return map[string]any{
			"Target.createTarget":        map[string]any{"targetId": "T1"},
			"Target.attachToTarget":      map[string]any{"sessionId": "S1"},
			"Browser.getVersion":         map[string]any{"userAgent": "Mozilla/5.0 HeadlessChrome/131.0.0.0"},
			"Page.getFrameTree":          map[string]any{"frameTree": map[string]any{"frame": map[string]any{"id": "F1"}}},
			"Browser.getWindowForTarget": map[string]any{"windowId": 42},
		}
	}

	t.Run("window bounds failure does not break tab open", func(t *testing.T) {
		f := newFakeBrowserCDP(t, baseResults(), map[string]bool{"Browser.setWindowBounds": true})
		defer f.cleanup()
		tab, err := f.b.newTabWith(context.Background(), previewViewport{w: 600, h: 800, dpr: 2}, false)
		if err != nil {
			t.Fatalf("newTabWith with refused setWindowBounds: %v", err)
		}
		if tab.windowID != 42 {
			t.Fatalf("windowID = %d, want 42", tab.windowID)
		}
		f.waitFor(t, "Browser.getWindowForTarget", "Browser.setWindowBounds", "Emulation.setDeviceMetricsOverride", "Page.startScreencast")
	})

	t.Run("unsupported getWindowForTarget keeps emulated viewport", func(t *testing.T) {
		results := baseResults()
		delete(results, "Browser.getWindowForTarget")
		f := newFakeBrowserCDP(t, results, map[string]bool{"Browser.getWindowForTarget": true})
		defer f.cleanup()
		tab, err := f.b.newTabWith(context.Background(), previewViewport{w: 600, h: 800, dpr: 2}, false)
		if err != nil {
			t.Fatalf("newTabWith without getWindowForTarget: %v", err)
		}
		if tab.windowID != 0 {
			t.Fatalf("windowID = %d, want 0", tab.windowID)
		}
		methods := f.waitFor(t, "Emulation.setDeviceMetricsOverride", "Page.startScreencast")
		if slices.Contains(methods, "Browser.setWindowBounds") {
			t.Fatalf("unexpected setWindowBounds without window id: %v", methods)
		}
	})
}

func TestScreencastFrameUsesLogicalViewportAndRejectsStaleMetadata(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in, browser := io.Pipe()
		defer browser.Close()
		wire, panel := &nopWriteCloser{}, &nopWriteCloser{}
		cdp := newCDPConn(in, wire, nil)
		tab := &previewTab{
			b:    &previewBrowser{cdp: cdp},
			conn: panel,
			wake: make(chan struct{}, 1),
			vp:   previewViewport{w: 600, h: 800, dpr: 2},
		}
		defer tab.stopStill()

		push := func(sessionID int, metaW, metaH float64, b byte) {
			params, _ := json.Marshal(map[string]any{
				"data":      base64.StdEncoding.EncodeToString([]byte{0xff, 0xd8, 0xff, b}),
				"sessionId": sessionID,
				"metadata":  map[string]any{"deviceWidth": metaW, "deviceHeight": metaH},
			})
			tab.event("Page.screencastFrame", params)
		}
		binaryFrames := func() [][]byte {
			_, bins := readAllPanelFrames(t, &panel.Buffer)
			return bins
		}

		// Retina dpr=2 metadata reports physical 1200x1600; the frame header must stay logical 600x800.
		push(1, 1200, 1600, 0x01)
		bins := binaryFrames()
		if len(bins) != 1 || binary.BigEndian.Uint16(bins[0][5:]) != 600 || binary.BigEndian.Uint16(bins[0][7:]) != 800 {
			t.Fatalf("physical metadata frame = %x, want logical 600x800 header", bins)
		}
		// Uninitialized metadata falls back to the logical viewport.
		push(2, 0, 0, 0x02)
		bins = binaryFrames()
		if len(bins) != 2 || binary.BigEndian.Uint16(bins[1][5:]) != 600 || binary.BigEndian.Uint16(bins[1][7:]) != 800 {
			t.Fatalf("zero metadata frame = %x, want logical 600x800 header", bins)
		}
		// Metadata from a previous viewport generation is rejected (and acknowledged).
		wire.Reset()
		push(3, 400, 400, 0x03)
		bins = binaryFrames()
		if len(bins) != 2 {
			t.Fatalf("stale viewport frame was forwarded: %x", bins)
		}
		if !strings.Contains(wire.String(), `"Page.screencastFrameAck"`) || !strings.Contains(wire.String(), `"sessionId":3`) {
			t.Fatalf("stale viewport frame was not acked: %s", wire.String())
		}
	})
}

func TestCaptureScreenshotEchoSuppressedNoOscillation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in, browser := io.Pipe()
		defer browser.Close()
		wire, panel := &nopWriteCloser{}, &nopWriteCloser{}
		cdp := newCDPConn(in, wire, nil)
		tab := &previewTab{
			b:    &previewBrowser{cdp: cdp},
			conn: panel,
			wake: make(chan struct{}, 1),
			vp:   previewViewport{w: 600, h: 800, dpr: 2},
		}
		defer tab.stopStill()

		drain := func() {
			synctest.Wait()
			for _, it := range tab.take() {
				if it.fn != nil {
					it.fn()
				}
			}
			synctest.Wait()
		}
		advance := func(d time.Duration) {
			<-time.After(d)
			drain()
		}
		replyCapture := func(id int64, data []byte) {
			synctest.Wait()
			b64 := base64.StdEncoding.EncodeToString(data)
			if _, err := fmt.Fprintf(browser, "{\"id\":%d,\"result\":{\"data\":%q}}\x00", id, b64); err != nil {
				t.Fatal(err)
			}
			drain()
		}
		push := func(sessionID int, b byte) {
			params, _ := json.Marshal(map[string]any{
				"data":      base64.StdEncoding.EncodeToString([]byte{0xff, 0xd8, 0xff, b}),
				"sessionId": sessionID,
				"metadata":  map[string]any{"deviceWidth": 1200, "deviceHeight": 1600},
			})
			tab.event("Page.screencastFrame", params)
		}
		binaryFrames := func() [][]byte {
			_, bins := readAllPanelFrames(t, &panel.Buffer)
			return bins
		}
		captures := func() int { return strings.Count(wire.String(), `"Page.captureScreenshot"`) }

		// 1. A genuine frame schedules exactly one still capture.
		push(1, 0x01)
		if got := binaryFrames(); len(got) != 1 {
			t.Fatalf("genuine frame = %x, want 1 frame", got)
		}
		tab.fromWeb(&previewIn{T: "ack", Seq: 1})
		wire.Reset()
		panel.Reset()
		advance(previewStillDelay)
		if captures() != 1 {
			t.Fatalf("still capture not started: %s", wire.String())
		}
		firstCaptureID := cdp.next.Load()

		// 2. The capture echo arrives while in flight with different bytes and physical metadata:
		// it is suppressed and acked, not forwarded and not treated as a new generation.
		push(2, 0x02)
		if got := binaryFrames(); len(got) != 0 {
			t.Fatalf("in-flight capture echo was forwarded: %x", got)
		}
		if !strings.Contains(wire.String(), `"Page.screencastFrameAck"`) {
			t.Fatalf("capture echo was not acked: %s", wire.String())
		}
		replyCapture(firstCaptureID, []byte{0xff, 0xd8, 0xff, 0xaa})
		if got := binaryFrames(); len(got) != 1 || binary.BigEndian.Uint16(got[0][5:]) != 600 || binary.BigEndian.Uint16(got[0][7:]) != 800 {
			t.Fatalf("still frame after echo = %x", got)
		}
		stillSeq := binary.BigEndian.Uint32(binaryFrames()[0][1:])
		tab.fromWeb(&previewIn{T: "ack", Seq: stillSeq})

		// 3. A new genuine frame starts a new generation; its still capture finishes before any echo,
		// then a late echo arrives inside the suppression window and is dropped.
		panel.Reset()
		push(3, 0x03)
		if got := binaryFrames(); len(got) != 1 {
			t.Fatalf("new genuine frame = %x", got)
		}
		tab.fromWeb(&previewIn{T: "ack", Seq: binary.BigEndian.Uint32(binaryFrames()[0][1:])})
		panel.Reset()
		advance(previewStillDelay)
		if captures() != 2 {
			t.Fatalf("second still capture not started: %s", wire.String())
		}
		secondCaptureID := cdp.next.Load()
		replyCapture(secondCaptureID, []byte{0xff, 0xd8, 0xff, 0xbb})
		if got := binaryFrames(); len(got) != 1 {
			t.Fatalf("second still frame = %x", got)
		}
		tab.fromWeb(&previewIn{T: "ack", Seq: binary.BigEndian.Uint32(binaryFrames()[0][1:])})
		panel.Reset()
		wire.Reset()
		push(4, 0x04)
		if got := binaryFrames(); len(got) != 0 {
			t.Fatalf("late capture echo inside window was forwarded: %x", got)
		}
		advance(previewStillDelay + 10*time.Millisecond)
		if captures() != 0 {
			t.Fatalf("echo scheduled another still capture (oscillation): %s", wire.String())
		}

		// 4. A genuine frame after the window streams immediately and gets at most one still per generation.
		panel.Reset()
		push(5, 0x05)
		if got := binaryFrames(); len(got) != 1 {
			t.Fatalf("genuine frame after window = %x", got)
		}
		tab.fromWeb(&previewIn{T: "ack", Seq: binary.BigEndian.Uint32(binaryFrames()[0][1:])})
		panel.Reset()
		wire.Reset()
		gen := tab.frameGen
		tab.captureStill(gen)
		tab.captureStill(gen)      // at most one still per generation
		advance(previewStillDelay) // the timer also fires for the same generation
		if captures() != 1 {
			t.Fatalf("still captures for one generation = %d, want 1: %s", captures(), wire.String())
		}
		thirdCaptureID := cdp.next.Load()
		push(6, 0x06) // echo while in flight
		if got := binaryFrames(); len(got) != 0 {
			t.Fatalf("in-flight echo of third capture was forwarded: %x", got)
		}
		replyCapture(thirdCaptureID, []byte{0xff, 0xd8, 0xff, 0xcc})
		if got := binaryFrames(); len(got) != 1 {
			t.Fatalf("third still frame = %x", got)
		}
		advance(2 * previewStillDelay)
		if captures() != 1 {
			t.Fatalf("still capture repeated after third still: %s", wire.String())
		}
	})
}

func TestCaptureEchoBudgetLetsAnimationAndInputThrough(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in, browser := io.Pipe()
		defer browser.Close()
		wire, panel := &nopWriteCloser{}, &nopWriteCloser{}
		cdp := newCDPConn(in, wire, nil)
		tab := &previewTab{
			b:    &previewBrowser{cdp: cdp},
			conn: panel,
			wake: make(chan struct{}, 1),
			vp:   previewViewport{w: 600, h: 800, dpr: 2},
		}
		defer tab.stopStill()
		drain := func() {
			synctest.Wait()
			for _, it := range tab.take() {
				if it.fn != nil {
					it.fn()
				}
			}
			synctest.Wait()
		}
		advance := func(d time.Duration) {
			<-time.After(d)
			drain()
		}
		replyCapture := func(id int64, data []byte) {
			synctest.Wait()
			b64 := base64.StdEncoding.EncodeToString(data)
			if _, err := fmt.Fprintf(browser, "{\"id\":%d,\"result\":{\"data\":%q}}\x00", id, b64); err != nil {
				t.Fatal(err)
			}
			drain()
		}
		push := func(sessionID int, b byte) {
			params, _ := json.Marshal(map[string]any{
				"data":      base64.StdEncoding.EncodeToString([]byte{0xff, 0xd8, 0xff, b}),
				"sessionId": sessionID,
				"metadata":  map[string]any{"deviceWidth": 600, "deviceHeight": 800},
			})
			tab.event("Page.screencastFrame", params)
		}
		binaryFrames := func() [][]byte {
			_, bins := readAllPanelFrames(t, &panel.Buffer)
			return bins
		}

		push(1, 0x01)
		tab.fromWeb(&previewIn{T: "ack", Seq: 1})
		panel.Reset()
		advance(previewStillDelay)
		firstCaptureID := cdp.next.Load()
		// First frame during the capture is the echo; the next one is a genuine animation frame.
		push(2, 0x02)
		if got := binaryFrames(); len(got) != 0 {
			t.Fatalf("echo was forwarded: %x", got)
		}
		push(3, 0x03)
		if got := binaryFrames(); len(got) != 1 {
			t.Fatalf("animation frame during capture was not streamed: %x", got)
		}
		animSeq := binary.BigEndian.Uint32(binaryFrames()[0][1:])
		tab.fromWeb(&previewIn{T: "ack", Seq: animSeq})
		panel.Reset()
		// The in-flight capture is now stale and must be dropped.
		replyCapture(firstCaptureID, []byte{0xff, 0xd8, 0xff, 0xaa})
		if got := binaryFrames(); len(got) != 0 {
			t.Fatalf("stale capture after animation frame was sent: %x", got)
		}

		// A real input clears echo suppression: its frame streams at once even while a capture is in flight.
		panel.Reset()
		wire.Reset()
		advance(previewStillDelay)
		if !strings.Contains(wire.String(), `"Page.captureScreenshot"`) {
			t.Fatalf("still capture for animation generation did not start: %s", wire.String())
		}
		secondCaptureID := cdp.next.Load()
		tab.fromWeb(&previewIn{T: "mouse", Type: "down", X: 10, Y: 20, Button: "left", Buttons: 1})
		push(4, 0x04)
		if got := binaryFrames(); len(got) != 1 {
			t.Fatalf("frame after user input was suppressed: %x", got)
		}
		panel.Reset()
		replyCapture(secondCaptureID, []byte{0xff, 0xd8, 0xff, 0xbb})
		if got := binaryFrames(); len(got) != 0 {
			t.Fatalf("capture made stale by user input was sent: %x", got)
		}
	})
}
