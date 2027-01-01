package node

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/node/computerport"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeBrowserBridge records the methods the ego builtin route delegates to.
type fakeBrowserBridge struct {
	status     int
	install    int
	open       int
	cancel     int
	call       int
	info       int
	chunk      int
	cookies    []computerport.CookieOp
	export     int
	callParams json.RawMessage
}

func (f *fakeBrowserBridge) Status(context.Context) proto.Browser {
	f.status++
	return proto.Browser{Enabled: true}
}
func (f *fakeBrowserBridge) Install(context.Context) (proto.Browser, error) {
	f.install++
	return proto.Browser{Enabled: true}, nil
}
func (f *fakeBrowserBridge) Open(context.Context) (proto.Browser, error) {
	f.open++
	return proto.Browser{Enabled: true}, nil
}
func (f *fakeBrowserBridge) Cancel(context.Context) proto.Browser {
	f.cancel++
	return proto.Browser{Enabled: true}
}
func (f *fakeBrowserBridge) Call(_ context.Context, params json.RawMessage) (*proto.ComputerResult, error) {
	f.call++
	f.callParams = params
	return &proto.ComputerResult{Output: []byte(`{"ok":true}`)}, nil
}
func (f *fakeBrowserBridge) DownloadInfo(json.RawMessage) (proto.BrowserDownloadInfo, error) {
	f.info++
	return proto.BrowserDownloadInfo{Name: "f.bin", Path: "/tmp/f.bin", Size: 1, SHA256: "abc"}, nil
}
func (f *fakeBrowserBridge) DownloadChunk(json.RawMessage) (proto.BrowserDownloadChunk, error) {
	f.chunk++
	return proto.BrowserDownloadChunk{Name: "f.bin"}, nil
}
func (f *fakeBrowserBridge) Cookies(_ context.Context, op computerport.CookieOp, _ json.RawMessage) (*proto.BrowserCookies, error) {
	f.cookies = append(f.cookies, op)
	return &proto.BrowserCookies{}, nil
}
func (f *fakeBrowserBridge) CookiesExport(context.Context, json.RawMessage) (*proto.BrowserCookieExport, error) {
	f.export++
	return &proto.BrowserCookieExport{}, nil
}

// withFakeBrowserBridge overrides the bridge lookup for one test.
func withFakeBrowserBridge(t *testing.T, b computerport.BrowserBridge) {
	t.Helper()
	old := browserBridgeFor
	browserBridgeFor = func(moduleswitch.Set) computerport.BrowserBridge { return b }
	t.Cleanup(func() { browserBridgeFor = old })
}

func TestEgoBuiltinDelegatesToTheComputerUseBridge(t *testing.T) {
	fb := &fakeBrowserBridge{}
	withFakeBrowserBridge(t, fb)
	ctx := context.Background()

	raw, err := callBuiltin(ctx, "ego", "call", json.RawMessage(`{"script":"return 1;"}`), nil)
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if fb.call != 1 || string(fb.callParams) != `{"script":"return 1;"}` {
		t.Fatalf("call delegation: calls=%d params=%s", fb.call, fb.callParams)
	}
	var res proto.ComputerResult
	if err := json.Unmarshal(raw, &res); err != nil || string(res.Output) != `{"ok":true}` {
		t.Fatalf("call result %s: %v", raw, err)
	}

	if _, err := callBuiltin(ctx, "ego", "download_info", json.RawMessage(`{"filename":"f.bin"}`), nil); err != nil {
		t.Fatalf("download_info: %v", err)
	}
	if _, err := callBuiltin(ctx, "ego", "download_chunk", json.RawMessage(`{"filename":"f.bin"}`), nil); err != nil {
		t.Fatalf("download_chunk: %v", err)
	}
	if fb.info != 1 || fb.chunk != 1 {
		t.Fatalf("download delegation info=%d chunk=%d", fb.info, fb.chunk)
	}

	for _, method := range []string{"cookies.list", "cookies.import", "cookies.clear", "cookies.export"} {
		if _, err := callBuiltin(ctx, "ego", method, nil, nil); err != nil {
			t.Fatalf("%s: %v", method, err)
		}
	}
	wantCookies := []computerport.CookieOp{computerport.CookieList, computerport.CookieImport, computerport.CookieClear}
	if len(fb.cookies) != len(wantCookies) || fb.cookies[0] != wantCookies[0] || fb.cookies[1] != wantCookies[1] || fb.cookies[2] != wantCookies[2] || fb.export != 1 {
		t.Fatalf("cookies delegation: ops=%v export=%d", fb.cookies, fb.export)
	}

	if _, err := callBuiltin(ctx, "ego", "status", nil, nil); err != nil {
		t.Fatalf("status: %v", err)
	}
	if _, err := callBuiltin(ctx, "ego", "install", nil, nil); err != nil {
		t.Fatalf("install: %v", err)
	}
	if _, err := callBuiltin(ctx, "ego", "open", nil, nil); err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := callBuiltin(ctx, "ego", "cancel", nil, nil); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if fb.install != 1 || fb.open != 1 || fb.cancel != 1 || fb.status != 1 {
		t.Fatalf("lifecycle delegation status=%d install=%d open=%d cancel=%d", fb.status, fb.install, fb.open, fb.cancel)
	}
}

// A nil bridge (the module is trimmed or switched off) gives the same clear unavailable error the iphone path gives.
func TestEgoBuiltinWithoutABridgeIsUnavailable(t *testing.T) {
	withFakeBrowserBridge(t, nil)
	_, err := callBuiltin(context.Background(), "ego", "status", nil, nil)
	if !errors.Is(err, errBrowserUnavailable) {
		t.Fatalf("err = %v, want %v", err, errBrowserUnavailable)
	}
}
