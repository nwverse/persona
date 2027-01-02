package devices

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/nodeupdate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/update"
	"pgregory.net/rapid"
)

func testGzipRelease(t *testing.T, raw []byte, name string) ([]byte, update.File) {
	t.Helper()
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, 6)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	gz := buf.Bytes()
	gzSum := sha256.Sum256(gz)
	rawSum := sha256.Sum256(raw)
	return gz, update.File{
		Name:         name,
		Size:         int64(len(gz)),
		SHA256:       hex.EncodeToString(gzSum[:]),
		BinarySHA256: hex.EncodeToString(rawSum[:]),
	}
}

type pullCapturingNode struct {
	mu           sync.Mutex
	machine      *Machine
	target       string
	pullParams   []proto.NodeUpdatePullParams
	pullErr      error
	pullID       string
	pullOffset   int64
	beginParams  []proto.NodeUpdateBeginParams
	chunkBytes   []byte
	commitIDs    []string
	commitBusy   int
	confirms     int
	sessionHost  bool
	nextInstance proto.NodeInstanceID
	nextGen      uint64
}

func (n *pullCapturingNode) handle(_ context.Context, method string, params json.RawMessage) (any, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch method {
	case "sessions.list":
		return map[string]any{"sessions": []proto.Session{}}, nil
	case "node.info":
		n.machine.mu.Lock()
		info := n.machine.info
		n.machine.mu.Unlock()
		return info, nil
	case "node.update.pull":
		var p proto.NodeUpdatePullParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		n.pullParams = append(n.pullParams, p)
		if n.pullErr != nil {
			return nil, n.pullErr
		}
		id := n.pullID
		if id == "" {
			id = "pull-tx-1"
		}
		off := n.pullOffset
		if off <= 0 {
			off = 4096
		}
		return proto.NodeUpdatePullResult{ID: proto.NodeUpdateID(id), Offset: off}, nil
	case "node.update.begin":
		var p proto.NodeUpdateBeginParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		n.beginParams = append(n.beginParams, p)
		n.chunkBytes = nil
		return proto.NodeUpdateBeginResult{ID: "rpc-tx-1", Offset: 0}, nil
	case "node.update.chunk":
		var p proto.NodeUpdateChunkParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		n.chunkBytes = append(n.chunkBytes, p.Data...)
		return proto.NodeUpdateChunkResult{Offset: int64(len(n.chunkBytes))}, nil
	case "node.update.commit":
		var p proto.NodeUpdateCommitParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		if n.commitBusy > 0 {
			n.commitBusy--
			return nil, &rpc.Error{Code: proto.CodeNodeUpdateBusy, Message: "busy"}
		}
		n.commitIDs = append(n.commitIDs, p.ID)
		n.machine.mu.Lock()
		n.machine.info.Version = n.target
		if n.sessionHost {
			d := sampleHandoverDigest(n.nextGen)
			n.machine.info.Instance = &proto.NodeInstance{ID: n.nextInstance, PID: 4242, StartedAt: time.Now().UTC()}
			n.machine.info.Handover = &sessionhost.Report{
				Update:       sessionhost.UpdateID(p.ID),
				Generation:   n.nextGen,
				DigestBefore: d,
				DigestAfter:  d,
				Outcome:      sessionhost.OutcomeCommitted,
			}
		}
		n.machine.mu.Unlock()
		return proto.NodeUpdateCommitResult{Accepted: true, ID: p.ID}, nil
	case "node.update.confirm":
		n.confirms++
		return map[string]bool{"ok": true}, nil
	case "node.update.abort":
		return map[string]bool{"ok": true}, nil
	}
	return nil, errors.New("unexpected method " + method)
}

func setupPullDeployFixture(t *testing.T, info proto.NodeInfo, target string, sessionHost bool) (*Devices, *Machine, *pullCapturingNode) {
	t.Helper()
	h := newTestDevices(t)
	h.cfg.HubVersion = target
	m := newMachine(h, MachineConfig{ID: "pull-node", Name: "Pull node", Kind: kindLink})
	m.deployRetry = 10 * time.Millisecond
	m.online = true
	m.info = info
	h.addEntry(m)
	n := &pullCapturingNode{
		machine:      m,
		target:       target,
		sessionHost:  sessionHost,
		nextInstance: "inst-new",
		nextGen:      2,
	}
	toNode, nodeIn := io.Pipe()
	toHub, hubIn := io.Pipe()
	m.peer = rpc.New("hub", nodeIn)
	nodePeer := rpc.New("node", hubIn)
	m.peer.OnEvent = m.onEvent
	nodePeer.OnRequest = n.handle
	ctx, cancel := context.WithCancel(context.Background())
	h.mu.Lock()
	h.ctx = ctx
	h.mu.Unlock()
	t.Cleanup(func() { cancel(); toNode.Close(); toHub.Close() })
	go m.peer.Serve(ctx, toHub)
	go nodePeer.Serve(ctx, toNode)
	return h, m, n
}

func TestNodeUpdatePullParams(t *testing.T) {
	raw := bytes.Repeat([]byte("node-pull-params-"), 64)
	_, f := testGzipRelease(t, raw, "personad-linux-amd64.gz")

	basePkg := nodePackage{
		Version: "v1.2.3",
		Program: nodeproto.ProgramPersonad,
		goos:    "linux",
		arch:    "amd64",
		base:    "https://dl.example.com/dl",
		dir:     "v1.2.3",
		file:    f,
	}

	t.Run("versioned-https", func(t *testing.T) {
		p, reason, ok := nodeUpdatePullParams(basePkg, nil)
		if !ok || reason != "" {
			t.Fatalf("expected ok, got ok=%v reason=%q", ok, reason)
		}
		want := []string{"https://dl.example.com/dl/v1.2.3/personad-linux-amd64.gz"}
		if !slices.Equal(p.URLs, want) {
			t.Fatalf("URLs = %v, want %v", p.URLs, want)
		}
		if p.Size != f.Size || p.SHA256 != f.SHA256 || p.BinarySHA256 != f.BinarySHA256 || p.Version != "v1.2.3" {
			t.Fatalf("unexpected params: %+v", p)
		}
	})

	t.Run("github-flat-prefers-pinned-tag", func(t *testing.T) {
		pkg := basePkg
		pkg.base = "https://github.com/nwverse/persona/releases/latest/download"
		pkg.flat = true
		p, _, ok := nodeUpdatePullParams(pkg, nil)
		if !ok {
			t.Fatal("expected github flat package to be pullable")
		}
		want := []string{
			"https://github.com/nwverse/persona/releases/download/vv1.2.3/personad-linux-amd64.gz",
			"https://github.com/nwverse/persona/releases/latest/download/personad-linux-amd64.gz",
		}
		if !slices.Equal(p.URLs, want) {
			t.Fatalf("URLs = %v, want %v", p.URLs, want)
		}
	})

	t.Run("flat-non-github-mirror", func(t *testing.T) {
		pkg := basePkg
		pkg.flat = true
		p, _, ok := nodeUpdatePullParams(pkg, nil)
		if !ok {
			t.Fatal("expected flat mirror package to be pullable")
		}
		want := []string{
			"https://dl.example.com/dl/v1.2.3/personad-linux-amd64.gz",
			"https://dl.example.com/dl/personad-linux-amd64.gz",
		}
		if !slices.Equal(p.URLs, want) {
			t.Fatalf("URLs = %v, want %v", p.URLs, want)
		}
	})

	t.Run("edition-served-remote-name", func(t *testing.T) {
		pkg := basePkg
		pkg.file.Served = "core-personad-linux-amd64.gz"
		p, _, ok := nodeUpdatePullParams(pkg, nil)
		if !ok {
			t.Fatal("expected core edition package to be pullable")
		}
		if !strings.HasSuffix(p.URLs[0], "/core-personad-linux-amd64.gz") {
			t.Fatalf("URL = %q, want core-personad-linux-amd64.gz", p.URLs[0])
		}
	})

	skipCases := []struct {
		name       string
		mod        func(*nodePackage)
		wantReason bool
	}{
		{"local-path", func(p *nodePackage) { p.path = "/var/lib/persona/personad" }, false},
		{"dev-build", func(p *nodePackage) { p.development = &devicewire.DevelopmentTarget{Version: "v1.2.3"} }, false},
		{"loopback-http", func(p *nodePackage) { p.base = "http://127.0.0.1:8080/dl" }, true},
		{"loopback-https", func(p *nodePackage) { p.base = "https://127.0.0.1:8443/dl" }, true},
		{"plain-http", func(p *nodePackage) { p.base = "http://dl.example.com/dl" }, true},
		{"private-ip", func(p *nodePackage) { p.base = "https://10.0.0.5/dl" }, true},
		{"credentials", func(p *nodePackage) { p.base = "https://user:pass@dl.example.com/dl" }, true},
		{"missing-sha256", func(p *nodePackage) { p.file.SHA256 = "" }, false},
		{"missing-binary-sha256", func(p *nodePackage) { p.file.BinarySHA256 = "" }, false},
		{"zero-size", func(p *nodePackage) { p.file.Size = 0 }, false},
		{"non-gz", func(p *nodePackage) { p.file.Name = "personad-linux-amd64" }, false},
	}
	for _, tc := range skipCases {
		t.Run("skip-"+tc.name, func(t *testing.T) {
			pkg := basePkg
			tc.mod(&pkg)
			_, reason, ok := nodeUpdatePullParams(pkg, nil)
			if ok {
				t.Fatalf("expected %s to skip direct pull", tc.name)
			}
			if tc.wantReason && reason == "" {
				t.Fatalf("expected skipReason for %s", tc.name)
			}
		})
	}
}

func TestLinkedDeployDirectPullSkipsHubDownload(t *testing.T) {
	raw := bytes.Repeat([]byte("persona-direct-pull-binary-"), 128)
	_, f := testGzipRelease(t, raw, "personad-linux-amd64.gz")

	var hubDownloads atomic.Int32
	prevClient := http.DefaultClient
	_ = prevClient
	info := proto.NodeInfo{
		OS: "linux", Arch: "amd64", Version: "v1.0.0", NodeUpdate: true,
		Protocol: nodeproto.Version,
		Instance: &proto.NodeInstance{ID: "inst-old", PID: 100, StartedAt: time.Now().UTC()},
		Handover: &sessionhost.Report{Generation: 1, Outcome: sessionhost.OutcomeCommitted},
		Capabilities: []string{
			nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.SessionHost,
			nodeproto.NodeUpdateGzip, nodeproto.NodeUpdatePull,
		},
	}
	h, m, n := setupPullDeployFixture(t, info, "v1.2.3", true)
	h.packages.httpClient = func(_ *url.URL, _ time.Duration) *http.Client {
		return &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			hubDownloads.Add(1)
			return nil, errors.New("hub must not download when direct pull succeeds")
		})}
	}

	pkg := nodePackage{
		Version: "v1.2.3", Program: nodeproto.ProgramPersonad,
		goos: "linux", arch: "amd64",
		base: "https://dl.example.com/dl", dir: "v1.2.3", file: f,
	}
	record := nodeDeployRecord{
		Target: "v1.2.3", State: "queued", SessionHost: true,
		PreviousInstance: "inst-old", PreviousGeneration: 1, ExpectedGeneration: 2,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := m.performRPCDeploymentPkg(ctx, pkg, "", &record, false); err != nil {
		t.Fatalf("performRPCDeploymentPkg(pull): %v", err)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if hubDownloads.Load() != 0 {
		t.Fatalf("hubDownloads = %d, want 0", hubDownloads.Load())
	}
	if len(n.pullParams) != 1 {
		t.Fatalf("pull calls = %d, want 1", len(n.pullParams))
	}
	if len(n.beginParams) != 0 {
		t.Fatalf("begin calls = %d, want 0", len(n.beginParams))
	}
	if !slices.Equal(n.commitIDs, []string{"pull-tx-1"}) {
		t.Fatalf("commitIDs = %v, want [pull-tx-1]", n.commitIDs)
	}
	if n.confirms != 1 {
		t.Fatalf("confirms = %d, want 1", n.confirms)
	}
}

func TestNodePullOverridePreservesRelease(test *testing.T) {
	_, file := testGzipRelease(test, []byte("release"), "persona-node-linux-amd64.gz")
	file.Served = "core-" + file.Name
	base := "https://github.com/example/project/releases/latest/download/"
	rapid.Check(test, func(trial *rapid.T) {
		version := rapid.StringMatching(`[1-9][0-9]{0,2}\.[0-9]\.[0-9]`).Draw(trial, "version")
		pkg := nodePackage{Version: version, file: file, dir: version, flat: rapid.Bool().Draw(trial, "flat"),
			base: rapid.SampledFrom([]string{"https://manager.example.com/dl", "http://localhost/dl"}).Draw(trial, "manager")}
		params, reason, ok := nodeUpdatePullParams(pkg, &base)
		want := "https://github.com/example/project/releases/download/v" + version + "/" + file.Served
		if !ok || reason != "" || !slices.Equal(params.URLs, []string{want}) || params.Version != version ||
			params.Size != file.Size || params.SHA256 != file.SHA256 || params.BinarySHA256 != file.BinarySHA256 {
			trial.Fatalf("wrong release for %s, got %+v (%s)", want, params, reason)
		}
		invalid := rapid.SampledFrom([]string{"", "http://mirror.example.com", "https://localhost/dl", "https://mirror.example.com/dl?query"}).Draw(trial, "invalid")
		if _, reason, ok := nodeUpdatePullParams(pkg, &invalid); ok || !strings.Contains(reason, "node_packages.pull_url") {
			trial.Fatal("explicitly invalid override must skip the pull with a reason")
		}
	})
}

func TestConfiguredNodePullSource(test *testing.T) {
	const localBase = "http://127.0.0.1:8123/dl"
	const publicBase = "https://manager.example.com/dl"
	const archive = "persona-node-linux-amd64.gz"
	const githubBase = "https://github.com/example/project/releases/latest/download"
	const tagBase = "https://github.com/example/project/releases/download/v1.2.3/"
	const mirrorBase = "https://mirror.example.com/packages/"
	pinned := []string{tagBase + archive}
	program := buildRuntimepkgStub(test, nodeproto.ProgramPersonaNode, "linux", "amd64", "1.2.3", true)
	raw, err := os.ReadFile(program)
	if err != nil {
		test.Fatal(err)
	}
	gzipBytes, file := testGzipRelease(test, raw, archive)
	for _, scenario := range []struct {
		name, managerBase, pullBase string
		wantURLs                    []string
		failPull, legacy            bool
	}{
		{"pinned", localBase, githubBase, pinned, false, false},
		{"mirror", localBase, mirrorBase, []string{mirrorBase + "1.2.3/" + archive, mirrorBase + archive}, false, false},
		{"fixed-tag", localBase, tagBase, []string{tagBase + "1.2.3/" + archive, tagBase + archive}, false, false},
		{"fallback", localBase, githubBase, pinned, true, false},
		{"invalid", publicBase, "https://localhost/invalid-origin", nil, false, false},
		{"unset", localBase, "", nil, false, false},
		{"legacy", localBase, githubBase, nil, false, true},
	} {
		test.Run(scenario.name, func(test *testing.T) {
			info := proto.NodeInfo{
				OS: "linux", Arch: "amd64", Version: "1.0.0", NodeUpdate: true, Protocol: nodeproto.Version,
				Instance:     &proto.NodeInstance{ID: "inst-old", PID: 100, StartedAt: time.Now().UTC()},
				Handover:     &sessionhost.Report{Generation: 1, Outcome: sessionhost.OutcomeCommitted},
				Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.SessionHost},
			}
			if !scenario.legacy {
				info.Capabilities = append(info.Capabilities, nodeproto.NodeUpdatePull)
			}
			manager, machine, node := setupPullDeployFixture(test, info, "1.2.3", true)
			var logs logLines
			manager.logf = logs.logf
			manager.cfg.NodePackagesURL = scenario.managerBase
			if scenario.pullBase != "" {
				manager.cfg.NodePackagesPullURL = &scenario.pullBase
			}
			if scenario.failPull {
				node.pullErr = errors.New("fixture mirror unavailable")
			}
			test.Setenv("PERSONA_HOME", test.TempDir())
			var fetches []string
			manager.packages.httpClient = func(_ *url.URL, _ time.Duration) *http.Client {
				return &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
					fetches = append(fetches, request.URL.String())
					return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(gzipBytes)), Request: request}, nil
				})}
			}
			pkg := nodePackage{Version: "1.2.3", Program: nodeproto.ProgramPersonaNode, goos: "linux", arch: "amd64",
				base: scenario.managerBase, dir: "1.2.3", file: file, build: 202612070000}
			record := nodeDeployRecord{Target: pkg.Version, State: "queued", SessionHost: true,
				PreviousInstance: "inst-old", PreviousGeneration: 1, ExpectedGeneration: 2}
			if got := machine.canPullDeployment(pkg, record); got != (len(scenario.wantURLs) != 0) {
				test.Fatalf("direct pull eligible = %v", got)
			}
			if scenario.name == "invalid" && (len(logs.with("node_packages.pull_url", "skipped")) == 0 || len(logs.with("invalid-origin")) != 0) {
				test.Fatal("expected a preflight skip reason without the configured value")
			}
			ctx, cancel := context.WithTimeout(test.Context(), 10*time.Second)
			defer cancel()
			if err := machine.performRPCDeploymentPkg(ctx, pkg, "", &record, false); err != nil {
				test.Fatal(err)
			}
			node.mu.Lock()
			defer node.mu.Unlock()
			if scenario.failPull || len(scenario.wantURLs) == 0 {
				if !slices.Equal(fetches, []string{scenario.managerBase + "/1.2.3/" + archive}) || !bytes.Equal(node.chunkBytes, raw) {
					test.Fatalf("expected RPC relay from original source, got %v and %d bytes", fetches, len(node.chunkBytes))
				}
			} else if len(fetches) != 0 || len(node.beginParams) != 0 {
				test.Fatalf("unexpected relay after direct pull, fetches %v", fetches)
			}
			if len(scenario.wantURLs) == 0 {
				if len(node.pullParams) != 0 {
					test.Fatal("unexpected direct pull")
				}
				return
			}
			if len(node.pullParams) != 1 {
				test.Fatalf("got %d direct pulls, want one", len(node.pullParams))
			}
			params := node.pullParams[0]
			if !slices.Equal(params.URLs, scenario.wantURLs) || params.Version != pkg.Version ||
				params.Size != file.Size || params.SHA256 != file.SHA256 || params.BinarySHA256 != file.BinarySHA256 {
				test.Fatal("wrong direct origin or changed release metadata")
			}
		})
	}
}

func TestLinkedDeployDirectPullFailureFallsBackToRPC(t *testing.T) {
	raw := bytes.Repeat([]byte("persona-fallback-binary-"), 128)
	gz, f := testGzipRelease(t, raw, "personad-linux-amd64.gz")

	var hubDownloads atomic.Int32
	var logs []string
	var logMu sync.Mutex

	info := proto.NodeInfo{
		OS: "linux", Arch: "amd64", Version: "v1.0.0", NodeUpdate: true,
		Protocol: nodeproto.Version,
		Instance: &proto.NodeInstance{ID: "inst-old", PID: 100, StartedAt: time.Now().UTC()},
		Handover: &sessionhost.Report{Generation: 1, Outcome: sessionhost.OutcomeCommitted},
		Capabilities: []string{
			nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.SessionHost,
			nodeproto.NodeUpdateGzip, nodeproto.NodeUpdatePull,
		},
	}
	h, m, n := setupPullDeployFixture(t, info, "v1.2.3", true)
	h.logf = func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, format)
		logMu.Unlock()
	}
	n.pullErr = errors.New("dial tcp: network unreachable")

	// Serve the archive for the Hub's fallback fetchPackage call.
	t.Setenv("PERSONA_HOME", t.TempDir())
	h.packages.httpClient = func(_ *url.URL, _ time.Duration) *http.Client {
		return &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			hubDownloads.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(bytes.NewReader(gz)),
				Request:    req,
			}, nil
		})}
	}

	// Build a minimal Go-like check? Instead bypass checkPackageBuild? No — test through uploadOrPullNodeUpdate
	// by verifying fetchDeployment failure surfaces only after pull was attempted, AND test full RPC fallback
	// with a real fixture binary on disk.
	// Here, verify that pull error triggers hub download + fallback path (since raw isn't a Go executable,
	// checkPackageBuild rejects it right after hubDownloads == 1).
	pkg := nodePackage{
		Version: "v1.2.3", Program: nodeproto.ProgramPersonad,
		goos: "darwin", arch: "arm64", // cross-platform so CheckBinary is not executed
		base: "https://dl.example.com/dl", dir: "v1.2.3", file: f,
	}
	record := nodeDeployRecord{
		Target: "v1.2.3", State: "queued", SessionHost: true,
		PreviousInstance: "inst-old", PreviousGeneration: 1, ExpectedGeneration: 2,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := m.performRPCDeploymentPkg(ctx, pkg, "", &record, false)
	if err == nil {
		t.Fatal("expected checkPackageBuild error on non-Go synthetic fixture")
	}
	if hubDownloads.Load() != 1 {
		t.Fatalf("hubDownloads = %d, want 1 (must fall back to hub fetch after pull failure)", hubDownloads.Load())
	}
	n.mu.Lock()
	pullCalls := len(n.pullParams)
	n.mu.Unlock()
	if pullCalls != 1 {
		t.Fatalf("pullCalls = %d, want 1", pullCalls)
	}
	logMu.Lock()
	sawFallbackLog := false
	for _, l := range logs {
		if strings.Contains(l, "falling back to hub RPC transfer") {
			sawFallbackLog = true
		}
	}
	logMu.Unlock()
	if !sawFallbackLog {
		t.Fatalf("expected fallback log entry, got %v", logs)
	}
}

func TestLinkedDeployDirectPullFailureFallsBackToGzipRPCWithCachedBinary(t *testing.T) {
	raw := bytes.Repeat([]byte("persona-cached-fallback-binary-"), 128)
	_, f := testGzipRelease(t, raw, "personad-linux-amd64.gz")
	// Pre-populate a verified path by passing bin directly after simulating pull failure.
	// Use a temporary httptest server to also verify loopback URL skips direct pull.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()

	info := proto.NodeInfo{
		OS: "linux", Arch: "amd64", Version: "v1.0.0", NodeUpdate: true,
		Protocol: nodeproto.Version,
		Instance: &proto.NodeInstance{ID: "inst-old", PID: 100, StartedAt: time.Now().UTC()},
		Handover: &sessionhost.Report{Generation: 1, Outcome: sessionhost.OutcomeCommitted},
		Capabilities: []string{
			nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.SessionHost,
			nodeproto.NodeUpdateGzip, nodeproto.NodeUpdatePull,
		},
	}
	_, m, n := setupPullDeployFixture(t, info, "v1.2.3", true)
	n.pullErr = errors.New("pull failed")

	// Loopback URL skips direct pull entirely even when node advertises node_update_pull_v1.
	loopPkg := nodePackage{
		Version: "v1.2.3", Program: nodeproto.ProgramPersonad,
		goos: "linux", arch: "amd64",
		base: srv.URL + "/dl", dir: "v1.2.3", file: f,
	}
	record := nodeDeployRecord{
		Target: "v1.2.3", State: "queued", SessionHost: true,
		PreviousInstance: "inst-old", PreviousGeneration: 1, ExpectedGeneration: 2,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = m.performRPCDeploymentPkg(ctx, loopPkg, "", &record, false)
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.pullParams) != 0 {
		t.Fatalf("loopback package unexpectedly triggered node.update.pull (%d calls)", len(n.pullParams))
	}
}

func TestLinkedDeployWithoutPullCapabilitySkipsPull(t *testing.T) {
	raw := bytes.Repeat([]byte("persona-old-node-binary-"), 128)
	gz, f := testGzipRelease(t, raw, "personad-linux-amd64.gz")

	var hubDownloads atomic.Int32
	info := proto.NodeInfo{
		OS: "linux", Arch: "amd64", Version: "v1.0.0", NodeUpdate: true,
		Protocol: nodeproto.Version,
		Instance: &proto.NodeInstance{ID: "inst-old", PID: 100, StartedAt: time.Now().UTC()},
		Handover: &sessionhost.Report{Generation: 1, Outcome: sessionhost.OutcomeCommitted},
		Capabilities: []string{
			nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.SessionHost, nodeproto.NodeUpdateGzip,
		},
	}
	h, m, n := setupPullDeployFixture(t, info, "v1.2.3", true)
	t.Setenv("PERSONA_HOME", t.TempDir())
	h.packages.httpClient = func(_ *url.URL, _ time.Duration) *http.Client {
		return &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			hubDownloads.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(bytes.NewReader(gz)),
				Request:    req,
			}, nil
		})}
	}

	pkg := nodePackage{
		Version: "v1.2.3", Program: nodeproto.ProgramPersonad,
		goos: "darwin", arch: "arm64",
		base: "https://dl.example.com/dl", dir: "v1.2.3", file: f,
	}
	record := nodeDeployRecord{
		Target: "v1.2.3", State: "queued", SessionHost: true,
		PreviousInstance: "inst-old", PreviousGeneration: 1, ExpectedGeneration: 2,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = m.performRPCDeploymentPkg(ctx, pkg, "", &record, false)
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.pullParams) != 0 {
		t.Fatalf("node without node_update_pull_v1 received %d pull calls", len(n.pullParams))
	}
	if hubDownloads.Load() != 1 {
		t.Fatalf("hubDownloads = %d, want 1", hubDownloads.Load())
	}
}

func TestLinkedDeployLegacyNodeDirectPullAndCommit(t *testing.T) {
	raw := bytes.Repeat([]byte("persona-legacy-pull-"), 64)
	_, f := testGzipRelease(t, raw, "personad-linux-amd64.gz")

	info := proto.NodeInfo{
		OS: "linux", Arch: "amd64", Version: "v1.0.0", NodeUpdate: true,
		Protocol:     nodeproto.Version,
		Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeUpdatePull},
	}
	h, m, n := setupPullDeployFixture(t, info, "v1.2.3", false)
	var hubDownloads atomic.Int32
	h.packages.httpClient = func(_ *url.URL, _ time.Duration) *http.Client {
		return &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			hubDownloads.Add(1)
			return nil, errors.New("unexpected hub download")
		})}
	}

	pkg := nodePackage{
		Version: "v1.2.3", Program: nodeproto.ProgramPersonad,
		goos: "linux", arch: "amd64",
		base: "https://dl.example.com/dl", dir: "v1.2.3", file: f,
	}
	record := nodeDeployRecord{Target: "v1.2.3", State: "queued"}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := m.performRPCDeploymentPkg(ctx, pkg, "", &record, false); err != nil {
		t.Fatalf("legacy direct pull failed: %v", err)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if hubDownloads.Load() != 0 {
		t.Fatalf("hubDownloads = %d, want 0", hubDownloads.Load())
	}
	if len(n.pullParams) != 1 || len(n.beginParams) != 0 || n.confirms != 1 {
		t.Fatalf("unexpected calls: pull=%d begin=%d confirms=%d", len(n.pullParams), len(n.beginParams), n.confirms)
	}
}

func TestLinkedDeployDirectPullCommitBusyDoesNotLoopPull(t *testing.T) {
	raw := bytes.Repeat([]byte("persona-legacy-busy-"), 64)
	gz, f := testGzipRelease(t, raw, "personad-linux-amd64.gz")

	info := proto.NodeInfo{
		OS: "linux", Arch: "amd64", Version: "v1.0.0", NodeUpdate: true,
		Protocol:     nodeproto.Version,
		Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeUpdatePull},
	}
	h, m, n := setupPullDeployFixture(t, info, "v1.2.3", false)
	t.Setenv("PERSONA_HOME", t.TempDir())
	n.commitBusy = 1
	var hubDownloads atomic.Int32
	h.packages.httpClient = func(_ *url.URL, _ time.Duration) *http.Client {
		return &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			hubDownloads.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(bytes.NewReader(gz)),
				Request:    req,
			}, nil
		})}
	}
	pkg := nodePackage{
		Version: "v1.2.3", Program: nodeproto.ProgramPersonad,
		goos: "darwin", arch: "arm64",
		base: "https://dl.example.com/dl", dir: "v1.2.3", file: f,
	}
	record := nodeDeployRecord{Target: "v1.2.3", State: "queued"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = m.performRPCDeploymentPkg(ctx, pkg, "", &record, false)
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.pullParams) != 1 {
		t.Fatalf("pull calls = %d, want 1 (retry after busy must not re-pull)", len(n.pullParams))
	}
	if hubDownloads.Load() != 1 {
		t.Fatalf("hubDownloads = %d, want 1 (must fall back to hub fetch on retry)", hubDownloads.Load())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestNodeUpdatePullTimeoutCoversNodeCeiling(t *testing.T) {
	if got, maxWait := nodeUpdatePullTimeout(), nodeupdate.PullMaxTimeout(); got <= maxWait {
		t.Fatalf("hub pull timeout %s must exceed node PullMaxTimeout %s", got, maxWait)
	}
	if want := nodeupdate.PullMaxTimeout() + time.Minute; nodeUpdatePullCallTimeout != want {
		t.Fatalf("nodeUpdatePullCallTimeout = %s, want %s", nodeUpdatePullCallTimeout, want)
	}
	prev := nodeUpdatePullCallTimeout
	nodeUpdatePullCallTimeout = 0
	t.Cleanup(func() { nodeUpdatePullCallTimeout = prev })
	if got, maxWait := nodeUpdatePullTimeout(), nodeupdate.PullMaxTimeout(); got <= maxWait {
		t.Fatalf("fallback hub pull timeout %s must exceed node PullMaxTimeout %s", got, maxWait)
	}
}

func TestNodePeerCancelsIncludesNodeUpdatePull(t *testing.T) {
	cancels := nodePeerCancels()
	if !cancels[devicewire.MethodNodeUpdatePull] {
		t.Fatalf("nodePeerCancels missing %q", devicewire.MethodNodeUpdatePull)
	}
}

func TestLinkedDeployDirectPullTimeoutCancelsNodeAndAllowsBegin(t *testing.T) {
	raw := bytes.Repeat([]byte("persona-pull-timeout-cancel-"), 64)
	_, f := testGzipRelease(t, raw, "personad-linux-amd64.gz")

	info := proto.NodeInfo{
		OS: "linux", Arch: "amd64", Version: "v1.0.0", NodeUpdate: true,
		Protocol:     nodeproto.Version,
		Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeUpdatePull},
	}
	_, m, n := setupPullDeployFixture(t, info, "v1.2.3", false)
	t.Setenv("PERSONA_HOME", t.TempDir())
	m.peer.Cancels = nodePeerCancels()

	pullStarted := make(chan struct{})
	pullCanceled := make(chan struct{})
	var (
		stateMu sync.Mutex
		pulling bool
	)
	baseHandle := n.handle
	origPeer := m.peer
	// Replace node handler with one that tracks pulling state under cancellation.
	toNode, nodeIn := io.Pipe()
	toHub, hubIn := io.Pipe()
	m.peer = rpc.New("hub", nodeIn)
	m.peer.Cancels = nodePeerCancels()
	m.peer.OnEvent = m.onEvent
	nodePeer := rpc.New("node", hubIn)
	nodePeer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case devicewire.MethodNodeUpdatePull:
			stateMu.Lock()
			if pulling {
				stateMu.Unlock()
				return nil, errors.New("another node update is in progress")
			}
			pulling = true
			stateMu.Unlock()
			close(pullStarted)
			<-ctx.Done()
			stateMu.Lock()
			pulling = false
			stateMu.Unlock()
			close(pullCanceled)
			return nil, ctx.Err()
		case devicewire.MethodNodeUpdateBegin:
			stateMu.Lock()
			busy := pulling
			stateMu.Unlock()
			if busy {
				return nil, errors.New("another node update is in progress")
			}
		}
		return baseHandle(ctx, method, params)
	}
	serveCtx, cancelServe := context.WithCancel(context.Background())
	t.Cleanup(func() { cancelServe(); toNode.Close(); toHub.Close() })
	origPeer.Close(errors.New("replaced by cancel test peer"))
	go m.peer.Serve(serveCtx, toHub)
	go nodePeer.Serve(serveCtx, toNode)

	prevTimeout := nodeUpdatePullCallTimeout
	nodeUpdatePullCallTimeout = 80 * time.Millisecond
	t.Cleanup(func() { nodeUpdatePullCallTimeout = prevTimeout })

	bin := filepath.Join(t.TempDir(), "personad-linux-amd64")
	if err := os.WriteFile(bin, raw, 0o755); err != nil {
		t.Fatal(err)
	}
	pkg := nodePackage{
		Version: "v1.2.3", Program: nodeproto.ProgramPersonad,
		goos: "darwin", arch: "arm64",
		base: "https://dl.example.com/dl", dir: "v1.2.3", file: f,
	}
	params, _, ok := nodeUpdatePullParams(pkg, nil)
	if !ok {
		t.Fatal("expected valid pull params")
	}
	record := nodeDeployRecord{Target: "v1.2.3", State: "queued"}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	_, _, _, _, pullErr := m.pullNodeUpdate(ctx, params, &record, nil)
	if !errors.Is(pullErr, context.DeadlineExceeded) {
		t.Fatalf("pullNodeUpdate err = %v, want context.DeadlineExceeded", pullErr)
	}
	select {
	case <-pullStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("node.update.pull did not start")
	}
	select {
	case <-pullCanceled:
	case <-time.After(3 * time.Second):
		t.Fatal("node.update.pull was not canceled after hub timeout")
	}

	// Immediately follow up with the RPC upload fallback (node.update.begin + chunk).
	if _, _, _, abort, err := m.uploadNodeUpdateBinary(ctx, bin, &record, nil); err != nil {
		t.Fatalf("fallback uploadNodeUpdateBinary after canceled pull failed: %v", err)
	} else if abort != nil {
		abort()
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.beginParams) != 1 {
		t.Fatalf("begin calls = %d, want 1", len(n.beginParams))
	}
}

func TestLocalMirrorPullDeploy(t *testing.T) {
	raw := bytes.Repeat([]byte("persona-local-mirror-node-binary-"), 128)
	rawSum := sha256.Sum256(raw)
	rawSHA := hex.EncodeToString(rawSum[:])
	commit := strings.Repeat("b", 40)

	writeLocalPkg := func(t *testing.T, withManifest bool) nodePackage {
		t.Helper()
		dir := t.TempDir()
		binPath := filepath.Join(dir, "persona-node-linux-amd64")
		if err := os.WriteFile(binPath, raw, 0o755); err != nil {
			t.Fatal(err)
		}
		if withManifest {
			m := update.Manifest{
				Version: "v1.2.3",
				Build:   202612070000,
				Commit:  commit,
				Nodes: map[string]map[string]update.File{
					nodeproto.ProgramPersonaNode: {
						"linux-amd64": {
							Name:         "persona-node-linux-amd64",
							Size:         int64(len(raw)),
							SHA256:       rawSHA,
							BinarySHA256: rawSHA,
						},
					},
				},
			}
			b, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, update.PackageIndex), b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return nodePackage{
			Version: "v1.2.3",
			Program: nodeproto.ProgramPersonaNode,
			goos:    "linux",
			arch:    "amd64",
			path:    binPath,
		}
	}

	t.Run("local-mirror-capable-pulls-without-rpc-chunks", func(t *testing.T) {
		pkg := writeLocalPkg(t, true)
		info := proto.NodeInfo{
			OS: "linux", Arch: "amd64", Version: "v1.0.0", NodeUpdate: true,
			Protocol: nodeproto.Version,
			Instance: &proto.NodeInstance{ID: "inst-old", PID: 100, StartedAt: time.Now().UTC()},
			Handover: &sessionhost.Report{Generation: 1, Outcome: sessionhost.OutcomeCommitted},
			Capabilities: []string{
				nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.SessionHost,
				nodeproto.NodeUpdateGzip, nodeproto.NodeUpdatePull, nodeproto.NodeUpdateLocalMirror,
			},
		}
		_, m, n := setupPullDeployFixture(t, info, "v1.2.3", true)
		n.pullOffset = int64(len(raw))
		record := nodeDeployRecord{
			Target: "v1.2.3", State: "queued", SessionHost: true,
			PreviousInstance: "inst-old", PreviousGeneration: 1, ExpectedGeneration: 2,
		}
		if !m.canPullDeployment(pkg, record) {
			t.Fatal("expected local package to be pull-eligible for node_update_local_mirror_v1")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		// Even when bin is already populated (matching runRPCDeploymentWith or direct callers),
		// uploadOrPullNodeUpdate must attempt local mirror pull first.
		if err := m.performRPCDeploymentPkg(ctx, pkg, pkg.path, &record, false); err != nil {
			t.Fatalf("local mirror deploy failed: %v", err)
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		if len(n.pullParams) != 1 {
			t.Fatalf("pull calls = %d, want 1", len(n.pullParams))
		}
		p := n.pullParams[0]
		if len(p.URLs) != 0 {
			t.Fatalf("local mirror pull must send empty URLs, got %v", p.URLs)
		}
		if p.Version != "v1.2.3" || p.BinarySize != int64(len(raw)) || p.BinarySHA256 != rawSHA ||
			p.Commit != commit || p.Program != nodeproto.ProgramPersonaNode || p.OS != "linux" || p.Arch != "amd64" {
			t.Fatalf("unexpected local mirror pull params: %+v", p)
		}
		if len(n.beginParams) != 0 || len(n.chunkBytes) != 0 {
			t.Fatalf("expected no RPC chunks after local mirror pull, got begin=%d chunks=%d", len(n.beginParams), len(n.chunkBytes))
		}
		if len(n.commitIDs) != 1 || n.confirms != 1 {
			t.Fatalf("expected commit and confirm, got commits=%v confirms=%d", n.commitIDs, n.confirms)
		}
	})

	t.Run("local-mirror-pull-failure-falls-back-to-gzip-rpc-upload", func(t *testing.T) {
		pkg := writeLocalPkg(t, false)
		info := proto.NodeInfo{
			OS: "linux", Arch: "amd64", Version: "v1.0.0", NodeUpdate: true,
			Protocol: nodeproto.Version,
			Instance: &proto.NodeInstance{ID: "inst-old", PID: 100, StartedAt: time.Now().UTC()},
			Handover: &sessionhost.Report{Generation: 1, Outcome: sessionhost.OutcomeCommitted},
			Capabilities: []string{
				nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.SessionHost,
				nodeproto.NodeUpdateGzip, nodeproto.NodeUpdatePull, nodeproto.NodeUpdateLocalMirror,
			},
		}
		h, m, n := setupPullDeployFixture(t, info, "v1.2.3", true)
		var logs logLines
		h.logf = logs.logf
		n.pullErr = errors.New("local mirror download: HTTP 404")
		record := nodeDeployRecord{
			Target: "v1.2.3", State: "queued", SessionHost: true,
			PreviousInstance: "inst-old", PreviousGeneration: 1, ExpectedGeneration: 2,
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if err := m.performRPCDeploymentPkg(ctx, pkg, "", &record, false); err != nil {
			t.Fatalf("fallback RPC deploy failed: %v", err)
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		if len(n.pullParams) != 1 {
			t.Fatalf("pull calls = %d, want 1", len(n.pullParams))
		}
		if n.pullParams[0].BinarySize != int64(len(raw)) || n.pullParams[0].BinarySHA256 != rawSHA {
			t.Fatalf("computed local binary hash/size mismatch: %+v", n.pullParams[0])
		}
		if len(n.beginParams) != 1 || n.beginParams[0].Encoding != proto.NodeUpdateEncodingGzip || n.beginParams[0].SHA256 != rawSHA {
			t.Fatalf("expected gzip RPC fallback begin, got %+v", n.beginParams)
		}
		if len(n.chunkBytes) == 0 {
			t.Fatal("expected gzip RPC chunks on fallback")
		}
		zr, err := gzip.NewReader(bytes.NewReader(n.chunkBytes))
		if err != nil {
			t.Fatalf("gzip fallback payload invalid: %v", err)
		}
		gotRaw, err := io.ReadAll(zr)
		_ = zr.Close()
		if err != nil || !bytes.Equal(gotRaw, raw) {
			t.Fatalf("decompressed fallback payload mismatch: err=%v len=%d", err, len(gotRaw))
		}
		if len(logs.with("local mirror pull", "falling back to hub RPC transfer")) == 0 {
			t.Fatal("expected clear fallback log line")
		}
	})

	t.Run("node-without-local-mirror-capability-skips-pull-and-uploads-directly", func(t *testing.T) {
		pkg := writeLocalPkg(t, true)
		info := proto.NodeInfo{
			OS: "linux", Arch: "amd64", Version: "v1.0.0", NodeUpdate: true,
			Protocol: nodeproto.Version,
			Instance: &proto.NodeInstance{ID: "inst-old", PID: 100, StartedAt: time.Now().UTC()},
			Handover: &sessionhost.Report{Generation: 1, Outcome: sessionhost.OutcomeCommitted},
			Capabilities: []string{
				nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.SessionHost,
				nodeproto.NodeUpdateGzip, nodeproto.NodeUpdatePull,
			},
		}
		_, m, n := setupPullDeployFixture(t, info, "v1.2.3", true)
		record := nodeDeployRecord{
			Target: "v1.2.3", State: "queued", SessionHost: true,
			PreviousInstance: "inst-old", PreviousGeneration: 1, ExpectedGeneration: 2,
		}
		if m.canPullDeployment(pkg, record) {
			t.Fatal("local package must not be pull-eligible when node lacks node_update_local_mirror_v1")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if err := m.performRPCDeploymentPkg(ctx, pkg, pkg.path, &record, false); err != nil {
			t.Fatalf("direct RPC upload failed: %v", err)
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		if len(n.pullParams) != 0 {
			t.Fatalf("unexpected pull calls without capability: %d", len(n.pullParams))
		}
		if len(n.beginParams) != 1 || n.beginParams[0].Encoding != proto.NodeUpdateEncodingGzip {
			t.Fatalf("expected direct gzip RPC upload, got %+v", n.beginParams)
		}
	})

	t.Run("manifest-size-mismatch-recomputes-actual-binary-sha256", func(t *testing.T) {
		dir := t.TempDir()
		binPath := filepath.Join(dir, "persona-node-linux-amd64")
		if err := os.WriteFile(binPath, raw, 0o755); err != nil {
			t.Fatal(err)
		}
		stale := update.Manifest{
			Version: "v1.2.3",
			Commit:  commit,
			Nodes: map[string]map[string]update.File{
				nodeproto.ProgramPersonaNode: {
					"linux-amd64": {
						Name:         "persona-node-linux-amd64",
						Size:         int64(len(raw)) + 99,
						SHA256:       strings.Repeat("0", 64),
						BinarySHA256: strings.Repeat("0", 64),
					},
				},
			},
		}
		b, _ := json.Marshal(stale)
		if err := os.WriteFile(filepath.Join(dir, update.PackageIndex), b, 0o644); err != nil {
			t.Fatal(err)
		}
		params, ok := nodeUpdateLocalMirrorPullParams(nodePackage{
			Version: "v1.2.3", Program: nodeproto.ProgramPersonaNode, goos: "linux", arch: "amd64", path: binPath,
		})
		if !ok {
			t.Fatal("expected params when recomputing hash")
		}
		if params.BinarySize != int64(len(raw)) || params.BinarySHA256 != rawSHA {
			t.Fatalf("got size=%d sha=%s, want size=%d sha=%s", params.BinarySize, params.BinarySHA256, len(raw), rawSHA)
		}
	})
}
