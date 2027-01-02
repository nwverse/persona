package nodeupdate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestParseLocalMirrorBase(t *testing.T) {
	allowed := []struct {
		raw  string
		want string
	}{
		{"http://artifacts.example.local:8080", "http://artifacts.example.local:8080"},
		{"http://artifacts.example.local:8080/", "http://artifacts.example.local:8080"},
		{"https://mirror.example.internal/releases/v1///", "https://mirror.example.internal/releases/v1"},
		{"  HTTP://127.0.0.1:9000/bin  ", "http://127.0.0.1:9000/bin"},
	}
	for _, tc := range allowed {
		u, err := ParseLocalMirrorBase(tc.raw)
		if err != nil {
			t.Errorf("ParseLocalMirrorBase(%q) unexpected error: %v", tc.raw, err)
			continue
		}
		if u.String() != tc.want {
			t.Errorf("ParseLocalMirrorBase(%q) = %q, want %q", tc.raw, u.String(), tc.want)
		}
	}

	rejected := []string{
		"",
		"   ",
		"ftp://mirror.example.internal/bin",
		"file:///tmp/mirror",
		"http:///no-host",
		"https:///no-host",
		"http://user:pass@mirror.example.internal:8080",
		"https://token@mirror.example.internal",
		"http://mirror.example.internal:8080?token=abc",
		"http://mirror.example.internal:8080/path#frag",
		"http://mirror.example.internal:8080?",
		"not-a-url",
	}
	for _, raw := range rejected {
		if u, err := ParseLocalMirrorBase(raw); err == nil {
			t.Errorf("ParseLocalMirrorBase(%q) = %q, want error", raw, u)
		}
	}
}

func TestLocalMirrorEnabled(t *testing.T) {
	t.Setenv(EnvNodeUpdateLocalBase, "")
	if LocalMirrorEnabled() {
		t.Fatal("LocalMirrorEnabled() = true for empty env")
	}
	t.Setenv(EnvNodeUpdateLocalBase, "http://user:pass@mirror.internal:8080")
	if LocalMirrorEnabled() {
		t.Fatal("LocalMirrorEnabled() = true for credentialed URL")
	}
	t.Setenv(EnvNodeUpdateLocalBase, "http://mirror.internal:8080/artifacts/")
	if !LocalMirrorEnabled() {
		t.Fatal("LocalMirrorEnabled() = false for valid local mirror URL")
	}
}

func TestLocalMirrorPullGzipAndRawAndFallbackCandidates(t *testing.T) {
	raw := []byte("#!/bin/sh\necho next-local-mirror-binary\n")
	gz, _, rawSHA := pullGzipFixture(t, raw)
	commit := strings.Repeat("a", 40)

	t.Run("by-sha256-gz", func(t *testing.T) {
		var seen []string
		var mu sync.Mutex
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			seen = append(seen, r.URL.Path)
			mu.Unlock()
			if r.URL.Path == "/artifacts/by-sha256/"+rawSHA+".gz" {
				_, _ = w.Write(gz)
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()
		t.Setenv(EnvNodeUpdateLocalBase, srv.URL+"/artifacts/")

		m, _, _ := testManager(t)
		res, err := m.Pull(context.Background(), proto.NodeUpdatePullParams{
			Version:      "next",
			BinarySize:   int64(len(raw)),
			BinarySHA256: rawSHA,
			Commit:       commit,
			Program:      "persona-node",
			OS:           "linux",
			Arch:         "amd64",
		})
		if err != nil {
			t.Fatalf("Pull(by-sha256.gz) failed: %v", err)
		}
		if res.ID == "" || res.Offset != int64(len(raw)) {
			t.Fatalf("Pull result = %+v, want non-empty ID and offset %d", res, len(raw))
		}
		if m.upload == nil || m.upload.ID != string(res.ID) || m.upload.Spec.SHA256 != rawSHA {
			t.Fatalf("unexpected staged upload: %+v", m.upload)
		}
		stagedBytes, err := os.ReadFile(m.upload.Path)
		if err != nil || !bytes.Equal(stagedBytes, raw) {
			t.Fatalf("staged bytes mismatch: err=%v len=%d", err, len(stagedBytes))
		}
		wantSeen := []string{"/artifacts/by-sha256/" + rawSHA + ".gz"}
		if !slices.Equal(seen, wantSeen) {
			t.Fatalf("requests = %v, want %v", seen, wantSeen)
		}
		_ = m.Abort(string(res.ID))
	})

	t.Run("404-falls-through-to-by-sha256-raw", func(t *testing.T) {
		var seen []string
		var mu sync.Mutex
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			seen = append(seen, r.URL.Path)
			mu.Unlock()
			if r.URL.Path == "/by-sha256/"+rawSHA {
				_, _ = w.Write(raw)
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()
		t.Setenv(EnvNodeUpdateLocalBase, srv.URL)

		m, _, _ := testManager(t)
		res, err := m.Pull(context.Background(), proto.NodeUpdatePullParams{
			Version:      "next",
			BinarySize:   int64(len(raw)),
			BinarySHA256: rawSHA,
			Commit:       commit,
			Program:      "persona-node",
			OS:           "linux",
			Arch:         "amd64",
		})
		if err != nil {
			t.Fatalf("Pull(by-sha256 raw) failed: %v", err)
		}
		stagedBytes, err := os.ReadFile(m.upload.Path)
		if err != nil || !bytes.Equal(stagedBytes, raw) {
			t.Fatalf("staged bytes mismatch: err=%v len=%d", err, len(stagedBytes))
		}
		wantSeen := []string{
			"/by-sha256/" + rawSHA + ".gz",
			"/by-sha256/" + rawSHA,
		}
		if !slices.Equal(seen, wantSeen) {
			t.Fatalf("requests = %v, want %v", seen, wantSeen)
		}
		_ = m.Abort(string(res.ID))
	})

	t.Run("404-falls-through-to-commit-bin-gz-and-raw", func(t *testing.T) {
		for _, wantRaw := range []bool{false, true} {
			name := "commit-bin-gz"
			targetPath := "/" + commit + "/bin/persona-node-linux-amd64.gz"
			payload := gz
			if wantRaw {
				name = "commit-bin-raw"
				targetPath = "/" + commit + "/bin/persona-node-linux-amd64"
				payload = raw
			}
			t.Run(name, func(t *testing.T) {
				var seen []string
				var mu sync.Mutex
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					seen = append(seen, r.URL.Path)
					mu.Unlock()
					if r.URL.Path == targetPath {
						_, _ = w.Write(payload)
						return
					}
					http.NotFound(w, r)
				}))
				defer srv.Close()
				t.Setenv(EnvNodeUpdateLocalBase, srv.URL)

				m, _, _ := testManager(t)
				res, err := m.Pull(context.Background(), proto.NodeUpdatePullParams{
					Version:      "next",
					BinarySize:   int64(len(raw)),
					BinarySHA256: rawSHA,
					Commit:       commit,
					Program:      "persona-node",
					OS:           "linux",
					Arch:         "amd64",
				})
				if err != nil {
					t.Fatalf("Pull(%s) failed: %v", name, err)
				}
				if res.Offset != int64(len(raw)) {
					t.Fatalf("offset = %d, want %d", res.Offset, len(raw))
				}
				if seen[len(seen)-1] != targetPath {
					t.Fatalf("last request = %q, want %q (all=%v)", seen[len(seen)-1], targetPath, seen)
				}
				_ = m.Abort(string(res.ID))
			})
		}
	})

	t.Run("all-404-returns-error-cleanly", func(t *testing.T) {
		var seen []string
		srv := httptest.NewServer(http.NotFoundHandler())
		srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen = append(seen, r.URL.Path)
			http.NotFound(w, r)
		})
		defer srv.Close()
		t.Setenv(EnvNodeUpdateLocalBase, srv.URL)

		m, _, _ := testManager(t)
		_, err := m.Pull(context.Background(), proto.NodeUpdatePullParams{
			Version:      "next",
			BinarySize:   int64(len(raw)),
			BinarySHA256: rawSHA,
			Commit:       commit,
			Program:      "persona-node",
			OS:           "linux",
			Arch:         "amd64",
		})
		if err == nil || !strings.Contains(err.Error(), "HTTP 404") {
			t.Fatalf("Pull(all-404) err = %v, want HTTP 404", err)
		}
		if len(seen) != 4 {
			t.Fatalf("expected 4 candidate requests, got %d: %v", len(seen), seen)
		}
		if m.upload != nil || m.pulling {
			t.Fatalf("dirty state after 404: upload=%v pulling=%v", m.upload != nil, m.pulling)
		}
		if left := pullFiles(t, m.exe); len(left) != 0 {
			t.Fatalf("left temp files: %v", left)
		}
	})
}

func TestLocalMirrorPullSecurityAndIntegrityRejections(t *testing.T) {
	goodRaw := bytes.Repeat([]byte("good-local-mirror-binary-"), 16)
	goodGz, _, goodSHA := pullGzipFixture(t, goodRaw)

	wrongRaw := bytes.Repeat([]byte("evil-local-mirror-binary-"), 16)
	wrongGz, _, _ := pullGzipFixture(t, wrongRaw)
	if len(wrongRaw) != len(goodRaw) {
		t.Fatalf("fixture size mismatch: %d vs %d", len(wrongRaw), len(goodRaw))
	}

	otherHost := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(goodGz)
	}))
	defer otherHost.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/wrong-sha/"):
			if strings.HasSuffix(r.URL.Path, ".gz") {
				_, _ = w.Write(wrongGz)
			} else {
				_, _ = w.Write(wrongRaw)
			}
		case strings.HasPrefix(r.URL.Path, "/short-size/"):
			_, _ = w.Write(goodRaw[:len(goodRaw)-4])
		case strings.HasPrefix(r.URL.Path, "/over-size/"):
			_, _ = w.Write(append(slices.Clone(goodRaw), []byte("extra")...))
		case strings.HasPrefix(r.URL.Path, "/cross-origin/"):
			http.Redirect(w, r, otherHost.URL+"/escaped.gz", http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/same-origin/by-sha256/"):
			http.Redirect(w, r, "/same-origin/final-target", http.StatusFound)
		case r.URL.Path == "/same-origin/final-target":
			_, _ = w.Write(goodGz)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Run("unset-env-rejected", func(t *testing.T) {
		t.Setenv(EnvNodeUpdateLocalBase, "")
		m, _, _ := testManager(t)
		_, err := m.Pull(context.Background(), proto.NodeUpdatePullParams{
			Version:      "next",
			BinarySize:   int64(len(goodRaw)),
			BinarySHA256: goodSHA,
		})
		if err == nil || !strings.Contains(err.Error(), "local mirror pull disabled") {
			t.Fatalf("unset env err = %v, want disabled error", err)
		}
	})

	t.Run("sha256-mismatch-rejected", func(t *testing.T) {
		t.Setenv(EnvNodeUpdateLocalBase, srv.URL+"/wrong-sha")
		m, _, _ := testManager(t)
		_, err := m.Pull(context.Background(), proto.NodeUpdatePullParams{
			Version:      "next",
			BinarySize:   int64(len(goodRaw)),
			BinarySHA256: goodSHA,
		})
		if err == nil || !strings.Contains(err.Error(), "binary_sha256 mismatch") {
			t.Fatalf("sha256 mismatch err = %v, want binary_sha256 mismatch", err)
		}
		if left := pullFiles(t, m.exe); len(left) != 0 {
			t.Fatalf("left temp files: %v", left)
		}
	})

	t.Run("size-mismatch-short-and-oversized-rejected", func(t *testing.T) {
		for _, prefix := range []string{"/short-size", "/over-size"} {
			t.Run(strings.TrimPrefix(prefix, "/"), func(t *testing.T) {
				t.Setenv(EnvNodeUpdateLocalBase, srv.URL+prefix)
				m, _, _ := testManager(t)
				_, err := m.Pull(context.Background(), proto.NodeUpdatePullParams{
					Version:      "next",
					BinarySize:   int64(len(goodRaw)),
					BinarySHA256: goodSHA,
				})
				if err == nil || !strings.Contains(err.Error(), "size mismatch") {
					t.Fatalf("size mismatch (%s) err = %v, want size mismatch", prefix, err)
				}
				if left := pullFiles(t, m.exe); len(left) != 0 {
					t.Fatalf("left temp files: %v", left)
				}
			})
		}
	})

	t.Run("cross-origin-redirect-rejected", func(t *testing.T) {
		t.Setenv(EnvNodeUpdateLocalBase, srv.URL+"/cross-origin")
		m, _, _ := testManager(t)
		_, err := m.Pull(context.Background(), proto.NodeUpdatePullParams{
			Version:      "next",
			BinarySize:   int64(len(goodRaw)),
			BinarySHA256: goodSHA,
		})
		if err == nil || !strings.Contains(err.Error(), "cross-origin") {
			t.Fatalf("cross-origin redirect err = %v, want cross-origin rejection", err)
		}
	})

	t.Run("same-origin-redirect-allowed", func(t *testing.T) {
		t.Setenv(EnvNodeUpdateLocalBase, srv.URL+"/same-origin")
		m, _, _ := testManager(t)
		res, err := m.Pull(context.Background(), proto.NodeUpdatePullParams{
			Version:      "next",
			BinarySize:   int64(len(goodRaw)),
			BinarySHA256: goodSHA,
		})
		if err != nil {
			t.Fatalf("same-origin redirect failed: %v", err)
		}
		_ = m.Abort(string(res.ID))
	})

	t.Run("path-traversal-params-rejected", func(t *testing.T) {
		t.Setenv(EnvNodeUpdateLocalBase, srv.URL)
		badCases := []struct {
			name   string
			params proto.NodeUpdatePullParams
		}{
			{"program-dotdot", proto.NodeUpdatePullParams{Version: "next", BinarySize: 10, BinarySHA256: goodSHA, Program: "../evil", OS: "linux", Arch: "amd64"}},
			{"program-slash", proto.NodeUpdatePullParams{Version: "next", BinarySize: 10, BinarySHA256: goodSHA, Program: "a/b", OS: "linux", Arch: "amd64"}},
			{"os-dotdot", proto.NodeUpdatePullParams{Version: "next", BinarySize: 10, BinarySHA256: goodSHA, Program: "personad", OS: "..", Arch: "amd64"}},
			{"arch-slash", proto.NodeUpdatePullParams{Version: "next", BinarySize: 10, BinarySHA256: goodSHA, Program: "personad", OS: "linux", Arch: "amd64/.."}},
			{"commit-not-40-hex", proto.NodeUpdatePullParams{Version: "next", BinarySize: 10, BinarySHA256: goodSHA, Commit: "../" + strings.Repeat("a", 37), Program: "personad", OS: "linux", Arch: "amd64"}},
			{"commit-short", proto.NodeUpdatePullParams{Version: "next", BinarySize: 10, BinarySHA256: goodSHA, Commit: "abcdef12", Program: "personad", OS: "linux", Arch: "amd64"}},
			{"binary-size-zero", proto.NodeUpdatePullParams{Version: "next", BinarySize: 0, BinarySHA256: goodSHA}},
			{"binary-size-over-max", proto.NodeUpdatePullParams{Version: "next", BinarySize: MaxSize + 1, BinarySHA256: goodSHA}},
			{"bad-sha256", proto.NodeUpdatePullParams{Version: "next", BinarySize: 10, BinarySHA256: "not-a-sha"}},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				m, _, _ := testManager(t)
				if _, err := m.Pull(context.Background(), tc.params); err == nil {
					t.Fatalf("Pull(%s) succeeded, want validation error", tc.name)
				}
			})
		}
	})

	t.Run("non-empty-urls-still-enforces-public-https-ssrf-guard-even-with-local-mirror-env", func(t *testing.T) {
		t.Setenv(EnvNodeUpdateLocalBase, srv.URL)
		m, _, _ := testManager(t)
		gzSum := sha256.Sum256(goodGz)
		for _, badURL := range []string{
			srv.URL + "/by-sha256/" + goodSHA + ".gz",
			"http://example.com/release.gz",
			"https://127.0.0.1/release.gz",
			"https://10.0.0.1/release.gz",
			"https://localhost/release.gz",
		} {
			_, err := m.Pull(context.Background(), proto.NodeUpdatePullParams{
				Version:      "next",
				URLs:         []string{badURL},
				Size:         int64(len(goodGz)),
				SHA256:       hex.EncodeToString(gzSum[:]),
				BinarySHA256: goodSHA,
			})
			if err == nil {
				t.Fatalf("Pull(URLs=[%s]) succeeded while local mirror env set; SSRF guard must stay strict", badURL)
			}
		}
	})
}
