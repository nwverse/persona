package sourceproxy_test

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/modelhttp/sourceproxy"
)

type rewriteHostTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (rt rewriteHostTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	clone.URL.Scheme = rt.target.Scheme
	clone.URL.Host = rt.target.Host
	return rt.base.RoundTrip(clone)
}

func TestProxyFailClosedAndNonAllowlistZeroIntervention(t *testing.T) {
	p, err := sourceproxy.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()

	// Empty allowlist: fail-closed, zero mutation.
	t.Setenv(modelhttp.SourceHostsEnv, "")
	envMap := map[string]string{
		"GOOGLE_GEMINI_BASE_URL": "https://gw.example.com/v1",
		"GEMINI_API_KEY":         "example-key",
	}
	gotMap, scope, ok := sourceproxy.ApplyMap(p, envMap, modelhttp.Source{Role: "task_agent", Todo: "todo_1"})
	if ok || scope != "" || gotMap["GOOGLE_GEMINI_BASE_URL"] != "https://gw.example.com/v1" {
		t.Fatalf("empty allowlist mutated map: ok=%v scope=%q map=%v", ok, scope, gotMap)
	}

	// Official destination not in allowlist: fail-closed, zero mutation.
	t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")
	officialEnv := []string{"GOOGLE_GEMINI_BASE_URL=https://generativelanguage.googleapis.com", "GEMINI_API_KEY=example-key"}
	gotEnv, scope, ok := sourceproxy.ApplyEnv(p, officialEnv, modelhttp.Source{Role: "task_agent", Todo: "todo_1"})
	if ok || scope != "" || len(gotEnv) != len(officialEnv) || gotEnv[0] != officialEnv[0] {
		t.Fatalf("non-allowlisted env mutated: ok=%v scope=%q env=%v", ok, scope, gotEnv)
	}

	// Empty GOOGLE_GEMINI_BASE_URL (native Google sign-in): untouched.
	nativeMap := map[string]string{"ANTIGRAVITY_CLI_CONFIG_DIR": "/tmp/example"}
	gotNative, scope, ok := sourceproxy.ApplyMap(p, nativeMap, modelhttp.Source{Role: "main"})
	if ok || scope != "" || gotNative["NO_PROXY"] != "" {
		t.Fatalf("native sign-in map mutated: ok=%v scope=%q map=%v", ok, scope, gotNative)
	}
}

func TestProxyInjectsHeadersStreamsSSEAndReusesLease(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")

	var mu sync.Mutex
	var gotPath, gotQuery, gotKey string
	var gotHeaders http.Header
	chunkGate := make(chan struct{})

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotKey = r.Header.Get("x-goog-api-key")
		gotHeaders = r.Header.Clone()
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = fmt.Fprint(w, "data: chunk-1\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		<-chunkGate
		_, _ = fmt.Fprint(w, "data: chunk-2\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer upstream.Close()
	upstreamURL, _ := url.Parse(upstream.URL)

	p, err := sourceproxy.NewWithTransport(rewriteHostTransport{target: upstreamURL, base: http.DefaultTransport})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()

	srcA := modelhttp.Source{Role: "task_agent", Todo: "todo_alpha", Routine: "routine_1", Session: "sess_1", Purpose: "custom.run"}
	srcB := modelhttp.Source{Role: "background", Purpose: "launcher.check"}

	baseA1, scopeA1, ok := p.Acquire("https://gw.example.com/prefix", srcA)
	if !ok || !strings.HasPrefix(baseA1, "http://127.0.0.1:") || !strings.Contains(baseA1, "/p/") || !strings.HasPrefix(scopeA1, "src:") {
		t.Fatalf("Acquire(srcA) = (%q, %q, %v)", baseA1, scopeA1, ok)
	}
	baseA2, scopeA2, ok := p.Acquire("https://gw.example.com/prefix", srcA)
	if !ok || baseA2 != baseA1 || scopeA2 != scopeA1 {
		t.Fatalf("expected lease reuse for identical (upstream, source): (%q,%q) vs (%q,%q)", baseA2, scopeA2, baseA1, scopeA1)
	}
	baseB, scopeB, ok := p.Acquire("https://gw.example.com/prefix", srcB)
	if !ok || baseB == baseA1 || scopeB == scopeA1 {
		t.Fatalf("expected distinct lease for distinct source: (%q,%q) vs (%q,%q)", baseB, scopeB, baseA1, scopeA1)
	}

	// Wrong token must fail closed with 404 and never hit upstream.
	proxyOrigin := strings.Split(baseA1, "/p/")[0]
	badResp, err := http.Get(proxyOrigin + "/p/0000000000000000000000000000000000000000/v1beta/models")
	if err != nil {
		t.Fatal(err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusNotFound {
		t.Fatalf("wrong token status = %d, want 404", badResp.StatusCode)
	}

	// Valid SSE request streams chunk-1 BEFORE chunk-2 is released and injects all X-Persona-* headers.
	req, err := http.NewRequest(http.MethodPost, baseA1+"/v1beta/models/gemini-4-neon:streamGenerateContent?alt=sse", strings.NewReader(`{"contents":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("x-goog-api-key", "example-gemini-key")
	req.Header.Set("X-Persona-Role", "spoofed")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()

	reader := bufio.NewReader(resp.Body)
	firstLine, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read first SSE chunk: %v", err)
	}
	if firstLine != "data: chunk-1\n" {
		t.Fatalf("first SSE line = %q, want data: chunk-1\\n", firstLine)
	}
	close(chunkGate)
	rest, _ := io.ReadAll(reader)
	if !strings.Contains(string(rest), "data: chunk-2") {
		t.Fatalf("missing second SSE chunk: %q", string(rest))
	}

	mu.Lock()
	defer mu.Unlock()
	if gotPath != "/prefix/v1beta/models/gemini-4-neon:streamGenerateContent" || gotQuery != "alt=sse" || gotKey != "example-gemini-key" {
		t.Fatalf("upstream request mismatch: path=%q query=%q key=%q", gotPath, gotQuery, gotKey)
	}
	if gotHeaders.Get(modelhttp.RoleHeader) != "task_agent" ||
		gotHeaders.Get(modelhttp.TodoHeader) != "todo_alpha" ||
		gotHeaders.Get(modelhttp.RoutineHeader) != "routine_1" ||
		gotHeaders.Get(modelhttp.SessionHeader) != "sess_1" ||
		gotHeaders.Get(modelhttp.PurposeHeader) != "custom.run" {
		t.Fatalf("upstream attribution headers = %v", gotHeaders)
	}
}

func TestProxyCrossOriginRedirectStripsSourceHeaders(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")
	prev, _ := http.NewRequest(http.MethodPost, "https://gw.example.com/v1beta/models", nil)
	next, _ := http.NewRequest(http.MethodGet, "https://other.example.com/redirected", nil)
	modelhttp.Source{Role: "task_agent", Todo: "todo_1", Purpose: "models.probe"}.Apply(next.Header)
	if err := sourceproxy.CheckRedirect("https://gw.example.com")(next, []*http.Request{prev}); err == nil {
		t.Fatal("expected cross-origin redirect to be blocked")
	}
	for name := range next.Header {
		if modelhttp.SourceHeader(name) {
			t.Fatalf("source header %q leaked across origins", name)
		}
	}
}

func TestProxyMergeNoProxyIdempotent(t *testing.T) {
	merged := sourceproxy.MergeNoProxy("internal.example,localhost")
	for _, want := range []string{"internal.example", "localhost", "127.0.0.1", "::1"} {
		if !strings.Contains(merged, want) {
			t.Fatalf("MergeNoProxy missing %q in %q", want, merged)
		}
	}
	if again := sourceproxy.MergeNoProxy(merged); again != merged {
		t.Fatalf("MergeNoProxy not idempotent: %q vs %q", again, merged)
	}
}

func TestRunChildLifecycleAndHeaders(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell test script uses POSIX sh")
	}
	t.Setenv(modelhttp.SourceHostsEnv, "127.0.0.1")

	var mu sync.Mutex
	var gotRole, gotTodo, gotPurpose string
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotRole = r.Header.Get(modelhttp.RoleHeader)
		gotTodo = r.Header.Get(modelhttp.TodoHeader)
		gotPurpose = r.Header.Get(modelhttp.PurposeHeader)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer gw.Close()

	// Non-allowlisted upstream returns handled=false without launching child.
	t.Setenv(modelhttp.SourceHostsEnv, "gw.example.com")
	_, handled, err := sourceproxy.RunChild(context.Background(), "/nonexistent", []string{"/nonexistent"}, []string{"GOOGLE_GEMINI_BASE_URL=" + gw.URL}, modelhttp.Source{Role: "task_agent", Todo: "todo_9"})
	if handled || err != nil {
		t.Fatalf("non-allowlisted RunChild = (handled=%v, err=%v), want (false, nil)", handled, err)
	}

	// Allowlisted upstream runs child against in-process loopback proxy and propagates exit code.
	t.Setenv(modelhttp.SourceHostsEnv, "127.0.0.1")
	helperBin, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not found")
	}
	scriptPath := filepath.Join(t.TempDir(), "fake-agy.sh")
	// Use a small Go or curl-free check? Check if curl or python3 exists to hit $GOOGLE_GEMINI_BASE_URL.
	pyBin, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not found")
	}
	script := fmt.Sprintf(`#!/bin/sh
set -e
%s -I -c "import os, urllib.request; u = os.environ['GOOGLE_GEMINI_BASE_URL']; assert u.startswith('http://127.0.0.1:'), u; assert '127.0.0.1' in os.environ.get('NO_PROXY', ''); urllib.request.urlopen(u + '/v1beta/models:streamGenerateContent').read()"
exit "$FAKE_EXIT_CODE"
`, pyBin)
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	env := append(os.Environ(),
		"GOOGLE_GEMINI_BASE_URL="+gw.URL,
		"FAKE_EXIT_CODE=0",
	)
	code, handled, err := sourceproxy.RunChild(context.Background(), helperBin, []string{helperBin, scriptPath}, env, modelhttp.Source{
		Role:    "task_agent",
		Todo:    "todo_child_1",
		Purpose: "pane.run",
	})
	if err != nil || !handled || code != 0 {
		t.Fatalf("RunChild(exit 0) = (code=%d, handled=%v, err=%v)", code, handled, err)
	}
	mu.Lock()
	if gotRole != "task_agent" || gotTodo != "todo_child_1" || gotPurpose != "pane.run" {
		mu.Unlock()
		t.Fatalf("child headers = (%q, %q, %q)", gotRole, gotTodo, gotPurpose)
	}
	mu.Unlock()

	envNonZero := append(os.Environ(), "GOOGLE_GEMINI_BASE_URL="+gw.URL, "FAKE_EXIT_CODE=7")
	code, handled, err = sourceproxy.RunChild(context.Background(), helperBin, []string{helperBin, scriptPath}, envNonZero, modelhttp.Source{Role: "background", Purpose: "launcher.check"})
	if err != nil || !handled || code != 7 {
		t.Fatalf("RunChild(exit 7) = (code=%d, handled=%v, err=%v)", code, handled, err)
	}
}
