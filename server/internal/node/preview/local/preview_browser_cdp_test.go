package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// Regression test: if the headless browser's CDP pipe closes (for example after
// hitting cdpMessageMax) while the process has not exited yet, Host.acquire must
// not keep handing out the broken browser; it must detach and stop the stale
// process before attempting to start a replacement.
func TestHostAcquireStopsAndReplacesBrowserWithClosedCDP(t *testing.T) {
	closedDone := make(chan struct{})
	close(closedDone)
	var stopped atomic.Int32
	exited := make(chan struct{})
	stale := &previewBrowser{
		name:   "stale-chrome",
		cdp:    &cdpConn{done: closedDone, err: errors.New("cdp: message too big")},
		exited: exited,
		stop: func() {
			if stopped.Add(1) == 1 {
				close(exited)
			}
		},
	}

	// Point browser lookup at a missing executable so the replacement launch
	// fails fast and deterministically without starting a real browser.
	t.Setenv(previewBrowserEnv, filepath.Join(t.TempDir(), "missing-chrome"))

	h := &Host{b: stale}
	got, err := h.acquire(t.Context(), t.Logf)
	if got != nil || err == nil {
		t.Fatalf("acquire returned (%v, %v), want nil browser and replacement startup error", got, err)
	}
	if stopped.Load() != 1 {
		t.Fatalf("stale browser stop calls = %d, want 1", stopped.Load())
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.b != nil || h.tabs != 0 {
		t.Fatalf("host state after replacing dead-CDP browser: b=%v tabs=%d, want nil/0", h.b, h.tabs)
	}
}

// Regression test: when a running preview browser's CDP output pipe breaks
// while the process remains alive, startPreviewBrowser's watcher must stop the
// browser process so it does not leak or keep holding the Chrome profile lock.
func TestStartPreviewBrowserStopsProcessWhenCDPPipeBreaks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("previews are not available on Windows")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "fake-chromium-cdp-break")
	// Answer the 4 startup CDP calls on fd 4, then close fd 4 while staying alive
	// (ignoring fd 3 EOF) until terminated by b.stop().
	script := `#!/bin/sh
printf '{"id":1,"result":{"product":"Chrome/131.0"}}\0' >&4
printf '{"id":2,"result":{}}\0' >&4
printf '{"id":3,"result":{}}\0' >&4
printf '{"id":4,"result":{"targetInfos":[]}}\0' >&4
exec 4>&-
exec tail -f /dev/null
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(previewBrowserEnv, bin)
	oldProfile := previewProfileDir
	previewProfileDir = func() (string, error) { return filepath.Join(dir, "profile"), nil }
	t.Cleanup(func() { previewProfileDir = oldProfile })

	b, err := startPreviewBrowser(context.Background())
	if err != nil {
		t.Fatalf("startPreviewBrowser: %v", err)
	}
	t.Cleanup(b.stop)

	select {
	case <-b.cdp.done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for CDP pipe to close")
	}

	// Watcher should call b.stop(), which escalates to SIGTERM after the 2s EOF
	// grace and reaps the process group.
	select {
	case <-b.exited:
	case <-time.After(4 * time.Second):
		t.Fatal("browser process was not stopped after its CDP pipe closed")
	}
}
