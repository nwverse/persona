package agents

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func tinyPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestDecodeAvatarBlocksLoopbackSSRF(t *testing.T) {
	ctx := context.Background()

	t.Run("ipv4_loopback_not_dialed", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		defer ln.Close()

		var dialed atomic.Bool
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				dialed.Store(true)
				_ = c.Close()
			}
		}()

		if _, err := decodeAvatar(ctx, "https://"+ln.Addr().String()+"/avatar.png"); err == nil {
			t.Fatal("expected error fetching loopback IPv4 avatar URL")
		}
		if dialed.Load() {
			t.Fatal("decodeAvatar dialed loopback IPv4 address")
		}
	})

	t.Run("localhost_not_dialed", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		defer ln.Close()

		_, port, err := net.SplitHostPort(ln.Addr().String())
		if err != nil {
			t.Fatalf("split host port: %v", err)
		}

		var dialed atomic.Bool
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				dialed.Store(true)
				_ = c.Close()
			}
		}()

		if _, err := decodeAvatar(ctx, "https://localhost:"+port+"/avatar.png"); err == nil {
			t.Fatal("expected error fetching localhost avatar URL")
		}
		if dialed.Load() {
			t.Fatal("decodeAvatar dialed localhost")
		}
	})

	t.Run("ipv6_loopback_not_dialed", func(t *testing.T) {
		ln, err := net.Listen("tcp6", "[::1]:0")
		if err != nil {
			t.Skipf("IPv6 loopback unavailable: %v", err)
		}
		defer ln.Close()

		var dialed atomic.Bool
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				dialed.Store(true)
				_ = c.Close()
			}
		}()

		if _, err := decodeAvatar(ctx, "https://"+ln.Addr().String()+"/avatar.png"); err == nil {
			t.Fatal("expected error fetching loopback IPv6 avatar URL")
		}
		if dialed.Load() {
			t.Fatal("decodeAvatar dialed loopback IPv6 address")
		}
	})

	t.Run("userinfo_rejected_before_dial", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		defer ln.Close()

		var dialed atomic.Bool
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				dialed.Store(true)
				_ = c.Close()
			}
		}()

		if _, err := decodeAvatar(ctx, "https://user:pass@"+ln.Addr().String()+"/avatar.png"); err == nil {
			t.Fatal("expected error for URL containing userinfo")
		}
		if dialed.Load() {
			t.Fatal("decodeAvatar dialed URL containing userinfo")
		}
	})
}

func TestDecodeAvatarRedirectHardening(t *testing.T) {
	ctx := context.Background()
	pngBytes := tinyPNG(t)

	t.Run("rejects_https_to_http_downgrade", func(t *testing.T) {
		var httpHit atomic.Bool
		httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			httpHit.Store(true)
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		}))
		defer httpSrv.Close()

		tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, httpSrv.URL+"/secret.png", http.StatusFound)
		}))
		defer tlsSrv.Close()

		old := avatarHTTP
		avatarHTTP = tlsSrv.Client()
		defer func() { avatarHTTP = old }()

		if _, err := decodeAvatar(ctx, tlsSrv.URL+"/avatar"); err == nil {
			t.Fatal("expected error when HTTPS avatar redirects to plain HTTP")
		}
		if httpHit.Load() {
			t.Fatal("decodeAvatar followed redirect to plain HTTP endpoint")
		}
	})

	t.Run("strips_referer_and_caps_redirect_chain", func(t *testing.T) {
		var sawReferer atomic.Bool
		tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/once":
				http.Redirect(w, r, "/final", http.StatusFound)
			case "/final":
				if r.Header.Get("Referer") != "" {
					sawReferer.Store(true)
				}
				w.Header().Set("Content-Type", "image/png")
				_, _ = w.Write(pngBytes)
			case "/hop0":
				http.Redirect(w, r, "/hop1", http.StatusFound)
			case "/hop1":
				http.Redirect(w, r, "/hop2", http.StatusFound)
			case "/hop2":
				http.Redirect(w, r, "/hop3", http.StatusFound)
			case "/hop3":
				http.Redirect(w, r, "/final", http.StatusFound)
			default:
				http.NotFound(w, r)
			}
		}))
		defer tlsSrv.Close()

		old := avatarHTTP
		avatarHTTP = tlsSrv.Client()
		defer func() { avatarHTTP = old }()

		if a, err := decodeAvatar(ctx, tlsSrv.URL+"/once"); err != nil || a.ContentType != "image/png" {
			t.Fatalf("single HTTPS redirect failed: avatar=%+v err=%v", a, err)
		}
		if sawReferer.Load() {
			t.Fatal("decodeAvatar leaked Referer header on redirect")
		}
		if _, err := decodeAvatar(ctx, tlsSrv.URL+"/hop0"); err == nil {
			t.Fatal("expected error when redirect chain exceeds limit")
		}
	})
}
