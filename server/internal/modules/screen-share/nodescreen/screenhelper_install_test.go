package nodescreen

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/screenport"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The module's service is the optional installer capability the node dispatches screen.helper_install to.
var _ screenport.HelperInstaller = (*Service)(nil)

func gzipForTest(t *testing.T, b []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	if _, err := zw.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func gunzipForTest(t *testing.T, gz []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(zr); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// serveHelper stands in for the release site and returns the install source the hub would hand the node.
func serveHelper(t *testing.T, gz []byte) (streamInstallSource, func()) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(gz) }))
	bin := gunzipForTest(t, gz)
	sum := sha256.Sum256(gz)
	binSum := sha256.Sum256(bin)
	return streamInstallSource{
		URLs:         []string{srv.URL + "/persona-screen-windows-amd64.exe.gz"},
		Size:         int64(len(gz)),
		SHA256:       hex.EncodeToString(sum[:]),
		BinarySHA256: hex.EncodeToString(binSum[:]),
	}, srv.Close
}

// withInstallSandbox points the installer at a temp dir and makes it believe it runs on Windows.
func withInstallSandbox(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	oldDir, oldName, oldVersion, oldRename, oldSupported := screenport.HelperCopyDir, streamHelperName, streamHelperVersion, streamHelperRename, streamHelperSupported
	oldEnv, hadEnv := os.LookupEnv(screenStreamHelperEnv)
	screenport.HelperCopyDir = func() string { return dir }
	streamHelperName = func() string { return "persona-screen.exe" }
	streamHelperVersion = func(context.Context, string) (string, error) { return "persona-screen 0.1.0 (wire 1)", nil }
	streamHelperRename = os.Rename
	streamHelperSupported = func() bool { return true }
	_ = os.Unsetenv(screenStreamHelperEnv)
	t.Cleanup(func() {
		screenport.HelperCopyDir, streamHelperName, streamHelperVersion, streamHelperRename, streamHelperSupported = oldDir, oldName, oldVersion, oldRename, oldSupported
		if hadEnv {
			_ = os.Setenv(screenStreamHelperEnv, oldEnv)
		} else {
			_ = os.Unsetenv(screenStreamHelperEnv)
		}
		streamPreflights.reset()
	})
	return dir
}

// installErrorCode returns the rpc error code of a failed install, insisting the error is one.
func installErrorCode(t *testing.T, err error) string {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("err = %v, want *rpc.Error", err)
	}
	return re.Code
}

func TestStreamHelperInstallVerifiesThenInstalls(t *testing.T) {
	dir := withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()

	state, err := streamHelperInstall(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	if state.Version != "0.1.0" || state.SHA256 != src.BinarySHA256 {
		t.Fatalf("state = %+v", state)
	}
	got, err := os.ReadFile(filepath.Join(dir, "persona-screen.exe"))
	if err != nil || string(got) != "MZ fake helper" {
		t.Fatalf("installed bytes = %q, %v", got, err)
	}
	side, err := readStreamSidecar()
	if err != nil || side.SHA256 != src.BinarySHA256 {
		t.Fatalf("sidecar = %+v, %v", side, err)
	}
}

func TestStreamHelperInstallRefusesAWrongArchiveHash(t *testing.T) {
	dir := withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	src.SHA256 = strings.Repeat("0", 64)

	if _, err := streamHelperInstall(context.Background(), src); installErrorCode(t, err) != "checksum_mismatch" {
		t.Fatalf("err = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "persona-screen.exe")); !os.IsNotExist(statErr) {
		t.Fatalf("nothing may be installed, stat = %v", statErr)
	}
}

func TestStreamHelperInstallRefusesAWrongBinaryHash(t *testing.T) {
	dir := withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	src.BinarySHA256 = strings.Repeat("0", 64)

	if _, err := streamHelperInstall(context.Background(), src); installErrorCode(t, err) != "checksum_mismatch" {
		t.Fatalf("err = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "persona-screen.exe")); !os.IsNotExist(statErr) {
		t.Fatalf("nothing may be installed, stat = %v", statErr)
	}
	// The download and the unpacked binary are cleaned up: a refused install leaves nothing behind.
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("left behind = %v, %v", entries, err)
	}
}

func TestStreamHelperInstallRefusesAnotherBinary(t *testing.T) {
	withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	streamHelperVersion = func(context.Context, string) (string, error) { return "something-else 1.0", nil }

	if _, err := streamHelperInstall(context.Background(), src); installErrorCode(t, err) != "bad_helper" {
		t.Fatalf("err = %v", err)
	}
}

func TestStreamHelperInstallReportsBusyWhenTheTargetIsInUse(t *testing.T) {
	withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	streamHelperRename = func(string, string) error { return errors.New("The process cannot access the file") }

	if _, err := streamHelperInstall(context.Background(), src); installErrorCode(t, err) != "busy" {
		t.Fatalf("err = %v", err)
	}
}

func TestStreamHelperInstallReportsDownloadFailure(t *testing.T) {
	withInstallSandbox(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "gone", http.StatusNotFound)
	}))
	defer srv.Close()
	src := streamInstallSource{
		URLs:         []string{srv.URL + "/persona-screen-windows-amd64.exe.gz"},
		Size:         10,
		SHA256:       strings.Repeat("a", 64),
		BinarySHA256: strings.Repeat("b", 64),
	}

	if _, err := streamHelperInstall(context.Background(), src); installErrorCode(t, err) != "download_failed" {
		t.Fatalf("err = %v", err)
	}
}

func TestStreamHelperInstallReportsInstallFailure(t *testing.T) {
	dir := withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	// The helper copy directory cannot be created: its parent is a regular file.
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	screenport.HelperCopyDir = func() string { return filepath.Join(blocker, "bin") }

	if _, err := streamHelperInstall(context.Background(), src); installErrorCode(t, err) != "install_failed" {
		t.Fatalf("err = %v", err)
	}
}

func TestStreamHelperInstallRefusesANonHTTPAddress(t *testing.T) {
	withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	src.URLs = []string{"file:///tmp/persona-screen.gz"}

	if _, err := streamHelperInstall(context.Background(), src); installErrorCode(t, err) != "bad_request" {
		t.Fatalf("err = %v", err)
	}
}

func TestInstallHelperLeavesAnExternalHelperAlone(t *testing.T) {
	withInstallSandbox(t)
	t.Setenv(screenStreamHelperEnv, `C:\custom\persona-screen.exe`)
	raw, _ := json.Marshal(streamInstallSource{URLs: []string{"https://example.invalid/x.gz"}, Size: 1, SHA256: strings.Repeat("a", 64), BinarySHA256: strings.Repeat("b", 64)})

	if _, err := (&Service{}).InstallHelper(context.Background(), raw); installErrorCode(t, err) != "externally_managed" {
		t.Fatalf("err = %v", err)
	}
}

func TestInstallHelperNeedsAHelperCapableComputer(t *testing.T) {
	withInstallSandbox(t)
	streamHelperSupported = func() bool { return false }
	raw, _ := json.Marshal(streamInstallSource{URLs: []string{"https://example.invalid/x.gz"}, Size: 1, SHA256: strings.Repeat("a", 64), BinarySHA256: strings.Repeat("b", 64)})

	if _, err := (&Service{}).InstallHelper(context.Background(), raw); installErrorCode(t, err) != "video_unavailable" {
		t.Fatalf("err = %v", err)
	}
}
