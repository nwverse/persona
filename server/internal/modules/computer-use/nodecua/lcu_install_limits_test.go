package nodecua

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"path/filepath"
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

	t.Run("deeply nested path exceeds depth limit", func(t *testing.T) {
		parts := make([]string, lcuArchiveMaxDepth+1)
		parts[0] = "bundle"
		for i := 1; i < len(parts)-1; i++ {
			parts[i] = fmt.Sprintf("d%02d", i)
		}
		parts[len(parts)-1] = "leaf.txt"
		deepPath := strings.Join(parts, "/")
		stage := lcuTestStage(t)
		entries := []lcuTarEntry{
			{name: "bundle/scripts/install.sh", mode: 0o755, body: "#!/bin/sh\n# --runtime-only\n"},
			{name: deepPath, mode: 0o644, kind: tar.TypeReg, body: "x"},
		}
		if _, err := extractLCU(stage, lcuTestArchive(t, entries)); err == nil {
			t.Fatalf("extractLCU accepted archive with depth %d (> %d)", len(parts), lcuArchiveMaxDepth)
		}
		if got := countStageNodes(t, stage); got > 3 {
			t.Fatalf("deep-path rejection created %d staging entries, want <= 3", got)
		}
	})

	t.Run("implicit parent directories across distinct prefixes exceed entry limit", func(t *testing.T) {
		// Each file sits at depth 46 (<= lcuArchiveMaxDepth) under a distinct prefix, so tar header
		// count stays near 100 while implicit MkdirAll directories exceed lcuArchiveMaxEntries (4096).
		const (
			prefixDepth = 44
			numFiles    = 100
		)
		entries := []lcuTarEntry{
			{name: "bundle/scripts/install.sh", mode: 0o755, body: "#!/bin/sh\n# --runtime-only\n"},
		}
		for i := range numFiles {
			parts := make([]string, 0, prefixDepth+2)
			parts = append(parts, "bundle", fmt.Sprintf("p%03d", i))
			for d := range prefixDepth - 1 {
				parts = append(parts, fmt.Sprintf("d%02d", d))
			}
			parts = append(parts, "f.txt")
			entries = append(entries, lcuTarEntry{
				name: strings.Join(parts, "/"),
				mode: 0o644,
				kind: tar.TypeReg,
				body: "ok",
			})
		}
		if len(entries) >= lcuArchiveMaxEntries {
			t.Fatalf("test setup expected tar headers (%d) < lcuArchiveMaxEntries (%d)", len(entries), lcuArchiveMaxEntries)
		}
		stage := lcuTestStage(t)
		if _, err := extractLCU(stage, lcuTestArchive(t, entries)); err == nil {
			t.Fatalf("extractLCU accepted %d files creating > %d implicit parent directories", numFiles, lcuArchiveMaxEntries)
		}
		if got := countStageNodes(t, stage); got > lcuArchiveMaxEntries {
			t.Fatalf("staging directory accumulated %d entries (> cap %d)", got, lcuArchiveMaxEntries)
		}
	})

	t.Run("implicit parent directories for symlinks exceed entry limit", func(t *testing.T) {
		const (
			prefixDepth = 44
			numLinks    = 100
		)
		entries := []lcuTarEntry{
			{name: "bundle/scripts/install.sh", mode: 0o755, body: "#!/bin/sh\n# --runtime-only\n"},
		}
		for i := range numLinks {
			parts := make([]string, 0, prefixDepth+2)
			parts = append(parts, "bundle", fmt.Sprintf("s%03d", i))
			for d := range prefixDepth - 1 {
				parts = append(parts, fmt.Sprintf("d%02d", d))
			}
			parts = append(parts, "lnk")
			entries = append(entries, lcuTarEntry{
				name: strings.Join(parts, "/"),
				mode: 0o777,
				kind: tar.TypeSymlink,
				link: ".",
			})
		}
		stage := lcuTestStage(t)
		if _, err := extractLCU(stage, lcuTestArchive(t, entries)); err == nil {
			t.Fatalf("extractLCU accepted %d symlinks creating > %d implicit parent directories", numLinks, lcuArchiveMaxEntries)
		}
		if got := countStageNodes(t, stage); got > lcuArchiveMaxEntries {
			t.Fatalf("staging directory accumulated %d entries (> cap %d)", got, lcuArchiveMaxEntries)
		}
	})

	t.Run("shared parent directories and later explicit dir headers are not double-counted", func(t *testing.T) {
		entries := []lcuTarEntry{
			{name: "bundle/scripts/install.sh", mode: 0o755, body: "#!/bin/sh\n# --runtime-only\n"},
			{name: "bundle/a/b/c/file1.txt", mode: 0o644, kind: tar.TypeReg, body: "one"},
			{name: "bundle/a/b/c/file2.txt", mode: 0o644, kind: tar.TypeReg, body: "two"},
			{name: "bundle/a/b", mode: 0o755, kind: tar.TypeDir},
			{name: "bundle/a/b/c", mode: 0o755, kind: tar.TypeDir},
		}
		if _, err := extractLCU(lcuTestStage(t), lcuTestArchive(t, entries)); err != nil {
			t.Fatalf("extractLCU rejected valid archive with shared implicit/explicit dirs: %v", err)
		}
	})
}

func countStageNodes(t *testing.T, stage string) int {
	t.Helper()
	count := 0
	err := filepath.WalkDir(stage, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != stage {
			count++
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return count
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

	t.Run("fetchLimited refuses http -> https -> http multi-hop downgrade", func(t *testing.T) {
		var upgradeSrv *httptest.Server
		upgradeSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, httpsSrv.URL+"/redirect-to-http", http.StatusFound)
		}))
		t.Cleanup(upgradeSrv.Close)

		if body, err := fetchLimited(context.Background(), upgradeSrv.URL+"/start", 1024, ""); err == nil {
			t.Fatalf("fetchLimited followed http -> https -> http downgrade and returned %q", strings.TrimSpace(string(body)))
		}
	})

	t.Run("fetchLimited enforces redirect count boundary", func(t *testing.T) {
		hopSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var remain int
			if _, err := fmt.Sscanf(r.URL.Path, "/hop/%d", &remain); err != nil {
				http.NotFound(w, r)
				return
			}
			if remain <= 0 {
				_, _ = w.Write([]byte("hop-ok"))
				return
			}
			http.Redirect(w, r, fmt.Sprintf("/hop/%d", remain-1), http.StatusFound)
		}))
		t.Cleanup(hopSrv.Close)

		prevTransport := http.DefaultTransport
		http.DefaultTransport = hopSrv.Client().Transport
		t.Cleanup(func() { http.DefaultTransport = prevTransport })

		body, err := fetchLimited(context.Background(), fmt.Sprintf("%s/hop/%d", hopSrv.URL, lcuMaxRedirects-1), 1024, "")
		if err != nil || string(body) != "hop-ok" {
			t.Fatalf("lcuMaxRedirects-1 hops: body=%q err=%v, want hop-ok / nil", string(body), err)
		}
		if _, err := fetchLimited(context.Background(), fmt.Sprintf("%s/hop/%d", hopSrv.URL, lcuMaxRedirects), 1024, ""); err == nil {
			t.Fatalf("fetchLimited allowed %d redirects (cap is %d)", lcuMaxRedirects, lcuMaxRedirects)
		}
	})
}

func TestLCURedirectPolicyRegressions(t *testing.T) {
	reqWith := func(scheme, host string) *http.Request {
		r := &http.Request{
			URL:    &url.URL{Scheme: scheme, Host: host, Path: "/lcu.tar.gz"},
			Header: make(http.Header),
		}
		r.Header.Set("Authorization", "Bearer tok")
		r.Header.Set("Cookie", "sid=1")
		return r
	}

	t.Run("initial HTTP then mixed-case HTTPS then HTTP is rejected", func(t *testing.T) {
		via := []*http.Request{reqWith("HTTP", "cdn-a.example.com"), reqWith("HtTpS", "cdn-a.example.com")}
		if err := lcuCheckRedirect("HTTP", reqWith("hTtP", "cdn-a.example.com"), via); err == nil {
			t.Fatal("expected HTTPS downgrade after earlier HTTPS hop to be rejected")
		}
	})

	t.Run("redirect count boundary allows max-1 and rejects max", func(t *testing.T) {
		viaAllowed := make([]*http.Request, lcuMaxRedirects-1)
		for i := range viaAllowed {
			viaAllowed[i] = reqWith("https", "cdn-a.example.com")
		}
		if err := lcuCheckRedirect("https", reqWith("HTTPS", "cdn-a.example.com"), viaAllowed); err != nil {
			t.Fatalf("expected %d prior hops to be allowed, got %v", len(viaAllowed), err)
		}
		viaBlocked := append(viaAllowed, reqWith("https", "cdn-a.example.com"))
		if err := lcuCheckRedirect("https", reqWith("https", "cdn-a.example.com"), viaBlocked); err == nil {
			t.Fatalf("expected %d prior hops to be rejected", len(viaBlocked))
		}
	})

	t.Run("unsupported target schemes and empty host are rejected", func(t *testing.T) {
		via := []*http.Request{reqWith("http", "cdn-a.example.com")}
		for _, tc := range []struct {
			scheme, host string
		}{
			{"file", "cdn-a.example.com"},
			{"ftp", "cdn-a.example.com"},
			{"javascript", "cdn-a.example.com"},
			{"", "cdn-a.example.com"},
			{"https", ""},
		} {
			if err := lcuCheckRedirect("http", reqWith(tc.scheme, tc.host), via); err == nil {
				t.Fatalf("expected scheme=%q host=%q to be rejected", tc.scheme, tc.host)
			}
		}
	})

	t.Run("cross-host redirect strips auth and cookie headers while same-host preserves them", func(t *testing.T) {
		via := []*http.Request{reqWith("https", "cdn-a.example.com")}
		sameHost := reqWith("https", "CDN-A.EXAMPLE.COM")
		if err := lcuCheckRedirect("https", sameHost, via); err != nil {
			t.Fatalf("same-host redirect failed: %v", err)
		}
		if sameHost.Header.Get("Authorization") == "" || sameHost.Header.Get("Cookie") == "" {
			t.Fatal("same-host redirect stripped Authorization or Cookie")
		}

		otherHost := reqWith("https", "cdn-b.example.com")
		if err := lcuCheckRedirect("https", otherHost, via); err != nil {
			t.Fatalf("cross-host redirect failed: %v", err)
		}
		if otherHost.Header.Get("Authorization") != "" || otherHost.Header.Get("Cookie") != "" {
			t.Fatal("cross-host redirect retained Authorization or Cookie")
		}
	})
}

func TestRapidLCURedirectPolicyInvariant(t *testing.T) {
	initialSchemes := []string{"http", "HTTP", "Http", "https", "HTTPS", "HtTpS"}
	viaSchemes := []string{"http", "HTTP", "Http", "https", "HTTPS", "HtTpS"}
	nextSchemes := []string{"https", "HTTPS", "HtTpS", "http", "HTTP", "HtTp", "file", "ftp", "javascript", "data", ""}
	viaHosts := []string{"cdn-a.example.com", "CDN-A.EXAMPLE.COM", "cdn-b.example.com"}
	nextHosts := []string{"cdn-a.example.com", "CDN-A.EXAMPLE.COM", "cdn-b.example.com", ""}

	rapid.Check(t, func(rt *rapid.T) {
		initialScheme := rapid.SampledFrom(initialSchemes).Draw(rt, "initialScheme")
		viaLen := rapid.IntRange(0, lcuMaxRedirects+3).Draw(rt, "viaLen")
		via := make([]*http.Request, viaLen)
		seenHTTPS := strings.EqualFold(initialScheme, "https")
		for i := range viaLen {
			s := rapid.SampledFrom(viaSchemes).Draw(rt, fmt.Sprintf("viaScheme_%d", i))
			h := rapid.SampledFrom(viaHosts).Draw(rt, fmt.Sprintf("viaHost_%d", i))
			if strings.EqualFold(s, "https") {
				seenHTTPS = true
			}
			via[i] = &http.Request{URL: &url.URL{Scheme: s, Host: h, Path: "/hop"}}
		}
		nextScheme := rapid.SampledFrom(nextSchemes).Draw(rt, "nextScheme")
		nextHost := rapid.SampledFrom(nextHosts).Draw(rt, "nextHost")
		next := &http.Request{
			URL:    &url.URL{Scheme: nextScheme, Host: nextHost, Path: "/lcu.tar.gz"},
			Header: make(http.Header),
		}
		next.Header.Set("Authorization", "Bearer secret")
		next.Header.Set("Cookie", "session=1")

		err := lcuCheckRedirect(initialScheme, next, via)
		nextLower := strings.ToLower(nextScheme)
		wantOK := viaLen < lcuMaxRedirects &&
			nextHost != "" &&
			(nextLower == "https" || (nextLower == "http" && !seenHTTPS))

		if (err == nil) != wantOK {
			rt.Fatalf("lcuCheckRedirect(init=%q, viaLen=%d, seenHTTPS=%v, next=%q://%q) err=%v, wantOK=%v",
				initialScheme, viaLen, seenHTTPS, nextScheme, nextHost, err, wantOK)
		}
		if wantOK && viaLen > 0 {
			crossHost := !strings.EqualFold(via[viaLen-1].URL.Host, nextHost)
			hasAuth := next.Header.Get("Authorization") != ""
			hasCookie := next.Header.Get("Cookie") != ""
			if crossHost && (hasAuth || hasCookie) {
				rt.Fatalf("cross-host redirect %q -> %q retained sensitive headers", via[viaLen-1].URL.Host, nextHost)
			}
			if !crossHost && (!hasAuth || !hasCookie) {
				rt.Fatalf("same-host redirect %q -> %q stripped sensitive headers", via[viaLen-1].URL.Host, nextHost)
			}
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

func TestRapidLCUExtractDirectoryBudgetInvariant(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		maxEntries := rapid.IntRange(1, 24).Draw(rt, "maxEntries")
		maxDepth := rapid.IntRange(2, 7).Draw(rt, "maxDepth")
		numOps := rapid.IntRange(1, 20).Draw(rt, "numOps")

		budget := newLCUExtractBudget(maxEntries, maxDepth)
		refDirs := make(map[string]struct{})
		refLeaves := make(map[string]struct{})
		seen := make(map[string]bool)
		refHeaders := 0

		for i := range numOps {
			depth := rapid.IntRange(1, maxDepth+2).Draw(rt, fmt.Sprintf("depth_%d", i))
			isDir := rapid.Bool().Draw(rt, fmt.Sprintf("isDir_%d", i))
			parts := make([]string, depth)
			for j := range depth {
				parts[j] = rapid.SampledFrom([]string{"a", "b", "c", "d"}).Draw(rt, fmt.Sprintf("seg_%d_%d", i, j))
			}
			name := strings.Join(parts, "/")
			if seen[name] {
				continue
			}
			// Skip conflicting file-vs-dir shapes that filesystem checks reject independently.
			if _, asDir := refDirs[name]; !isDir && asDir {
				continue
			}
			conflict := false
			for cur := path.Dir(name); cur != "." && cur != ""; cur = path.Dir(cur) {
				if _, asLeaf := refLeaves[cur]; asLeaf {
					conflict = true
					break
				}
			}
			if conflict {
				continue
			}
			seen[name] = true

			refHeaders++
			hdrErr := budget.acceptHeader()
			if (hdrErr != nil) != (refHeaders > maxEntries) {
				rt.Fatalf("acceptHeader err=%v at headers=%d maxEntries=%d", hdrErr, refHeaders, maxEntries)
			}
			if hdrErr != nil {
				break
			}

			depthErr := budget.checkDepth(name)
			if (depthErr != nil) != (depth > maxDepth) {
				rt.Fatalf("checkDepth(%q) err=%v at depth=%d maxDepth=%d", name, depthErr, depth, maxDepth)
			}
			if depthErr != nil {
				break
			}

			dirTarget := path.Dir(name)
			leafCount := 1
			if isDir {
				dirTarget = name
				leafCount = 0
			}
			refPending := make(map[string]struct{})
			if dirTarget != "." && dirTarget != "" {
				for cur := dirTarget; cur != "." && cur != ""; cur = path.Dir(cur) {
					if _, exists := refDirs[cur]; !exists {
						refPending[cur] = struct{}{}
					}
				}
			}
			wantTotal := len(refDirs) + len(refLeaves) + len(refPending) + leafCount
			added, resErr := budget.reserve(dirTarget, leafCount)
			if (resErr != nil) != (wantTotal > maxEntries) {
				rt.Fatalf("reserve(%q, %d) err=%v, wantTotal=%d maxEntries=%d", dirTarget, leafCount, resErr, wantTotal, maxEntries)
			}
			if resErr != nil {
				if budget.inodes > maxEntries {
					rt.Fatalf("budget.inodes=%d exceeded maxEntries=%d on rejection", budget.inodes, maxEntries)
				}
				break
			}
			if len(added) != len(refPending) {
				rt.Fatalf("reserve(%q) added=%v len=%d, want %d", dirTarget, added, len(added), len(refPending))
			}
			budget.commit(added, leafCount)
			for d := range refPending {
				refDirs[d] = struct{}{}
			}
			if !isDir {
				refLeaves[name] = struct{}{}
			}
			if budget.inodes != len(refDirs)+len(refLeaves) {
				rt.Fatalf("budget.inodes=%d, want %d (dirs=%d leaves=%d)", budget.inodes, len(refDirs)+len(refLeaves), len(refDirs), len(refLeaves))
			}
			if budget.inodes > maxEntries {
				rt.Fatalf("budget.inodes=%d exceeded maxEntries=%d", budget.inodes, maxEntries)
			}
		}
	})
}
