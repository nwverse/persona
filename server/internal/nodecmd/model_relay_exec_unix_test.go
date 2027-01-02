//go:build unix

package nodecmd

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/nodeupdate"
	"github.com/nwverse/persona/server/internal/osproc"
)

// TestModelRelayExecHandoverChild is re-entered via ResidentFiles.Exec (real syscall.Exec, same PID) to verify
// that closing the Resident kernel before exec releases the ModelRelayProxy loopback port cleanly so the new
// process image immediately rebinds the exact same 127.0.0.1:<port> and restores all /mr/<token> routes (#53041).
func TestModelRelayExecHandoverChild(t *testing.T) {
	phase := os.Getenv("PERSONA_TEST_MODEL_RELAY_EXEC")
	if phase == "" {
		return
	}
	osproc.SealInherited()
	cfg := node.DefaultLocalConfig()
	tr, err := node.OpenResidentTransport(t.Context(), cfg)
	if err != nil {
		t.Fatalf("OpenResidentTransport(%s): %v", phase, err)
	}
	defer tr.Close()

	permPath := filepath.Join(cfg.DataDir, "run", "perm-occurrences.json")
	kernel := resident.New(permPath)

	switch phase {
	case "first":
		routeURL := kernel.ModelRelay().RouteURL("claude_gw")
		if routeURL == "" {
			kernel.Close()
			t.Fatal("first phase RouteURL returned empty")
		}
		files, err := tr.PrepareExec(nodeupdate.Check{SocketHandover: true, SocketHandoverIdentity: true})
		if err != nil {
			kernel.Close()
			t.Fatalf("PrepareExec: %v", err)
		}
		defer files.Close()

		// Mirror runResident's real teardown order: AttachWithTransport returns and runs defer kernel.Close()
		// BEFORE ho.files.exec() calls syscall.Exec.
		kernel.Close()

		if err := os.Setenv("PERSONA_TEST_MODEL_RELAY_EXEC", "second"); err != nil {
			t.Fatal(err)
		}
		if err := os.Setenv("PERSONA_TEST_MODEL_RELAY_WANT_URL", routeURL); err != nil {
			t.Fatal(err)
		}
		fmt.Printf("first %d %s\n", os.Getpid(), routeURL)
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		t.Fatalf("exec returned: %v", files.Exec(self, os.Args, os.Environ()))

	case "second":
		defer kernel.Close()
		wantURL := os.Getenv("PERSONA_TEST_MODEL_RELAY_WANT_URL")
		// Do NOT call RouteURL before checking Addr() and probing the old URL over HTTP.
		gotAddr := kernel.ModelRelay().Addr()
		if gotAddr == "" || !strings.HasPrefix(wantURL, "http://"+gotAddr+"/mr/") {
			t.Fatalf("second phase Addr=%q does not match wantURL=%q", gotAddr, wantURL)
		}
		// Unbound proxy must answer 503 (listener is live and route token is restored, fail-closed without manager).
		client := &http.Client{Timeout: 3 * time.Second}
		resp, err := client.Get(wantURL + "/v1/messages")
		if err != nil {
			t.Fatalf("second phase GET %s failed: %v", wantURL, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("second phase unbound GET status = %d, want 503", resp.StatusCode)
		}
		// Subsequent RouteURL must return the exact same URL.
		if gotURL := kernel.ModelRelay().RouteURL("claude_gw"); gotURL != wantURL {
			t.Fatalf("second phase RouteURL = %q, want %q", gotURL, wantURL)
		}
		fmt.Printf("second %d %s\n", os.Getpid(), wantURL)
	default:
		kernel.Close()
		t.Fatalf("unexpected phase %q", phase)
	}
}

// TestModelRelayPreservedAcrossRealExecHandover executes a real same-PID ResidentFiles.Exec transition and verifies
// that ModelRelayProxy keeps 100% identical 127.0.0.1:<port> and /mr/<token> without EADDRINUSE port drift (#53041).
func TestModelRelayPreservedAcrossRealExecHandover(t *testing.T) {
	shortResidentHome(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "-test.run=^TestModelRelayExecHandoverChild$")
	cmd.Env = append(os.Environ(), "PERSONA_TEST_MODEL_RELAY_EXEC=first")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("real exec handover child failed: %v\noutput:\n%s", err, out)
	}
	var firstPID, firstURL, secondPID, secondURL string
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) == 3 && fields[0] == "first" {
			firstPID, firstURL = fields[1], fields[2]
		}
		if len(fields) == 3 && fields[0] == "second" {
			secondPID, secondURL = fields[1], fields[2]
		}
	}
	if firstPID == "" || secondPID == "" {
		t.Fatalf("missing child phase markers in output:\n%s", out)
	}
	if firstPID != secondPID {
		t.Fatalf("PID changed across exec: %s != %s", firstPID, secondPID)
	}
	if firstURL == "" || firstURL != secondURL {
		t.Fatalf("ModelRelay URL drifted across real exec: first=%q second=%q", firstURL, secondURL)
	}
}
