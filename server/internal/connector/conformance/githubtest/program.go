package githubtest

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connector/proc"
	"github.com/nwverse/persona/server/internal/connector/serve"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// RunChild is retained as a no-op hook for test binaries now that the standalone
// marketplace binary under extensions/github serves every GitHub conformance fixture.
func RunChild() {}

var (
	builtMarketOnce sync.Once
	builtMarketBin  string
	builtMarketMan  []byte
	builtMarketErr  error
)

func buildMarketplaceBinary(t *testing.T) (binary string, manifestRaw []byte) {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is required to compile the marketplace GitHub extension")
	}
	root := repoRoot(t)
	extDir := filepath.Join(root, "extensions", "github")
	builtMarketOnce.Do(func() {
		dir, err := os.MkdirTemp("", "persona-githubtest-bin-*")
		if err != nil {
			builtMarketErr = err
			return
		}
		bin := filepath.Join(dir, "github")
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "go", "build", "-buildvcs=false", "-trimpath", "-o", bin, ".")
		cmd.Dir = extDir
		cmd.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off", "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			builtMarketErr = &execError{err: err, out: string(out)}
			return
		}
		raw, err := os.ReadFile(filepath.Join(extDir, "persona-extension.json"))
		if err != nil {
			builtMarketErr = err
			return
		}
		builtMarketBin = bin
		builtMarketMan = raw
	})
	if builtMarketErr != nil {
		t.Fatalf("build marketplace github extension: %v", builtMarketErr)
	}
	return builtMarketBin, builtMarketMan
}

type execError struct {
	err error
	out string
}

func (e *execError) Error() string { return e.err.Error() + "\n" + e.out }

type memory struct {
	mu   sync.Mutex
	data []byte
}

func (s *memory) Load(context.Context) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data, nil
}

func (s *memory) Save(_ context.Context, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data = data
	return nil
}

func (s *memory) Delete(ctx context.Context) error { return s.Save(ctx, nil) }

// proxyToURL forwards TLS requests intercepted for api.github.com to a plain HTTP
// httptest.Server URL, stubbing /notifications with [] when inbox is false.
func proxyToURL(t *testing.T, apiRoot string, inbox bool) http.Handler {
	t.Helper()
	var target *url.URL
	if apiRoot != "" {
		var err error
		target, err = url.Parse(apiRoot)
		if err != nil {
			t.Fatalf("parse apiRoot %q: %v", apiRoot, err)
		}
	}
	transport := &http.Transport{DisableKeepAlives: true}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !inbox && r.URL.Path == "/notifications" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("[]"))
			return
		}
		if target == nil {
			http.Error(w, "no upstream fixture configured", http.StatusBadGateway)
			return
		}
		req := r.Clone(r.Context())
		req.RequestURI = ""
		req.URL.Scheme = target.Scheme
		req.URL.Host = target.Host
		resp, err := transport.RoundTrip(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, vals := range resp.Header {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	})
}

// Start runs the standalone extensions/github stdio binary against apiRoot with the given owner store.
// The caller selects the source before starting the connector, just as the Manager does.
func Start(t *testing.T, apiRoot string, secrets connectorwire.Secrets, inbox bool) *proc.Conn {
	t.Helper()
	return startMarketplace(t, proxyToURL(t, apiRoot, inbox), secrets)
}

func startMarketplace(t *testing.T, handler http.Handler, secrets connectorwire.Secrets) *proc.Conn {
	t.Helper()
	binary, manifestRaw := buildMarketplaceBinary(t)
	var manifest struct {
		Version     string `json:"version"`
		Contributes struct {
			Connectors []serve.Manifest `json:"connectors"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil || len(manifest.Contributes.Connectors) != 1 {
		t.Fatalf("marketplace github manifest: %v", err)
	}
	m := manifest.Contributes.Connectors[0]
	if secrets == nil {
		secrets = &memory{}
	}
	proxyURL, certPath := marketplaceProxy(t, handler)
	runDir := t.TempDir()
	link := &proc.Link{ID: m.ID}
	c := proc.New(proc.Config{ID: m.ID, Name: m.Name, Manifest: m.Of(), Link: link, Secrets: secrets, Logf: t.Logf,
		Identity: &connectorwire.ExtensionIdentity{Extension: m.ID, Source: extension.SourceInstalled, Version: manifest.Version},
		GhToken: func(_ context.Context, machine, host string) (string, error) {
			if machine == "read-only" {
				return "read-only", nil
			}
			return "example-token", nil
		}})
	link.Proc = host.Start(t.Context(), host.Spec{ID: m.ID, Command: binary, Dir: runDir, RPC: true, Startup: true, Logf: t.Logf,
		Env: []string{"SSL_CERT_FILE=" + certPath, "NO_PROXY=127.0.0.1,localhost", "no_proxy=127.0.0.1,localhost",
			"HTTP_PROXY=" + proxyURL, "HTTPS_PROXY=" + proxyURL, "http_proxy=" + proxyURL, "https_proxy=" + proxyURL,
			"ALL_PROXY=" + proxyURL, "all_proxy=" + proxyURL},
		Init: func(context.Context) (extension.InitializeParams, error) {
			return extension.InitializeParams{Extension: extension.ExtensionInfo{ID: m.ID, Version: manifest.Version},
				Granted: extension.Permissions{GhLogin: true},
				Active:  map[string][]string{"connectors": {m.ID}}}, nil
		},
		Handle: func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
			return c.Handle(ctx, strings.TrimPrefix(method, "connector."), raw)
		},
		OnEvent: func(event string, params json.RawMessage) { c.Event(strings.TrimPrefix(event, "connector."), params) },
	})
	t.Cleanup(link.Proc.Stop)
	return c
}

// Open starts the standalone extensions/github binary with a synthetic machine login.
func Open(t *testing.T, apiRoot string) *proc.Conn {
	t.Helper()
	return open(t, apiRoot, false)
}

// OpenHandler serves h on loopback HTTP and runs the standalone extensions/github binary against it.
func OpenHandler(t *testing.T, h http.Handler) *proc.Conn {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return Open(t, srv.URL)
}

func open(t *testing.T, apiRoot string, inbox bool) *proc.Conn {
	t.Helper()
	c := Start(t, apiRoot, nil, inbox)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if _, err := c.SetAuth(ctx, serve.AuthSource{Source: "machine", Machine: "mac"}); err != nil {
		t.Fatal(err)
	}
	go c.Run(t.Context())
	go c.Watch(t.Context(), func(connectorwire.Scope) {})
	changed, _ := json.Marshal(serve.ChangedEvent{Contribution: mID, Scope: "inbox"})
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		c.Event(serve.EChanged, changed)
		if c.Status(ctx).State == connectorwire.StateOK && len(c.Actions()) == 2 {
			if !inbox {
				return c
			}
			if rows, err := c.Collect(ctx); err == nil && len(rows) > 0 {
				return c
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("GitHub sign-in: %+v", c.Status(ctx))
		case <-tick.C:
		}
	}
}

// Marketplace builds the official marketplace extension (the separate module under extensions/github) and runs
// that real binary against the loopback GitHub fixture through a CONNECT proxy, keeping the connector's default
// github.com host so the snapshot's host validation is the real one. The fixture certificate is trusted through
// SSL_CERT_FILE for the child only.
func Marketplace(t *testing.T, handler http.Handler) *proc.Conn {
	t.Helper()
	c := startMarketplace(t, handler, nil)

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if _, err := c.SetAuth(ctx, serve.AuthSource{Source: "machine", Machine: "mac"}); err != nil {
		t.Fatal(err)
	}
	go c.Run(t.Context())
	go c.Watch(t.Context(), func(connectorwire.Scope) {})
	// The marketplace connector polls status on the hub's 30s interval and does not emit a status-change event after
	// its asynchronous sign-in check; a changed event wakes the same refresh the hub uses in production.
	changed, _ := json.Marshal(serve.ChangedEvent{Contribution: mID, Scope: "inbox"})
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		c.Event(serve.EChanged, changed)
		st := c.Status(ctx)
		if st.State == connectorwire.StateOK && slices.ContainsFunc(c.Tools(), func(tool proto.Tool) bool {
			return tool.Name == "github_ci_snapshot_v1"
		}) {
			return c
		}
		select {
		case <-ctx.Done():
			t.Fatalf("marketplace GitHub sign-in: %+v tools=%v", st, c.Tools())
		case <-tick.C:
		}
	}
}

// WaitRateLimited nudges the program's status refresh with changed events until the cached status is rate-limited.
// The connector polls on a 30s interval and does not always emit a status event itself; the event is the same
// refresh wake the hub's Watch uses in production.
func WaitRateLimited(t *testing.T, c *proc.Conn) {
	t.Helper()
	event, _ := json.Marshal(serve.ChangedEvent{Contribution: mID, Scope: "inbox"})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		c.Event(serve.EChanged, event)
		if c.Status(t.Context()).State == connectorwire.StateRateLimited {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("connector never reported rate limited: %+v", c.Status(t.Context()))
}

const mID = "github"

// repoRoot finds the repository root from the test working directory. Tests run with the package under test as
// cwd, which can be extmgr or this helper package; the top-level marketplace module is identified by its go.mod.
func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for dir := wd; ; dir = filepath.Dir(dir) {
		modFile := filepath.Join(dir, "extensions", "github", "go.mod")
		if data, err := os.ReadFile(modFile); err == nil &&
			strings.HasPrefix(string(data), "module github.com/nwverse/persona-extensions/extensions/github") {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("marketplace github module not found above %s", wd)
		}
	}
}
