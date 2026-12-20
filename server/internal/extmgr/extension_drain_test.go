package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension/host"
)

// Each unit has a unique file. Repeating a completed unit after restart fails the worker.
func serveDrainWorker() {
	dir := os.Getenv("DRAIN_WORK_DIR")
	mode := os.Getenv("DRAIN_WORK_MODE")
	checkpoint := filepath.Join(dir, "checkpoint")
	data, _ := os.ReadFile(checkpoint)
	next, _ := strconv.Atoi(string(data))
	var mu sync.Mutex
	paused, committing := false, false
	persist := func() {
		if err := os.WriteFile(checkpoint+".new", []byte(strconv.Itoa(next)), 0600); err != nil {
			panic(err)
		}
		if err := os.Rename(checkpoint+".new", checkpoint); err != nil {
			panic(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				mu.Lock()
				if !paused {
					f, err := os.OpenFile(filepath.Join(dir, strconv.Itoa(next)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
					if err != nil {
						panic(err)
					}
					f.Close()
					next++
				}
				mu.Unlock()
			}
		}
	}()
	_ = ext.Serve(ctx, os.Stdin, os.Stdout, ext.Program{ID: "worker", Version: "1.0.0",
		Drain: func(callCtx context.Context, req wire.DrainParams) (wire.DrainResult, error) {
			mu.Lock()
			switch req.Action {
			case wire.DrainActionDrain:
				paused = true
				if mode == "stall" {
					mu.Unlock()
					<-callCtx.Done()
					return wire.DrainResult{}, callCtx.Err()
				}
				if mode == "commit" && !committing {
					committing = true
					go func() {
						commit := time.NewTimer(1500 * time.Millisecond)
						defer commit.Stop()
						select {
						case <-ctx.Done():
							return
						case <-commit.C:
						}
						mu.Lock()
						persist()
						committing = false
						mu.Unlock()
					}()
				} else if !committing {
					persist()
				}
			case wire.DrainActionResume:
				paused = false
			}
			defer mu.Unlock()
			return wire.DrainResult{Drained: paused && !committing, SafeToCutover: !committing, Committing: committing, Resumed: !paused, Detail: strconv.Itoa(next)}, nil
		}})
}

func startDrainWorker(t *testing.T, h *Manager, id, dir, mode string) *host.Proc {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ps := h.extensions
	ctx := ps.processCtx
	if ctx == nil {
		ctx = t.Context()
	}
	proc := host.Start(ctx, host.Spec{ID: id, Command: self, Startup: true, RPC: true, Env: []string{
		"PERSONA_TEST_PLUGIN=drain", "DRAIN_WORK_DIR=" + dir, "DRAIN_WORK_MODE=" + mode,
	}})
	t.Cleanup(proc.Stop)
	ps.mu.Lock()
	ps.byID[id] = &hubExtension{id: id, proc: proc}
	ps.mu.Unlock()
	waitLong(t, "worker ready", proc.Ready)
	return proc
}

func waitDrainUnit(t *testing.T, dir string, n int) {
	t.Helper()
	waitLong(t, "completed work unit", func() bool { _, err := os.Stat(filepath.Join(dir, strconv.Itoa(n))); return err == nil })
}

func drainCheckpoint(t *testing.T, dir string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "checkpoint"))
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(string(b))
	if err != nil || n < 1 {
		t.Fatalf("invalid checkpoint %q", b)
	}
	return n
}

func TestDrainCheckpointRestart(t *testing.T) {
	h := newTestManager(t)
	h.extensions = newExtensions(t.TempDir(), nil, t.Logf)
	dir := t.TempDir()
	p := startDrainWorker(t, h, "worker", dir, "")
	waitDrainUnit(t, dir, 2)
	report := h.DrainExtensions(t.Context(), ExtensionDrainRequest{TimeoutMS: 200})
	if !report.AllSafe || !report.Drained || len(report.Extensions) != 1 {
		t.Fatalf("checkpoint: %+v", report)
	}
	n := drainCheckpoint(t, dir)
	p.Stop()
	startDrainWorker(t, h, "worker", dir, "")
	waitDrainUnit(t, dir, n+1)
	if got := h.DrainStatus(t.Context(), nil); !got.AllSafe || got.Drained {
		t.Fatalf("restarted: %+v", got)
	}
}

func TestDrainCommitWindow(t *testing.T) {
	h := newTestManager(t)
	h.extensions = newExtensions(t.TempDir(), nil, t.Logf)
	dir := t.TempDir()
	startDrainWorker(t, h, "worker", dir, "commit")
	waitDrainUnit(t, dir, 1)
	start := time.Now()
	report := h.DrainExtensions(t.Context(), ExtensionDrainRequest{TimeoutMS: 5000})
	if !report.AllSafe || !report.Drained || report.TimedOut || time.Since(start) < 1500*time.Millisecond {
		t.Fatalf("cutover: %+v", report)
	}
	if strconv.Itoa(drainCheckpoint(t, dir)) != report.Extensions[0].Result.Detail {
		t.Fatal("commit was incomplete")
	}
}

func TestDrainDeadlineAndResume(t *testing.T) {
	h := newTestManager(t)
	h.extensions = newExtensions(t.TempDir(), nil, t.Logf)
	dir := t.TempDir()
	startDrainWorker(t, h, "blocked", t.TempDir(), "stall")
	startDrainWorker(t, h, "worker", dir, "")
	waitDrainUnit(t, dir, 1)
	start := time.Now()
	report := h.DrainExtensions(t.Context(), ExtensionDrainRequest{TimeoutMS: 300})
	if !report.TimedOut || report.AllSafe || len(report.Extensions) != 2 || !report.Extensions[1].Result.Drained || time.Since(start) > time.Second {
		t.Fatalf("deadline: %+v", report)
	}
	n := drainCheckpoint(t, dir)
	got := h.ResumeExtensions(t.Context(), []string{"worker"})
	if len(got.Extensions) != 1 || !got.Extensions[0].Result.Resumed {
		t.Fatalf("resume: %+v", got)
	}
	waitDrainUnit(t, dir, n+1)
}

func TestDrainOnManagerShutdown(t *testing.T) {
	h := newRunOrderTestManager(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	select {
	case <-h.Started():
	case <-time.After(30 * time.Second):
		t.Fatal("manager start timed out")
	}
	dir := t.TempDir()
	startDrainWorker(t, h, "worker", dir, "")
	waitDrainUnit(t, dir, 1)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("manager shutdown timed out")
	}
	drainCheckpoint(t, dir)
}

func TestDrainRoutesAndCLI(t *testing.T) {
	h := newTestManager(t)
	h.extensions = newExtensions(t.TempDir(), nil, t.Logf)
	mux := http.NewServeMux()
	h.extensionRoutes(mux)
	for _, tc := range []struct{ method, path string }{{"POST", "drain"}, {"GET", "drain-status"}} {
		req := httptest.NewRequest(tc.method, "/api/v1/extensions/-/"+tc.path, strings.NewReader("{}"))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req.WithContext(withPrincipal(req.Context(), principal{Admin: true, Role: roleFull})))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s allowed non-owner: %d", tc.path, rec.Code)
		}
	}
	for _, tc := range []struct{ method, path string }{{"GET", "drain"}, {"POST", "drain-status"}} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, "/api/v1/extensions/-/"+tc.path, nil)
		mux.ServeHTTP(rec, req.WithContext(withPrincipal(req.Context(), principal{Owner: true, Role: roleFull})))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("wrong method reached proxy: %s %d", tc.path, rec.Code)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+h.cfg.Token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), principal{Owner: true, Role: roleFull})))
	}))
	defer srv.Close()
	home := t.TempDir()
	t.Setenv("PERSONA_HOME", home)
	t.Setenv("PERSONA_LISTEN", "")
	config := fmt.Sprintf(`{"listen":%q,"token":%q}`, strings.TrimPrefix(srv.URL, "http://"), h.cfg.Token)
	if err := os.WriteFile(filepath.Join(home, "hub.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	startDrainWorker(t, h, "worker", t.TempDir(), "")
	for _, action := range []string{"", "--status", "--resume"} {
		args := []string{"drain", "--timeout", "2s", "--id", "worker", "--json"}
		if action != "" {
			args = append(args, action)
		}
		var out bytes.Buffer
		if err := ExtensionCommand(t.Context(), args, nil, &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		var report ExtensionDrainReport
		if err := json.Unmarshal(out.Bytes(), &report); err != nil || len(report.Extensions) != 1 || !report.AllSafe || report.Extensions[0].Result.Resumed != (action == "--resume") {
			t.Fatalf("response %s: %v", out.String(), err)
		}
	}
	if _, err := checkExtensionArgs([]string{"drain", "--status", "--resume"}); err == nil {
		t.Fatal("accepted conflicting actions")
	}
}
