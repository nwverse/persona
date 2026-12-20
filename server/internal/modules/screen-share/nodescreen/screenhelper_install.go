package nodescreen

// screen.helper_install: the hub hands the node the release's helper build for this computer (addresses, sizes,
// hashes) and the node downloads it, checks it and installs it in the helper copy directory, where
// screenStreamHelper finds it. Modelled on the iPhone bridge installer
// (internal/modules/phone-extra/iphone/install.go): verify first, swap in one rename, never leave half a file.

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/screenport"
	"github.com/nwverse/persona/server/internal/rpc"
)

// streamInstallSource is a release's helper build for this computer, as the hub found it in the manifest.
type streamInstallSource struct {
	URLs         []string `json:"urls"`
	Size         int64    `json:"size"`
	SHA256       string   `json:"sha256"`
	BinarySHA256 string   `json:"binary_sha256"`
}

// streamHelperState is what the sidecar file records about the installed helper.
type streamHelperState struct {
	Version     string    `json:"version"`
	SHA256      string    `json:"sha256"`
	InstalledAt time.Time `json:"installed_at"`
}

const (
	streamHelperBase     = "persona-screen"
	streamInstallMax     = 128 << 20
	streamInstallTimeout = 10 * time.Minute
	streamVersionTimeout = 20 * time.Second
)

var (
	streamInstallClient = &http.Client{Timeout: 0}
	// streamHelperName is the installed file name: persona-screen.exe on Windows.
	streamHelperName = func() string {
		if runtime.GOOS == "windows" {
			return streamHelperBase + ".exe"
		}
		return streamHelperBase
	}
	// streamHelperRename swaps the verified binary into place; a seam so a test can stand in a busy target.
	streamHelperRename = os.Rename
	// streamHelperVersion runs a binary's `version` and returns its line; a seam so tests need no Windows binary.
	streamHelperVersion = runStreamHelperVersion
)

func streamHelperTarget() string {
	return filepath.Join(screenport.HelperCopyDir(), streamHelperName())
}
func streamHelperSidecarPath() string { return streamHelperTarget() + ".json" }

// streamHelperStagedName is the unpacked binary's name before it is swapped in. It ends in .exe on Windows so the
// self-identification step can run it.
func streamHelperStagedName() string {
	if runtime.GOOS == "windows" {
		return "." + streamHelperBase + ".new.exe"
	}
	return "." + streamHelperBase + ".new"
}

// InstallHelper answers screen.helper_install.
func (s *Service) InstallHelper(ctx context.Context, params json.RawMessage) (any, error) {
	if !streamHelperSupported() {
		return nil, &rpc.Error{Code: "video_unavailable", Message: "this computer has no live-screen video helper"}
	}
	if strings.TrimSpace(os.Getenv(screenStreamHelperEnv)) != "" {
		return nil, &rpc.Error{Code: "externally_managed", Message: screenStreamHelperEnv + " names the helper; the hub leaves it alone"}
	}
	var src streamInstallSource
	if err := json.Unmarshal(params, &src); err != nil {
		return nil, &rpc.Error{Code: "bad_request", Message: "screen.helper_install: bad params"}
	}
	state, err := streamHelperInstall(ctx, src)
	if err != nil {
		if s.logf != nil {
			s.logf("screen helper install: %v", err)
		}
		return nil, err
	}
	streamPreflights.reset()
	return map[string]any{"version": state.Version, "sha256": state.SHA256}, nil
}

// streamHelperInstall downloads, verifies and installs the helper described by src.
func streamHelperInstall(ctx context.Context, src streamInstallSource) (streamHelperState, error) {
	sha, okSHA := normalizeStreamSHA256(src.SHA256)
	binSHA, okBin := normalizeStreamSHA256(src.BinarySHA256)
	if len(src.URLs) == 0 || src.Size <= 0 || src.Size > streamInstallMax || !okSHA || !okBin {
		return streamHelperState{}, &rpc.Error{Code: "bad_request", Message: "screen.helper_install: no build to install"}
	}
	for _, u := range src.URLs {
		if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
			return streamHelperState{}, &rpc.Error{Code: "bad_request", Message: "a build's address must be http(s)"}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, streamInstallTimeout)
	defer cancel()
	dir := screenport.HelperCopyDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return streamHelperState{}, &rpc.Error{Code: "install_failed", Message: err.Error()}
	}
	// The staged binary keeps an .exe suffix: Windows only executes files whose name ends in .exe, and the
	// self-identification step runs it before it is swapped in.
	archive := filepath.Join(dir, "."+streamHelperBase+".download.gz")
	staged := filepath.Join(dir, streamHelperStagedName())
	defer os.Remove(archive)
	defer os.Remove(staged)

	var lastErr error
	integrity := false
	for _, u := range src.URLs {
		lastErr = downloadStreamArchive(ctx, u, archive, src.Size)
		if lastErr == nil {
			var sum string
			var n int64
			sum, n, lastErr = streamFileSHA256(archive)
			if lastErr == nil && n == src.Size && sum == sha {
				break
			}
			integrity = true
			if lastErr == nil {
				lastErr = errors.New("the download is not the release's build (size or sha256)")
			}
		}
	}
	if lastErr != nil {
		code := "download_failed"
		if integrity {
			code = "checksum_mismatch"
		}
		return streamHelperState{}, &rpc.Error{Code: code, Message: lastErr.Error()}
	}
	if err := gunzipStreamArchive(archive, staged, binSHA); err != nil {
		return streamHelperState{}, &rpc.Error{Code: "checksum_mismatch", Message: err.Error()}
	}
	line, err := streamHelperVersion(ctx, staged)
	if err != nil {
		return streamHelperState{}, &rpc.Error{Code: "bad_helper", Message: "the download does not run: " + err.Error()}
	}
	version, ok := streamVersionField(line)
	if !ok {
		return streamHelperState{}, &rpc.Error{Code: "bad_helper", Message: "the download does not say it is persona-screen"}
	}
	if err := streamHelperRename(staged, streamHelperTarget()); err != nil {
		return streamHelperState{}, &rpc.Error{Code: "busy", Message: "persona-screen is in use; the hub retries later"}
	}
	state := streamHelperState{Version: version, SHA256: binSHA, InstalledAt: time.Now().UTC()}
	if err := writeStreamSidecar(state); err != nil {
		return streamHelperState{}, &rpc.Error{Code: "install_failed", Message: err.Error()}
	}
	return state, nil
}

// streamVersionField reads the version out of a `persona-screen <version> (wire <n>)` line.
func streamVersionField(line string) (string, bool) {
	fields := strings.Fields(line)
	if len(fields) < 2 || fields[0] != streamHelperBase {
		return "", false
	}
	return fields[1], true
}

func normalizeStreamSHA256(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) != sha256.Size*2 {
		return "", false
	}
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != sha256.Size {
		return "", false
	}
	return hex.EncodeToString(b), true
}

func downloadStreamArchive(ctx context.Context, url, dest string, size int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := streamInstallClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download: HTTP %d", resp.StatusCode)
	}
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(f, io.LimitReader(resp.Body, size+1))
	closeErr := f.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if n != size {
		return fmt.Errorf("download: got %d bytes, want %d", n, size)
	}
	return nil
}

func streamFileSHA256(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func gunzipStreamArchive(archive, dest, wantSHA string) error {
	in, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer in.Close()
	zr, err := gzip.NewReader(in)
	if err != nil {
		return err
	}
	defer zr.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(zr, streamInstallMax+1))
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != wantSHA {
		return errors.New("the archive does not unpack to the binary the manifest lists")
	}
	return nil
}

func runStreamHelperVersion(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, streamVersionTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "version")
	streamHelperSysProcAttr(cmd)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func writeStreamSidecar(state streamHelperState) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	path := streamHelperSidecarPath()
	tmp := path + ".new"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// readStreamSidecar reads what the last install recorded; an error means no hub-installed helper is known.
func readStreamSidecar() (streamHelperState, error) {
	data, err := os.ReadFile(streamHelperSidecarPath())
	if err != nil {
		return streamHelperState{}, err
	}
	var state streamHelperState
	if err := json.Unmarshal(data, &state); err != nil {
		return streamHelperState{}, err
	}
	return state, nil
}
