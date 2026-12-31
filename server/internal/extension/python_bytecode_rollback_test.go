package extension_test

// End-to-end regression for #52025: an installed Python extension that imports a sibling module must not leave
// __pycache__ inside its package directory, because every file in that directory is fingerprinted and a generated
// .pyc makes the strict rollback verification fail. The real host launches the real Python process; the registry
// performs the real install/upgrade/rollback.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/i18n"
)

const pythonBytecodeID = "example-notes"

// pythonBytecodeManifest is a minimal installable manifest: the runtime is a Python launcher speaking the plugin
// protocol, and notification_categories is a declarative contribution.
const pythonBytecodeManifest = `{
  "manifest_version": 1,
  "id": "example-notes",
  "name": "Example Notes",
  "version": "%s",
  "description": "python bytecode rollback regression fixture",
  "publisher": "example",
  "engines": {"plugin_protocol": 1},
  "runtime": {"command": {"%s": "main.py"}},
  "activation_events": ["on_startup"],
  "contributes": {"notification_categories": [{"id": "reminders", "title": "Reminders", "priority": "P2"}]},
  "permissions": {"hub": ["notify"]}
}`

// pythonBytecodeMain imports a sibling package module before answering the minimal stdio protocol handshake, then
// serves requests until the host closes stdin or stops the process.
const pythonBytecodeMain = `#!/usr/bin/env python3
import json
import os
import sys

import bytepkg.helper


def send(message):
    sys.stdout.write(json.dumps(message) + "\n")
    sys.stdout.flush()


marker = os.environ.get("PERSONA_TEST_MARKER", "")
if marker:
    with open(marker, "w", encoding="utf-8") as f:
        f.write(os.environ.get("PERSONA_TEST_VERSION", "") + ":" + bytepkg.helper.VALUE)

version = os.environ.get("PERSONA_TEST_VERSION", "1.0.0")
for line in sys.stdin:
    try:
        request = json.loads(line)
    except ValueError:
        continue
    request_id = request.get("id")
    method = request.get("method", "")
    if method == "initialize":
        result = {"protocol": 1, "id": "example-notes", "version": version}
    elif request_id is not None:
        result = {}
    else:
        continue
    send({"jsonrpc": "2.0", "id": request_id, "result": result})
`

const pythonBytecodeHelperInit = `"""Test package."""
`

const pythonBytecodeHelper = `VALUE = "helper-ok"
`

// pythonBytecodeStore is an in-memory extension.Store sufficient for single-record install/upgrade/rollback.
type pythonBytecodeStore struct {
	mu      sync.Mutex
	rows    map[string]extension.Record
	secrets map[string]map[string]string
}

func newPythonBytecodeStore() *pythonBytecodeStore {
	return &pythonBytecodeStore{rows: map[string]extension.Record{}, secrets: map[string]map[string]string{}}
}

func (s *pythonBytecodeStore) Extensions(context.Context) ([]extension.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]extension.Record, 0, len(s.rows))
	for _, row := range s.rows {
		out = append(out, row)
	}
	return out, nil
}

func (s *pythonBytecodeStore) PutExtension(_ context.Context, row extension.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows[row.ID] = row
	return nil
}

func (s *pythonBytecodeStore) DeleteExtension(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.rows, id)
	delete(s.secrets, id)
	return nil
}

func (s *pythonBytecodeStore) ExtensionSecrets(_ context.Context, id string) (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for k, v := range s.secrets[id] {
		out[k] = v
	}
	return out, nil
}

func (s *pythonBytecodeStore) PutExtensionSecret(_ context.Context, id, name, sealed string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.secrets[id] == nil {
		s.secrets[id] = map[string]string{}
	}
	s.secrets[id][name] = sealed
	return nil
}

func (s *pythonBytecodeStore) DeleteExtensionSecret(_ context.Context, id, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.secrets[id], name)
	return nil
}

func (s *pythonBytecodeStore) AddExtensionAudit(context.Context, string, string, string, json.RawMessage) error {
	return nil
}

type pythonBytecodeSealer struct{}

func (pythonBytecodeSealer) Seal(plain string) (string, error)  { return plain, nil }
func (pythonBytecodeSealer) Open(sealed string) (string, error) { return sealed, nil }

func newPythonBytecodeRegistry(t *testing.T) *extension.Registry {
	t.Helper()
	r := extension.NewRegistry(t.TempDir(), newPythonBytecodeStore(), pythonBytecodeSealer{}, 202611100000)
	r.Logf = t.Logf
	return r
}

// writePythonPackage writes a minimal installable Python extension with a sibling package module.
func writePythonPackage(t *testing.T, dir, version string) {
	t.Helper()
	platform := runtime.GOOS + "-" + runtime.GOARCH
	manifest := fmt.Sprintf(pythonBytecodeManifest, version, platform)
	if err := os.WriteFile(filepath.Join(dir, extension.ManifestFile), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(dir, "main.py")
	if err := os.WriteFile(mainPath, []byte(pythonBytecodeMain), 0o755); err != nil {
		t.Fatal(err)
	}
	pkgDir := filepath.Join(dir, "bytepkg")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "__init__.py"), []byte(pythonBytecodeHelperInit), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "helper.py"), []byte(pythonBytecodeHelper), 0o644); err != nil {
		t.Fatal(err)
	}
}

func installPythonVersion(t *testing.T, r *extension.Registry, version string) *extension.Extension {
	t.Helper()
	src := t.TempDir()
	writePythonPackage(t, src, version)
	ctx := context.Background()
	pv, err := r.Preview(ctx, src, "")
	if err != nil {
		t.Fatalf("preview %s: %v", version, err)
	}
	p, err := r.Install(ctx, pv.ID, pv.Digest, "test")
	if err != nil {
		t.Fatalf("install %s: %v", version, err)
	}
	return p
}

func upgradePythonVersion(t *testing.T, r *extension.Registry, version string) {
	t.Helper()
	src := t.TempDir()
	writePythonPackage(t, src, version)
	ctx := context.Background()
	pv, err := r.Preview(ctx, src, pythonBytecodeID)
	if err != nil {
		t.Fatalf("preview upgrade %s: %v", version, err)
	}
	if _, err := r.Upgrade(ctx, pythonBytecodeID, pv.ID, pv.Digest, "test"); err != nil {
		t.Fatalf("upgrade to %s: %v", version, err)
	}
}

// waitForMarker waits for the Python process to announce that import helper succeeded.
func waitForMarker(t *testing.T, path string) string {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if b, err := os.ReadFile(path); err == nil && string(b) != "" {
			return string(b)
		}
		if time.Now().After(deadline) {
			t.Fatalf("python process did not write marker %s", path)
		}
		select {
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// findBytecode returns every __pycache__ directory or .pyc file under root.
func findBytecode(t *testing.T, root string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() && entry.Name() == "__pycache__" {
			found = append(found, path)
		} else if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".pyc") {
			found = append(found, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// startPythonViaHost runs the installed package through the real host, the same launch path as the hub.
func startPythonViaHost(t *testing.T, dir, version string) *host.Proc {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not available")
	}
	marker := filepath.Join(t.TempDir(), "marker")
	spec := host.Spec{
		ID:       pythonBytecodeID,
		Name:     "Example Notes",
		Command:  filepath.Join(dir, "main.py"),
		Dir:      dir,
		CleanEnv: true,
		Startup:  true,
		RPC:      true,
		Logf:     t.Logf,
		Env: []string{
			"PERSONA_PLUGIN_ID=" + pythonBytecodeID,
			"PERSONA_PLUGIN_DIR=" + dir,
			"PERSONA_TEST_MARKER=" + marker,
			"PERSONA_TEST_VERSION=" + version,
			"PATH=" + filepath.Dir(python) + string(os.PathListSeparator) + os.Getenv("PATH"),
		},
	}
	proc := host.Start(context.Background(), spec)
	t.Cleanup(proc.Stop)
	if got := waitForMarker(t, marker); got != version+":helper-ok" {
		t.Fatalf("python marker = %q, want %q", got, version+":helper-ok")
	}
	return proc
}

// runPythonWithoutBytecodeGuard runs the package exactly as a plain Python invocation with the bytecode variable
// absent, proving Python itself populates the package directory when the guard is missing.
func runPythonWithoutBytecodeGuard(t *testing.T, dir, version string) {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not available")
	}
	marker := filepath.Join(t.TempDir(), "marker")
	cmd := exec.Command(python, "main.py")
	cmd.Dir = dir
	env := make([]string, 0, len(os.Environ())+3)
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if key == "PYTHONDONTWRITEBYTECODE" || key == "PYTHONPYCACHEPREFIX" {
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		"PERSONA_TEST_MARKER="+marker,
		"PERSONA_TEST_VERSION="+version,
		"PYTHONUNBUFFERED=1")
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		t.Fatalf("start python: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	waitForMarker(t, marker)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && len(findBytecode(t, dir)) == 0 {
		select {
		case <-time.After(50 * time.Millisecond):
		}
	}
	if found := findBytecode(t, dir); len(found) == 0 {
		t.Fatalf("without PYTHONDONTWRITEBYTECODE, Python wrote no bytecode under %s", dir)
	}
}

func rollbackErrorKey(err error) string {
	var message *i18n.Message
	if errors.As(err, &message) {
		return message.Key
	}
	return ""
}

// The fixed launch environment keeps the installed directory pristine through a real run, and the strict
// fingerprint verification then accepts the rollback and the restored v1 runs again.
func TestPythonExtensionRunUpgradeRollbackKeepsPackageClean(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not available")
	}
	r := newPythonBytecodeRegistry(t)
	v1 := installPythonVersion(t, r, "1.0.0")
	v1Dir := v1.Dir

	proc := startPythonViaHost(t, v1Dir, "1.0.0")
	if found := findBytecode(t, v1Dir); len(found) != 0 {
		t.Fatalf("v1 run created bytecode: %v", found)
	}
	// Upgrade replaces the active runtime; stop v1 before the registry commits the new version.
	proc.Stop()

	upgradePythonVersion(t, r, "2.0.0")
	current := r.Get(pythonBytecodeID)
	if current.Record.Version != "2.0.0" || current.Record.PreviousVersion != "1.0.0" {
		t.Fatalf("upgrade record = %+v", current.Record)
	}
	if current.Record.PreviousPackageDigest == "" {
		t.Fatal("upgrade did not capture the previous package fingerprint; strict verification is not exercised")
	}

	rolled, err := r.Rollback(context.Background(), pythonBytecodeID, "test")
	if err != nil {
		t.Fatalf("rollback with a pristine v1 directory failed: %v", err)
	}
	if rolled.Record.Version != "1.0.0" {
		t.Fatalf("rolled back to %q, want 1.0.0", rolled.Record.Version)
	}
	if filepath.Clean(rolled.Dir) != filepath.Clean(v1Dir) {
		t.Fatalf("restored dir = %q, want %q", rolled.Dir, v1Dir)
	}
	if found := findBytecode(t, v1Dir); len(found) != 0 {
		t.Fatalf("rollback verification passed despite bytecode: %v", found)
	}

	startPythonViaHost(t, rolled.Dir, "1.0.0")
	if found := findBytecode(t, rolled.Dir); len(found) != 0 {
		t.Fatalf("restored v1 run created bytecode: %v", found)
	}
}

// External modification of the previous package must still fail closed: the strict fingerprint comparison is not
// relaxed for Python bytecode.
func TestRollbackRejectsPythonBytecodeTampering(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not available")
	}
	r := newPythonBytecodeRegistry(t)
	v1 := installPythonVersion(t, r, "1.0.0")
	upgradePythonVersion(t, r, "2.0.0")

	bytecodeDir := filepath.Join(v1.Dir, "bytepkg", "__pycache__")
	if err := os.MkdirAll(bytecodeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bytecodeDir, "helper.cpython-311.pyc"), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}

	before := r.Get(pythonBytecodeID).Record
	_, err := r.Rollback(context.Background(), pythonBytecodeID, "test")
	if key := rollbackErrorKey(err); key != "extension-identity.rollback_digest_mismatch" {
		t.Fatalf("rollback error key = %q, want extension-identity.rollback_digest_mismatch (err=%v)", key, err)
	}
	after := r.Get(pythonBytecodeID).Record
	if after.Version != before.Version || after.PackageDigest != before.PackageDigest ||
		after.PreviousPackageDigest != before.PreviousPackageDigest {
		t.Fatalf("refused rollback changed the active record: before=%+v after=%+v", before, after)
	}
}

// Without the bytecode guard, a plain Python run dirties the installed directory and the subsequent rollback is
// rejected by the same strict verification. This proves the regression test catches a missing launch guard.
func TestRollbackRejectsPythonBytecodeGeneratedWithoutGuard(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not available")
	}
	r := newPythonBytecodeRegistry(t)
	v1 := installPythonVersion(t, r, "1.0.0")
	upgradePythonVersion(t, r, "2.0.0")

	runPythonWithoutBytecodeGuard(t, v1.Dir, "1.0.0")

	_, err := r.Rollback(context.Background(), pythonBytecodeID, "test")
	if key := rollbackErrorKey(err); key != "extension-identity.rollback_digest_mismatch" {
		t.Fatalf("rollback error key = %q, want extension-identity.rollback_digest_mismatch (err=%v)", key, err)
	}
	if got := r.Get(pythonBytecodeID).Record.Version; got != "2.0.0" {
		t.Fatalf("refused rollback left version %q, want 2.0.0", got)
	}
}
