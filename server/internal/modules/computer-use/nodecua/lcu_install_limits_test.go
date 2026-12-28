package nodecua

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestLCUExtractRejectsArchiveBombAndExcessEntries(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("LCU installation is supported on macOS and Linux")
	}

	// Build a highly compressible multi-file tar.gz where every single file is under
	// lcuArchiveMost (80 MiB), but total extracted bytes exceed lcuExtractedMost (256 MiB).
	t.Run("cumulative extracted byte bomb exceeds default cap", func(t *testing.T) {
		var buf bytes.Buffer
		gz, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
		if err != nil {
			t.Fatal(err)
		}
		tw := tar.NewWriter(gz)
		script := []byte("#!/bin/sh\n# --runtime-only\n")
		if err := tw.WriteHeader(&tar.Header{Name: "bundle/scripts/install.sh", Mode: 0o755, Size: int64(len(script)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(script); err != nil {
			t.Fatal(err)
		}
		const perFile = 70 << 20 // < lcuArchiveMost (80 MiB), 4 x 70 MiB = 280 MiB > 256 MiB
		zeros := make([]byte, 1<<20)
		for i := range 4 {
			if err := tw.WriteHeader(&tar.Header{
				Name:     fmt.Sprintf("bundle/blob-%d.bin", i),
				Mode:     0o644,
				Size:     perFile,
				Typeflag: tar.TypeReg,
			}); err != nil {
				t.Fatal(err)
			}
			for range perFile / len(zeros) {
				if _, err := tw.Write(zeros); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		if int64(buf.Len()) > lcuArchiveMost {
			t.Fatalf("compressed test bomb unexpectedly exceeded download limit: %d", buf.Len())
		}
		if _, err := extractLCU(lcuTestStage(t), buf.Bytes()); err == nil {
			t.Fatal("extractLCU unpacked 280 MiB cumulative tar bomb without error")
		}
	})

	t.Run("excessive entry count rejected", func(t *testing.T) {
		entries := []lcuTarEntry{
			{name: "bundle/scripts/install.sh", mode: 0o755, body: "#!/bin/sh\n# --runtime-only\n"},
		}
		for i := range lcuArchiveMaxEntries + 10 {
			entries = append(entries, lcuTarEntry{
				name: fmt.Sprintf("bundle/d/%05d", i),
				mode: 0o755,
				kind: tar.TypeDir,
			})
		}
		if _, err := extractLCU(lcuTestStage(t), lcuTestArchive(t, entries)); err == nil {
			t.Fatalf("extractLCU accepted archive with %d entries without error", len(entries))
		}
	})
}

func TestLCUReleaseAssetRejectsHTTPDowngradeFromHTTPS(t *testing.T) {
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("plaintext-downgraded"))
	}))
	t.Cleanup(httpSrv.Close)

	httpsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/release-http-asset":
			_ = json.NewEncoder(w).Encode(map[string]any{"assets": []map[string]string{
				{"name": "lcu-1.2.3-darwin-arm64.tar.gz", "browser_download_url": httpSrv.URL + "/archive"},
				{"name": "lcu-1.2.3-darwin-arm64.tar.gz.sha256", "browser_download_url": httpSrv.URL + "/sha"},
			}})
		case "/redirect-to-http":
			http.Redirect(w, r, httpSrv.URL+"/downgraded", http.StatusFound)
		case "/redirect-to-https":
			http.Redirect(w, r, "/ok", http.StatusFound)
		case "/ok":
			_, _ = w.Write([]byte("secure-ok"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(httpsSrv.Close)

	oldTransport := http.DefaultTransport
	http.DefaultTransport = httpsSrv.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = oldTransport })

	oldAPI, oldOS, oldArch := lcuReleaseAPI, installOS, installArch
	lcuReleaseAPI = httpsSrv.URL + "/release-http-asset"
	installOS, installArch = "darwin", "arm64"
	t.Cleanup(func() { lcuReleaseAPI, installOS, installArch = oldAPI, oldOS, oldArch })

	t.Run("release asset URLs cannot downgrade from https API to http", func(t *testing.T) {
		if _, err := lcuReleaseAsset(context.Background()); err == nil {
			t.Fatal("lcuReleaseAsset accepted plaintext http:// asset URLs from an https:// release API")
		}
	})

	t.Run("fetchLimited refuses https to http redirect downgrade", func(t *testing.T) {
		if body, err := fetchLimited(context.Background(), httpsSrv.URL+"/redirect-to-http", 1024, ""); err == nil {
			t.Fatalf("fetchLimited followed https -> http redirect downgrade and returned %q", strings.TrimSpace(string(body)))
		}
	})

	t.Run("fetchLimited still allows https to https redirect", func(t *testing.T) {
		body, err := fetchLimited(context.Background(), httpsSrv.URL+"/redirect-to-https", 1024, "")
		if err != nil {
			t.Fatalf("fetchLimited failed on valid https -> https redirect: %v", err)
		}
		if string(body) != "secure-ok" {
			t.Fatalf("body = %q, want secure-ok", string(body))
		}
	})
}

func TestRapidLCUCheckAssetURLSchemeInvariant(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		apiScheme := rapid.SampledFrom([]string{"https", "http"}).Draw(rt, "apiScheme")
		assetScheme := rapid.SampledFrom([]string{"https", "http", "file", "ftp", "javascript", ""}).Draw(rt, "assetScheme")
		host := rapid.SampledFrom([]string{"downloads.example.com", "github.com", ""}).Draw(rt, "host")
		apiURL := apiScheme + "://api.example.com/releases/latest"
		assetURL := assetScheme + "://" + host + "/lcu.tar.gz"
		if assetScheme == "" {
			assetURL = "//" + host + "/lcu.tar.gz"
		}
		err := lcuCheckAssetURL(apiURL, assetURL)
		wantOK := host != "" && (assetScheme == "https" || (assetScheme == "http" && apiScheme == "http"))
		if (err == nil) != wantOK {
			rt.Fatalf("lcuCheckAssetURL(%q, %q) err=%v, wantOK=%v", apiURL, assetURL, err, wantOK)
		}
	})
}
