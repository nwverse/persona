package agentbrowser

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/permissionmodel"
	"github.com/nwverse/persona/server/internal/proto"
)

type syncBackend struct {
	mu       sync.Mutex
	name     string
	guarded  bool
	machines []wire.BrowserMachine
	runs     []runRecord
	out      wire.BrowserRunResult
	err      error
}

func (b *syncBackend) Name() string  { return b.name }
func (b *syncBackend) Guarded() bool { return b.guarded }
func (b *syncBackend) Machines(context.Context) ([]wire.BrowserMachine, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]wire.BrowserMachine(nil), b.machines...), b.err
}
func (b *syncBackend) Run(_ context.Context, extID, machineID, slot, script string, timeoutMS int, policy extwire.BrowserSitePolicy) (wire.BrowserRunResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.runs = append(b.runs, runRecord{extID: extID, machineID: machineID, slot: slot, script: script, timeoutMS: timeoutMS, policy: policy})
	return b.out, b.err
}
func (b *syncBackend) runSnapshot() []runRecord {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]runRecord(nil), b.runs...)
}
func (b *syncBackend) closeCount() int {
	n := 0
	for _, r := range b.runSnapshot() {
		if r.script == CloseTaskSpaceScript {
			n++
		}
	}
	return n
}

func runTestBridge(backends ...Backend) (Bridge, *[]string) {
	var mu sync.Mutex
	var logs []string
	return NewBridge(
		func() []Backend { return backends },
		func(id string) bool { return id == "mac" || id == "linux-cdp" },
		func(format string, args ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			mu.Unlock()
		},
	), &logs
}

func runRequest(action string) Request {
	return NewRequest(action, "caller-mac", "agent-session-1", "runtime-1",
		permissionmodel.DeveloperVelocityPreset(),
		permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect, Provenance: permissionmodel.ProvenanceOwner}).
		WithTargetMachine("mac").WithSlot("main").WithAllowedSites([]string{"https://example.com"})
}

func TestAgentBrowserRunClassificationAndPolicyGate(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		script      string
		policy      permissionmodel.Policy
		wantClass   string
		wantAllowed bool
		wantTimeout int
	}{
		{"read-only developer velocity allowed", `const title = await page.title(); return title;`, permissionmodel.DeveloperVelocityPreset(), runClassReadOnly, true, DefaultRunTimeoutMS},
		{"read-only snapshot allowed", `return await page.snapshot({ scope: "full_page" });`, permissionmodel.DeveloperVelocityPreset(), runClassReadOnly, true, DefaultRunTimeoutMS},
		{"mutating developer velocity confirm fail-closed", `await page.click("@1"); return "ok";`, permissionmodel.DeveloperVelocityPreset(), runClassMutating, false, DefaultRunTimeoutMS},
		{"mutating strict control confirm fail-closed", `await page.goto("https://example.com"); return "ok";`, permissionmodel.StrictControlPreset(), runClassMutating, false, DefaultRunTimeoutMS},
		{"mutating full custody allowed", `await page.click("@1"); return "ok";`, permissionmodel.FullCustodyPreset(), runClassMutating, true, DefaultRunTimeoutMS},
		{"mutating timeout 120000 allowed", `await page.goto("https://example.com"); return 1;`, permissionmodel.FullCustodyPreset(), runClassMutating, true, MaxRunTimeoutMS},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			backend := &syncBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego", Online: true, Ready: true}}, out: wire.BrowserRunResult{Backend: "ego", Output: `{"value":"ok"}`}}
			bridge, logs := runTestBridge(backend)
			req := runRequest(permissionmodel.AgentBrowserActionRun).WithScript(tc.script)
			req.policy = tc.policy
			if tc.wantTimeout == MaxRunTimeoutMS {
				req = req.WithTimeoutMS(MaxRunTimeoutMS)
			}
			res := Serve(context.Background(), req, bridge)
			if res.IsError == tc.wantAllowed {
				t.Fatalf("Serve IsError=%v wantAllowed=%v result=%+v", res.IsError, tc.wantAllowed, res)
			}
			runs := backend.runSnapshot()
			if tc.wantAllowed {
				if len(runs) != 1 {
					t.Fatalf("runs = %d", len(runs))
				}
				run := runs[0]
				if run.extID != AgentRunPrefix+"agent-session-1" || run.machineID != "mac" || run.slot != "main" || run.script != tc.script || run.timeoutMS != tc.wantTimeout {
					t.Fatalf("run record = %+v", run)
				}
				if run.policy.Legacy || len(run.policy.Sites) != 1 || run.policy.Sites[0] != "https://example.com" ||
					run.policy.ReadOnly != (tc.wantClass == runClassReadOnly) {
					t.Fatalf("run policy = %+v", run.policy)
				}
				if got := AgentSessionName("agent-session-1", "main"); !strings.HasPrefix(got, "agent-") || !agentTaskSpaceRe.MatchString(got) {
					t.Fatalf("task space = %q", got)
				}
			} else if len(runs) != 0 {
				t.Fatalf("denied run reached backend: %+v", runs)
			}
			if len(*logs) == 0 {
				t.Fatal("missing audit log")
			}
			audit := (*logs)[len(*logs)-1]
			if !strings.Contains(audit, `"action":"agent.browser.run"`) || !strings.Contains(audit, `"run_class":"`+string(tc.wantClass)+`"`) {
				t.Fatalf("audit = %s", audit)
			}
			if strings.Contains(audit, "page.title") || strings.Contains(audit, "page.click") || strings.Contains(audit, `"value"`) || strings.Contains(audit, "example.com") {
				t.Fatalf("audit leaked script or page content: %s", audit)
			}
		})
	}
}

func TestAgentBrowserRunRejectsForbiddenScriptsAndBoundaries(t *testing.T) {
	t.Parallel()
	allowed := []string{"https://example.com"}
	policy := extwire.BrowserSitePolicy{Sites: allowed}
	rejectCases := []struct {
		name   string
		script string
	}{
		{"empty", "   "},
		{"null byte", "return 1;\x00"},
		{"oversize", strings.Repeat("a", MaxScriptBytes+1)},
		{"raw cdp page", `return await page.cdp("Target.getTargets", {});`},
		{"raw cdp task", `return await task.cdp("Browser.getVersion", {});`},
		{"raw cdp bracket", `return await page["cdp"]("Runtime.evaluate");`},
		{"cdp domain literal", `return "Network.getAllCookies";`},
		{"document cookie", `return document.cookie;`},
		{"browser cookies call", `return browser.cookies.list();`},
		{"cookie store", `return cookieStore.getAll();`},
		{"op secret fill", `await page.fill("@1", { secret: "op://vault/item" });`},
		{"secret fill token", `return secret_fill("@1");`},
		{"task space escape", `await taskSpace("other");`},
		{"take over task space", `await takeOverTaskSpace("other");`},
		{"claim task space", `await claimTaskSpace("other");`},
		{"http scheme", `await page.goto("http://example.com");`},
		{"file scheme", `await page.goto("file:///etc/passwd");`},
		{"javascript scheme", `await page.goto("javascript:alert(1)");`},
		{"data scheme", `await page.goto("data:text/html,hi");`},
		{"about srcdoc", `await page.goto("about:srcdoc");`},
		{"https outside allowlist", `await page.goto("https://evil.example/");`},
		{"https userinfo", `await page.goto("https://user:pass@example.com/");`},
		{"prototype escape", `return ({})["__proto__"];`},
	}
	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := classifyRunScript(tc.script, policy); err == nil {
				t.Fatalf("script %q accepted", tc.script)
			}
			backend := &syncBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego"}}}
			bridge, _ := runTestBridge(backend)
			req := runRequest(permissionmodel.AgentBrowserActionRun).WithScript(tc.script)
			req.policy = permissionmodel.FullCustodyPreset()
			if res := Serve(context.Background(), req, bridge); !res.IsError || len(backend.runSnapshot()) != 0 {
				t.Fatalf("script %q reached backend: %+v", tc.script, res)
			}
		})
	}
	// about:blank and allowlisted HTTPS origins pass classification.
	if class, err := classifyRunScript(`await page.goto("about:blank"); return 1;`, policy); err != nil || class.class != runClassMutating {
		t.Fatalf("about:blank = %+v, %v", class, err)
	}
	if class, err := classifyRunScript(`await page.goto("https://example.com/path?q=1"); return 1;`, policy); err != nil || class.class != runClassMutating {
		t.Fatalf("allowlisted https = %+v, %v", class, err)
	}
	if class, err := classifyRunScript(`return { title: await page.title(), url: await page.url() };`, policy); err != nil || class.class != runClassReadOnly {
		t.Fatalf("read-only = %+v, %v", class, err)
	}
	// Compound classifications.
	if class, _ := classifyRunScript(`await page.click("@1"); await page.fill("@2", "password");`, policy); !class.credentials {
		t.Fatalf("password script not credentials: %+v", class)
	}
	if class, _ := classifyRunScript(`await page.click("@1"); return "checkout";`, policy); !class.moneySpending {
		t.Fatalf("checkout script not money: %+v", class)
	}
	if class, _ := classifyRunScript(`await page.click("@1"); return "lab result";`, policy); !class.healthPrivacy {
		t.Fatalf("health script not health: %+v", class)
	}
	for _, bad := range []extwire.BrowserSitePolicy{
		{Legacy: true, Sites: allowed},
		{Sites: nil},
		{Sites: []string{"http://example.com"}},
		{Sites: []string{"https://example.com/"}},
	} {
		if _, err := classifyRunScript(`return 1;`, bad); err == nil {
			t.Fatalf("bad site policy accepted: %+v", bad)
		}
	}
}

func TestAgentBrowserRunTimeoutBinding(t *testing.T) {
	t.Parallel()
	backend := &syncBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego"}}, out: wire.BrowserRunResult{Output: `{"value":1}`}}
	bridge, _ := runTestBridge(backend)
	for _, tc := range []struct {
		timeout int
		ok      bool
		want    int
	}{
		{-1, false, 0}, {0, true, DefaultRunTimeoutMS}, {1, true, 1}, {MaxRunTimeoutMS, true, MaxRunTimeoutMS}, {MaxRunTimeoutMS + 1, false, 0},
	} {
		backend.runs = nil
		req := runRequest(permissionmodel.AgentBrowserActionRun).WithScript(`return 1;`).WithTimeoutMS(tc.timeout)
		res := Serve(context.Background(), req, bridge)
		if res.IsError == tc.ok {
			t.Fatalf("timeout %d IsError=%v", tc.timeout, res.IsError)
		}
		if tc.ok {
			runs := backend.runSnapshot()
			if len(runs) != 1 || runs[0].timeoutMS != tc.want {
				t.Fatalf("timeout %d runs = %+v, want %d", tc.timeout, runs, tc.want)
			}
		} else if len(backend.runSnapshot()) != 0 {
			t.Fatalf("invalid timeout reached backend")
		}
	}
}

func TestAgentBrowserRunCredentialIsolateFailClosed(t *testing.T) {
	t.Parallel()
	backend := &syncBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego"}}, out: wire.BrowserRunResult{Output: `{"value":1}`}}
	bridge, _ := runTestBridge(backend)
	req := runRequest(permissionmodel.AgentBrowserActionRun).WithScript(`await page.fill("@1", "password");`)
	res := Serve(context.Background(), req, bridge)
	if !res.IsError || len(backend.runSnapshot()) != 0 {
		t.Fatalf("credential mutating run = %+v runs=%d", res, len(backend.runSnapshot()))
	}
	text := res.Content[0].Text
	if !strings.Contains(text, string(permissionmodel.ReasonIsolateCredentialOwnerIsolated)) {
		t.Fatalf("credential isolate message = %q", text)
	}
	if !strings.Contains(text, "isolation") {
		t.Fatalf("confirm/isolate fail-closed wording missing: %q", text)
	}
}

func TestAgentBrowserDeniedEvaluationClosesActiveTaskSpaces(t *testing.T) {
	t.Parallel()
	backend := &syncBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego"}}, out: wire.BrowserRunResult{Output: `{"snapshot":"ok"}`}}
	bridge, _ := runTestBridge(backend)
	if res := Serve(context.Background(), allowRequest(permissionmodel.AgentBrowserActionLook), bridge); res.IsError {
		t.Fatalf("look failed: %+v", res)
	}
	if bridge.tracker.Len() != 1 {
		t.Fatalf("tracker len = %d", bridge.tracker.Len())
	}
	req := runRequest(permissionmodel.AgentBrowserActionRun).WithScript(`await page.click("@1");`)
	req.policy = permissionmodel.DeveloperVelocityPreset()
	if res := Serve(context.Background(), req, bridge); !res.IsError {
		t.Fatalf("mutating run under developer velocity accepted: %+v", res)
	}
	if bridge.tracker.Len() != 0 {
		t.Fatalf("denied run did not close active task spaces: %+v", bridge.tracker.Active())
	}
	if got := backend.closeCount(); got != 1 {
		t.Fatalf("cleanup runs = %d, want 1", got)
	}
	last := backend.runSnapshot()[len(backend.runSnapshot())-1]
	if last.script != CloseTaskSpaceScript || last.extID != AgentRunPrefix+"agent-session-1" || last.machineID != "mac" {
		t.Fatalf("cleanup run = %+v", last)
	}
}

func TestAgentBrowserRevocationFiltersAndRestoresOnFailure(t *testing.T) {
	t.Parallel()
	backend := &syncBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{
		{MachineID: "mac", Name: "Mac", Backend: "ego"},
		{MachineID: "linux-cdp", Name: "Linux", Backend: "ego"},
	}, out: wire.BrowserRunResult{Output: `{"snapshot":"ok"}`}}
	bridge, logs := runTestBridge(backend)
	policy := extwire.BrowserSitePolicy{Sites: []string{"https://example.com"}}
	bridge.tracker.track(trackedSpace{MachineID: "mac", SessionID: "s1", Slot: "main", ExtID: AgentRunPrefix + "s1", TaskSpace: AgentSessionName("s1", "main"), Backend: "ego", Policy: policy}, bridge.tracker.Epoch())
	bridge.tracker.track(trackedSpace{MachineID: "mac", SessionID: "s1", Slot: "work", ExtID: AgentRunPrefix + "s1", TaskSpace: AgentSessionName("s1", "work"), Backend: "ego", Policy: policy}, bridge.tracker.Epoch())
	bridge.tracker.track(trackedSpace{MachineID: "linux-cdp", SessionID: "s2", Slot: "main", ExtID: AgentRunPrefix + "s2", TaskSpace: AgentSessionName("s2", "main"), Backend: "ego", Policy: policy}, bridge.tracker.Epoch())
	// Session filter closes only s1 spaces.
	if res := ServeRevocation(context.Background(), Revocation{reason: RevokeReasonSessionClosed, sessionID: "s1"}, bridge); res.IsError {
		t.Fatalf("session revoke = %+v", res)
	}
	if backend.closeCount() != 2 || bridge.tracker.Len() != 1 {
		t.Fatalf("after session revoke closes=%d tracked=%d", backend.closeCount(), bridge.tracker.Len())
	}
	// Machine filter closes the remaining linux-cdp space.
	if res := ServeRevocation(context.Background(), Revocation{reason: RevokeReasonMachineDisabled, machineID: "linux-cdp"}, bridge); res.IsError {
		t.Fatalf("machine revoke = %+v", res)
	}
	if backend.closeCount() != 3 || bridge.tracker.Len() != 0 {
		t.Fatalf("after machine revoke closes=%d tracked=%d", backend.closeCount(), bridge.tracker.Len())
	}
	// Invalid revocations fail closed without touching spaces.
	bridge.tracker.track(trackedSpace{MachineID: "mac", SessionID: "s3", Slot: "main", ExtID: AgentRunPrefix + "s3", TaskSpace: AgentSessionName("s3", "main"), Backend: "ego", Policy: policy}, bridge.tracker.Epoch())
	for _, rev := range []Revocation{
		{reason: "bogus"},
		{reason: RevokeReasonKillSwitch},
		{reason: RevokeReasonKillSwitch, sessionID: "../bad"},
		{reason: RevokeReasonKillSwitch, taskSpaces: []string{"persona-x"}},
	} {
		if res := ServeRevocation(context.Background(), rev, bridge); !res.IsError {
			t.Fatalf("invalid revocation accepted: %+v", rev)
		}
	}
	if bridge.tracker.Len() != 1 {
		t.Fatal("invalid revocation claimed spaces")
	}
	// Failed cleanup restores the tracked space for a later retry.
	backend.err = errors.New("node unavailable")
	res := ServeRevocation(context.Background(), Revocation{reason: RevokeReasonKillSwitch, machineID: "mac"}, bridge)
	if !res.IsError || bridge.tracker.Len() != 1 {
		t.Fatalf("failed cleanup result=%+v tracked=%d", res, bridge.tracker.Len())
	}
	backend.err = nil
	if res := ServeRevocation(context.Background(), Revocation{reason: RevokeReasonKillSwitch, machineID: "mac"}, bridge); res.IsError || bridge.tracker.Len() != 0 {
		t.Fatalf("retry cleanup result=%+v tracked=%d", res, bridge.tracker.Len())
	}
	audit := (*logs)[len(*logs)-1]
	if !strings.Contains(audit, `"action":"agent.browser.revoke"`) || strings.Contains(audit, CloseTaskSpaceScript) || strings.Contains(audit, "task.finish") {
		t.Fatalf("revocation audit = %s", audit)
	}
}

func TestAgentBrowserActiveTrackerConcurrent(t *testing.T) {
	backend := &syncBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego"}}, out: wire.BrowserRunResult{Output: `{"snapshot":"ok"}`}}
	bridge, _ := runTestBridge(backend)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				slot := fmt.Sprintf("s%d", i%4)
				req := allowRequest(permissionmodel.AgentBrowserActionLook)
				req.sessionID = fmt.Sprintf("session-%d", i%3)
				req.slot = slot
				_ = Serve(context.Background(), req, bridge)
				if j%3 == 0 {
					_ = ServeRevocation(context.Background(), Revocation{reason: RevokeReasonPolicyDowngrade, sessionID: req.sessionID}, bridge)
				}
				if j%7 == 0 {
					_ = ServeRevocation(context.Background(), Revocation{reason: RevokeReasonKillSwitch, machineID: "mac"}, bridge)
				}
				_ = bridge.tracker.Active()
				_ = bridge.tracker.Len()
			}
		}(i)
	}
	wg.Wait()
	if res := ServeRevocation(context.Background(), Revocation{reason: RevokeReasonKillSwitch, machineID: "mac"}, bridge); res.IsError || bridge.tracker.Len() != 0 {
		t.Fatalf("final cleanup = %+v tracked=%d", res, bridge.tracker.Len())
	}
}

type fakeDownloadNode struct {
	mu            sync.Mutex
	filename      string
	session       string
	taskSpace     string
	data          []byte
	sha           string
	destPath      string
	infoPath      string
	infoName      string
	infoSize      int64
	infoSHA       string
	chunkSize     int
	mutateChunk   func(data []byte)
	badChunkEOF   bool
	beginSHAOK    bool
	beginDestOK   bool
	beginNoID     bool
	chunkErr      error
	uploadErr     error
	endErr        error
	uploadedPath  string
	uploadedSize  int64
	uploadedSHA   string
	uploadedName  string
	tamperUpload  bool
	beginParams   map[string]any
	infoParams    map[string]any
	chunkParams   []map[string]any
	aborted       bool
	uploadedData  bytes.Buffer
	ended         bool
	chunkOffsets  []int64
	callerOnline  bool
	machineOnline bool
	resolveCalls  []string
}

func (n *fakeDownloadNode) callbacks() (func(string) (string, bool, bool), func(context.Context, string, string, any, any) error, func(context.Context, string, string, any, any) error) {
	return func(name string) (string, bool, bool) {
			n.mu.Lock()
			defer n.mu.Unlock()
			n.resolveCalls = append(n.resolveCalls, name)
			switch name {
			case "mac":
				return "mac", n.machineOnline, true
			case "caller-mac", "caller":
				return name, n.callerOnline, true
			}
			return "", false, false
		}, func(_ context.Context, machineID, method string, params any, out any) error {
			n.mu.Lock()
			defer n.mu.Unlock()
			if machineID != "mac" {
				return errors.New("wrong machine")
			}
			switch method {
			case "browser.download_info":
				m := params.(map[string]any)
				n.infoParams = m
				info := proto.BrowserDownloadInfo{Name: n.infoName, Path: n.infoPath, Size: n.infoSize, SHA256: n.infoSHA}
				if n.infoName == "" {
					info.Name = n.filename
				}
				if n.infoSize == 0 && n.infoSHA == "" {
					info.Size = int64(len(n.data))
					info.SHA256 = n.sha
				}
				if n.infoPath == "" {
					info.Path = "/home/u/.persona/browser-downloads/" + n.taskSpace + "/" + n.filename
				}
				*(out.(*proto.BrowserDownloadInfo)) = info
				return nil
			case "browser.download_chunk":
				m := params.(map[string]any)
				cp := map[string]any{}
				for k, v := range m {
					cp[k] = v
				}
				n.chunkParams = append(n.chunkParams, cp)
				if n.chunkErr != nil {
					return n.chunkErr
				}
				offset := m["offset"].(int64)
				length := m["length"].(int64)
				if offset < 0 || offset > int64(len(n.data)) || length < 0 || offset+length > int64(len(n.data)) {
					return errors.New("bad range")
				}
				chunkData := append([]byte(nil), n.data[offset:offset+length]...)
				if n.mutateChunk != nil {
					n.mutateChunk(chunkData)
				}
				chunk := proto.BrowserDownloadChunk{Name: n.filename, Offset: offset, Size: int64(len(n.data)), Data: chunkData, EOF: offset+length == int64(len(n.data))}
				if n.badChunkEOF {
					chunk.EOF = !chunk.EOF
				}
				*(out.(*proto.BrowserDownloadChunk)) = chunk
				return nil
			default:
				return errors.New("unexpected builtin method " + method)
			}
		}, func(_ context.Context, machineID, method string, params any, out any) error {
			n.mu.Lock()
			defer n.mu.Unlock()
			switch method {
			case "file.upload.begin":
				m := params.(map[string]any)
				cp := map[string]any{}
				for k, v := range m {
					cp[k] = v
				}
				n.beginParams = cp
				if n.uploadErr != nil {
					return n.uploadErr
				}
				begin := map[string]any{"upload_id": "up-1", "chunk_bytes": n.chunkSize, "sha256": n.beginSHAOK, "dest": proto.UploadDestPath}
				if n.beginNoID {
					begin["upload_id"] = ""
				}
				if !n.beginDestOK {
					begin["dest"] = ""
				}
				raw, _ := json.Marshal(begin)
				return json.Unmarshal(raw, out)
			case "file.upload.chunk":
				m := params.(map[string]any)
				n.uploadedData.Write(m["data"].([]byte))
				n.chunkOffsets = append(n.chunkOffsets, m["offset"].(int64))
				return nil
			case "file.upload.end":
				n.ended = true
				if n.endErr != nil {
					return n.endErr
				}
				up := proto.UploadedFile{Path: n.destPath, Name: n.filename, Size: int64(len(n.data)), SHA256: n.sha}
				if n.uploadedPath != "" {
					up.Path = n.uploadedPath
				}
				if n.uploadedSize != 0 {
					up.Size = n.uploadedSize
				}
				if n.uploadedSHA != "" {
					up.SHA256 = n.uploadedSHA
				}
				if n.uploadedName != "" {
					up.Name = n.uploadedName
				}
				if n.tamperUpload {
					up.SHA256 = strings.Repeat("0", 64)
				}
				*(out.(*proto.UploadedFile)) = up
				return nil
			case "file.upload.abort":
				n.aborted = true
				return nil
			}
			return errors.New("unexpected call method " + method)
		}
}

func newFakeDownload(t *testing.T, data []byte) *fakeDownloadNode {
	t.Helper()
	sum := sha256.Sum256(data)
	stub := &syncBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego", Online: true, Ready: true}}}
	_ = stub
	return &fakeDownloadNode{
		filename: "report.pdf", data: data, sha: hex.EncodeToString(sum[:]),
		taskSpace: AgentSessionName("agent-session-1", "main"),
		destPath:  "/work/project/report.pdf", chunkSize: proto.UploadChunkBytes,
		beginSHAOK: true, beginDestOK: true, callerOnline: true, machineOnline: true,
	}
}

func downloadRequest() Request {
	req := runRequest(permissionmodel.AgentBrowserActionDownload).
		WithFilename("report.pdf").WithWorkspaceRoot("/work/project")
	req.callerMachine = "caller-mac"
	req.policy = permissionmodel.DeveloperVelocityPreset()
	return req
}

func downloadBridge(node *fakeDownloadNode) (Bridge, *[]string) {
	backend := &syncBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego", Online: true, Ready: true}}}
	bridge, logs := runTestBridge(backend)
	resolve, builtin, call := node.callbacks()
	bridge = bridge.WithNodeHost(resolve, builtin, call)
	return bridge, logs
}

func TestAgentBrowserDownloadTransfersChunkedVerifiedFile(t *testing.T) {
	t.Parallel()
	data := bytes.Repeat([]byte("0123456789abcdef"), 300)
	node := newFakeDownload(t, data)
	bridge, logs := downloadBridge(node)
	res := Serve(context.Background(), downloadRequest(), bridge)
	if res.IsError {
		t.Fatalf("download failed: %+v", res)
	}
	var receipt map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].Text), &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt["path"] != "/work/project/report.pdf" || receipt["filename"] != "report.pdf" ||
		int64(receipt["size"].(float64)) != int64(len(data)) || receipt["sha256"] != node.sha || receipt["copied"] != true ||
		receipt["source_machine"] != "mac" || receipt["dest_machine"] != "caller-mac" {
		t.Fatalf("receipt = %+v", receipt)
	}
	if !bytes.Equal(node.uploadedData.Bytes(), data) {
		t.Fatalf("uploaded bytes mismatch: %d vs %d", node.uploadedData.Len(), len(data))
	}
	if node.infoParams["filename"] != "report.pdf" || node.infoParams["session"] != node.taskSpace {
		t.Fatalf("download_info params = %+v", node.infoParams)
	}
	if len(node.chunkParams) == 0 || node.chunkParams[0]["session"] != node.taskSpace || node.chunkParams[0]["filename"] != "report.pdf" {
		t.Fatalf("download_chunk params = %+v", node.chunkParams)
	}
	if node.beginParams["dest"] != proto.UploadDestPath || node.beginParams["path"] != "/work/project/report.pdf" ||
		node.beginParams["make_dirs"] != false || node.beginParams["sha256"] != node.sha ||
		node.beginParams["session_id"] != "agent-session-1" || node.beginParams["name"] != "report.pdf" {
		t.Fatalf("upload begin params = %+v", node.beginParams)
	}
	audit := (*logs)[len(*logs)-1]
	if !strings.Contains(audit, `"action":"agent.browser.download"`) || strings.Contains(audit, "report.pdf") || strings.Contains(audit, "0123456789") {
		t.Fatalf("download audit = %s", audit)
	}
}

func TestAgentBrowserDownloadFailsClosedOnHygieneMetadataChunksAndBounds(t *testing.T) {
	t.Parallel()
	baseData := bytes.Repeat([]byte("abcdefghij"), 200)
	cases := []struct {
		name   string
		mutate func(*Request, *fakeDownloadNode)
	}{
		{"empty filename", func(r *Request, n *fakeDownloadNode) { r.filename = "" }},
		{"dot filename", func(r *Request, n *fakeDownloadNode) { r.filename = "." }},
		{"dotdot filename", func(r *Request, n *fakeDownloadNode) { r.filename = ".." }},
		{"slash traversal", func(r *Request, n *fakeDownloadNode) { r.filename = "../secret" }},
		{"subdir slash", func(r *Request, n *fakeDownloadNode) { r.filename = "a/b" }},
		{"backslash", func(r *Request, n *fakeDownloadNode) { r.filename = "a\\b" }},
		{"nul", func(r *Request, n *fakeDownloadNode) { r.filename = "a\x00b" }},
		{"relative workspace", func(r *Request, n *fakeDownloadNode) { r.workspaceRoot = "work/project" }},
		{"traversal workspace", func(r *Request, n *fakeDownloadNode) { r.workspaceRoot = "/work/../etc" }},
		{"empty workspace", func(r *Request, n *fakeDownloadNode) { r.workspaceRoot = "" }},
		{"legacy site list missing", func(r *Request, n *fakeDownloadNode) { r.allowedSites = nil }},
		{"global download path not isolated", func(r *Request, n *fakeDownloadNode) { n.infoPath = "/home/u/.persona/browser-downloads/report.pdf" }},
		{"wrong task space", func(r *Request, n *fakeDownloadNode) {
			n.infoPath = "/home/u/.persona/browser-downloads/agent-000000000000000000000000-main/report.pdf"
		}},
		{"info name mismatch", func(r *Request, n *fakeDownloadNode) { n.infoName = "other.pdf" }},
		{"info sha malformed", func(r *Request, n *fakeDownloadNode) { n.infoSHA = "xyz" }},
		{"info size over ceiling", func(r *Request, n *fakeDownloadNode) {
			n.infoSize = MaxDownloadBytes + 1
			n.infoSHA = strings.Repeat("a", 64)
		}},
		{"offline machine", func(r *Request, n *fakeDownloadNode) { n.machineOnline = false }},
		{"offline caller", func(r *Request, n *fakeDownloadNode) { n.callerOnline = false }},
		{"begin sha unsupported", func(r *Request, n *fakeDownloadNode) { n.beginSHAOK = false }},
		{"begin dest unsupported", func(r *Request, n *fakeDownloadNode) { n.beginDestOK = false }},
		{"begin missing id", func(r *Request, n *fakeDownloadNode) { n.beginNoID = true }},
		{"begin error", func(r *Request, n *fakeDownloadNode) { n.uploadErr = errors.New("upload refused") }},
		{"chunk error", func(r *Request, n *fakeDownloadNode) { n.chunkErr = errors.New("read failed") }},
		{"chunk eof mismatch", func(r *Request, n *fakeDownloadNode) { n.badChunkEOF = true }},
		{"chunk tampered bytes", func(r *Request, n *fakeDownloadNode) {
			n.mutateChunk = func(b []byte) {
				if len(b) > 0 {
					b[0] ^= 0xff
				}
			}
		}},
		{"end error", func(r *Request, n *fakeDownloadNode) { n.endErr = errors.New("end refused") }},
		{"uploaded outside workspace", func(r *Request, n *fakeDownloadNode) { n.uploadedPath = "/etc/report.pdf" }},
		{"uploaded sibling prefix", func(r *Request, n *fakeDownloadNode) { n.uploadedPath = "/work/project2/report.pdf" }},
		{"uploaded wrong size", func(r *Request, n *fakeDownloadNode) { n.uploadedSize = 1 }},
		{"uploaded wrong sha", func(r *Request, n *fakeDownloadNode) { n.uploadedSHA = strings.Repeat("b", 64) }},
		{"uploaded wrong name", func(r *Request, n *fakeDownloadNode) { n.uploadedName = "other.pdf" }},
		{"uploaded tampered hash", func(r *Request, n *fakeDownloadNode) { n.tamperUpload = true }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node := newFakeDownload(t, baseData)
			bridge, _ := downloadBridge(node)
			req := downloadRequest()
			tc.mutate(&req, node)
			res := Serve(context.Background(), req, bridge)
			if !res.IsError {
				t.Fatalf("download accepted: %+v", res)
			}
			if !node.ended && node.uploadedData.Len() == len(baseData) && !node.aborted {
				t.Fatalf("completed upload before failure without abort")
			}
		})
	}
}

func TestAgentBrowserDownloadPolicyTriggers(t *testing.T) {
	t.Parallel()
	data := []byte("hello world")
	for _, tc := range []struct {
		name    string
		policy  permissionmodel.Policy
		trigger permissionmodel.TriggerContext
		allowed bool
	}{
		{"developer velocity owner", permissionmodel.DeveloperVelocityPreset(), permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect, Provenance: permissionmodel.ProvenanceOwner}, true},
		{"strict control owner confirm fail-closed", permissionmodel.StrictControlPreset(), permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect, Provenance: permissionmodel.ProvenanceOwner}, false},
		{"full custody owner", permissionmodel.FullCustodyPreset(), permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect, Provenance: permissionmodel.ProvenanceOwner}, true},
		{"untrusted external denied", permissionmodel.DeveloperVelocityPreset(), permissionmodel.TriggerContext{Source: permissionmodel.TriggerExternalUntrusted, Provenance: permissionmodel.ProvenanceUntrustedExternal}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := newFakeDownload(t, data)
			bridge, _ := downloadBridge(node)
			req := downloadRequest()
			req.policy = tc.policy
			req.trigger = tc.trigger
			res := Serve(context.Background(), req, bridge)
			if res.IsError == tc.allowed {
				t.Fatalf("Serve IsError=%v wantAllowed=%v: %+v", res.IsError, tc.allowed, res)
			}
			if !tc.allowed && node.uploadedData.Len() != 0 {
				t.Fatal("denied download uploaded bytes")
			}
		})
	}
	// Missing node callbacks fail closed.
	backend := &syncBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego"}}}
	bridge, _ := runTestBridge(backend)
	if res := Serve(context.Background(), downloadRequest(), bridge); !res.IsError {
		t.Fatalf("download without node callbacks accepted")
	}
}

func TestRapidAgentBrowserDownloadFilenameAndTransfer(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		name := rapid.String().Draw(rt, "name")
		valid := name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\\\x00")
		for i := 0; i < len(name); i++ {
			if name[i] < 0x20 || name[i] == 0x7f {
				valid = false
			}
		}
		if valid != ValidDownloadFilename(name) {
			rt.Fatalf("ValidDownloadFilename(%q) = %v, want %v", name, ValidDownloadFilename(name), valid)
		}
		if !valid {
			if _, err := WorkspaceDestination("/work/project", name); err == nil {
				rt.Fatalf("WorkspaceDestination accepted %q", name)
			}
			return
		}
		dest, err := WorkspaceDestination("/work/project/", name)
		if err != nil || !WithinWorkspace("/work/project", dest) || !strings.HasSuffix(dest, "/"+name) {
			rt.Fatalf("WorkspaceDestination(%q) = %q, %v", name, dest, err)
		}
		size := rapid.IntRange(0, 4096).Draw(rt, "size")
		data := rapid.SliceOfN(rapid.Byte(), size, size).Draw(rt, "data")
		chunkSize := rapid.IntRange(1, 512).Draw(rt, "chunkSize")
		node := newFakeDownload(t, data)
		node.filename = name
		dest2, _ := WorkspaceDestination("/work/project", name)
		node.destPath = dest2
		node.chunkSize = chunkSize
		node.taskSpace = AgentSessionName("agent-session-1", "main")
		bridge, _ := downloadBridge(node)
		req := downloadRequest().WithFilename(name)
		res := Serve(context.Background(), req, bridge)
		if res.IsError {
			rt.Fatalf("valid download %q failed: %+v", name, res)
		}
		if !bytes.Equal(node.uploadedData.Bytes(), data) {
			rt.Fatalf("uploaded bytes mismatch for %q", name)
		}
		// Mutating one byte must fail SHA verification and abort the upload.
		if size > 0 {
			badNode := newFakeDownload(t, data)
			badNode.filename = name
			badNode.destPath = dest2
			badNode.chunkSize = chunkSize
			idx := rapid.IntRange(0, size-1).Draw(rt, "idx")
			seen := 0
			badNode.mutateChunk = func(b []byte) {
				if idx >= seen && idx < seen+len(b) {
					b[idx-seen] ^= 0x01
				}
				seen += len(b)
			}
			badBridge, _ := downloadBridge(badNode)
			if res := Serve(context.Background(), req, badBridge); !res.IsError {
				rt.Fatalf("tampered download accepted")
			}
		}
	})
}

func TestRapidAgentBrowserTrackerRevocationStateMachine(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		backend := &syncBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego"}, {MachineID: "linux-cdp", Name: "Linux", Backend: "ego"}}, out: wire.BrowserRunResult{Output: `{"snapshot":"ok"}`}}
		bridge, _ := runTestBridge(backend)
		policy := extwire.BrowserSitePolicy{Sites: []string{"https://example.com"}}
		model := map[string]trackedSpace{}
		machines := []string{"mac", "linux-cdp"}
		sessions := []string{"s1", "s2", "s3"}
		slots := []string{"main", "work"}
		steps := rapid.IntRange(1, 30).Draw(rt, "steps")
		for i := 0; i < steps; i++ {
			op := rapid.SampledFrom([]string{"track", "revoke_session", "revoke_machine", "revoke_machine_reason"}).Draw(rt, "op")
			switch op {
			case "track":
				m := rapid.SampledFrom(machines).Draw(rt, "machine")
				s := rapid.SampledFrom(sessions).Draw(rt, "session")
				slot := rapid.SampledFrom(slots).Draw(rt, "slot")
				sp := trackedSpace{MachineID: m, SessionID: s, Slot: slot, ExtID: AgentRunPrefix + s, TaskSpace: AgentSessionName(s, slot), Backend: "ego", Policy: policy}
				if !bridge.tracker.track(sp, bridge.tracker.Epoch()) {
					rt.Fatalf("track with current epoch refused")
				}
				model[taskSpaceKey(m, sp.TaskSpace)] = sp
			case "revoke_session":
				s := rapid.SampledFrom(sessions).Draw(rt, "session")
				res := ServeRevocation(context.Background(), Revocation{reason: RevokeReasonSessionClosed, sessionID: s}, bridge)
				if res.IsError {
					rt.Fatalf("revoke session failed: %+v", res)
				}
				for k, sp := range model {
					if sp.SessionID == s {
						delete(model, k)
					}
				}
			case "revoke_machine":
				m := rapid.SampledFrom(machines).Draw(rt, "machine")
				res := ServeRevocation(context.Background(), Revocation{reason: RevokeReasonMachineDisabled, machineID: m}, bridge)
				if res.IsError {
					rt.Fatalf("revoke machine failed: %+v", res)
				}
				for k, sp := range model {
					if sp.MachineID == m {
						delete(model, k)
					}
				}
			case "revoke_machine_reason":
				m := rapid.SampledFrom(machines).Draw(rt, "machine")
				reason := rapid.SampledFrom([]string{RevokeReasonKillSwitch, RevokeReasonGateOff, RevokeReasonPolicyDowngrade}).Draw(rt, "reason")
				res := ServeRevocation(context.Background(), Revocation{reason: reason, machineID: m}, bridge)
				if res.IsError {
					rt.Fatalf("machine reason revoke failed: %+v", res)
				}
				for k, sp := range model {
					if sp.MachineID == m {
						delete(model, k)
					}
				}
			}
			active := bridge.tracker.Active()
			if len(active) != len(model) {
				rt.Fatalf("tracker has %d active spaces, model has %d after %s", len(active), len(model), op)
			}
			for _, sp := range active {
				if _, ok := model[taskSpaceKey(sp.MachineID, sp.TaskSpace)]; !ok {
					rt.Fatalf("unexpected tracked space %+v after %s", sp, op)
				}
			}
			if got := backend.closeCount(); got < 0 {
				rt.Fatal("negative closes")
			}
		}
	})
}

func TestAgentBrowserDownloadConcurrentSafety(t *testing.T) {
	// Concurrent downloads and revocation cleanup run under -race without sharing mutable state unsafely.
	data := bytes.Repeat([]byte("concurrent-data"), 50)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			node := newFakeDownload(t, data)
			bridge, _ := downloadBridge(node)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			req := downloadRequest()
			if res := Serve(ctx, req, bridge); res.IsError {
				t.Errorf("concurrent download failed: %+v", res)
			}
			_ = ServeRevocation(context.Background(), Revocation{reason: RevokeReasonKillSwitch, machineID: "mac"}, bridge)
		}()
	}
	wg.Wait()
}

func TestAgentBrowserRunClassifierPositiveAllowlistAndMutatingBypass(t *testing.T) {
	t.Parallel()
	policy := extwire.BrowserSitePolicy{Sites: []string{"https://example.com"}}
	poc := `const m=['ev','aluate'].join(''); return await page[m](async()=>{const f=window['fe'+'tch']; return (await f('/api/x',{method:'POST'})).status;});`
	class, err := classifyRunScript(poc, policy)
	if err != nil || class.class != runClassMutating {
		t.Fatalf("computed-access PoC classification = %+v, %v", class, err)
	}
	for _, reqPolicy := range []permissionmodel.Policy{permissionmodel.DefaultPolicy(), permissionmodel.DeveloperVelocityPreset()} {
		backend := &syncBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego"}}}
		bridge, _ := runTestBridge(backend)
		req := runRequest(permissionmodel.AgentBrowserActionRun).WithScript(poc)
		req.policy = reqPolicy
		res := Serve(context.Background(), req, bridge)
		if !res.IsError || len(backend.runSnapshot()) != 0 {
			t.Fatalf("PoC reached backend under %+v: %+v runs=%d", reqPolicy, res, len(backend.runSnapshot()))
		}
	}
	mutating := map[string]string{
		"computed member access":           `return await page["title"]();`,
		"computed access concatenation":    `const k='ti'+'tle'; return await page[k]();`,
		"computed access template literal": "const k = `title`; return await page[k]();",
		"destructuring object":             `const { evaluate } = page; return 1;`,
		"destructuring array":              `const [evaluate] = [page.evaluate]; return 1;`,
		"reflect get":                      `const fn = Reflect.get(page, 'title'); return await fn();`,
		"page alias":                       `const p = page; return await p.title();`,
		"bare page value":                  `return page;`,
		"task alias":                       `const t = task; return t;`,
		"window fetch":                     `return await window.fetch('https://example.com');`,
		"globalThis fetch":                 `return await globalThis.fetch('https://example.com');`,
		"document access":                  `return document.title;`,
		"eval":                             `return eval("1+1");`,
		"function constructor":             `return Function("return 1")();`,
		"dynamic import":                   `return await import("https://example.com");`,
		"fetch":                            `return await fetch("https://example.com");`,
		"xhr":                              `return new XMLHttpRequest();`,
		"property assignment":              `page.title = 1; return 1;`,
		"compound assignment":              `let x = 1; x += 1; return x;`,
		"string concatenation":             `return "a" + "b";`,
		"arrow function":                   `return await page.locator("@1").map((x) => x);`,
		"new expression":                   `return new Date();`,
		"unsupported call":                 `return await page.goto("about:blank");`,
		"screenshot file write":            `await page.screenshot({ path: "/tmp/pwn" }); return 1;`,
		"screenshot bound result":          `const p = await task.page("p1"); await p.screenshot({ path: "/tmp/pwn" }); return 1;`,
	}
	for name, script := range mutating {
		t.Run(name, func(t *testing.T) {
			class, err := classifyRunScript(script, policy)
			if err != nil {
				t.Fatalf("bypass script %q returned error %v instead of mutating classification", script, err)
			}
			if class.class != runClassMutating {
				t.Fatalf("script %q classified %q, want mutating", script, class.class)
			}
			backend := &syncBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego"}}}
			bridge, _ := runTestBridge(backend)
			req := runRequest(permissionmodel.AgentBrowserActionRun).WithScript(script)
			if res := Serve(context.Background(), req, bridge); !res.IsError || len(backend.runSnapshot()) != 0 {
				t.Fatalf("mutating script %q reached backend under developer velocity: %+v", script, res)
			}
		})
	}
	readOnly := []string{
		`const title = await page.title(); return title;`,
		`return { title: await page.title(), url: await page.url() };`,
		`return await page.snapshot({ scope: "full_page" });`,
		`const t = await page.title(); return t.toLowerCase().trim();`,
		`const u = await page.getAttribute("@1", "href"); return u;`,
		`const items = await page.allTextContents("@1"); return items.join(",");`,
		`return await page.isVisible("@1");`,
		`return JSON.stringify({ title: await page.title() });`,
		`return await page.count("@1");`,
	}
	for _, script := range readOnly {
		class, err := classifyRunScript(script, policy)
		if err != nil || class.class != runClassReadOnly {
			t.Fatalf("read-only script %q = %+v, %v", script, class, err)
		}
	}
}

func TestRapidAgentBrowserRunScriptClassificationFailsClosed(t *testing.T) {
	t.Parallel()
	allowPolicy := extwire.BrowserSitePolicy{Sites: []string{"https://example.com"}}
	rapid.Check(t, func(rt *rapid.T) {
		method := rapid.SampledFrom([]string{"evaluate", "goto", "click", "fill", "title", "url"}).Draw(rt, "method")
		cut := rapid.IntRange(1, len(method)-1).Draw(rt, "cut")
		script := rapid.SampledFrom([]string{
			`return await page["` + method + `"]("x");`,
			`const m = "` + method[:cut] + `" + "` + method[cut:] + `"; return await page[m]("x");`,
			"const m = `" + method + "`; return await page[m](\"x\");",
			`const k = "` + method[:cut] + `" + "` + method[cut:] + `"; return await page[k]("x");`,
			`const { ` + method + ` } = page; return 1;`,
			`return await page [ "` + method + `" ] ("x");`,
		}).Draw(rt, "script")
		class, err := classifyRunScript(script, allowPolicy)
		if err == nil && class.readOnly() {
			rt.Fatalf("obfuscated member access %q classified read-only", script)
		}
		if err == nil {
			backend := &syncBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego"}}}
			bridge, _ := runTestBridge(backend)
			req := runRequest(permissionmodel.AgentBrowserActionRun).WithScript(script)
			res := Serve(context.Background(), req, bridge)
			if !res.IsError || len(backend.runSnapshot()) != 0 {
				rt.Fatalf("obfuscated script %q reached backend: %+v", script, res)
			}
		}
		// Positive property: scalar read-only calls with arbitrary simple labels stay read-only.
		expr := rapid.SampledFrom([]string{`await page.title()`, `await page.url()`, `await page.snapshot({ scope: "full_page" })`}).Draw(rt, "expr")
		safe := `const result = ` + expr + `; return result;`
		safeClass, safeErr := classifyRunScript(safe, allowPolicy)
		if safeErr != nil || !safeClass.readOnly() {
			rt.Fatalf("safe read-only script %q = %+v, %v", safe, safeClass, safeErr)
		}
	})
}

type fencedBackend struct {
	mu         sync.Mutex
	machines   []wire.BrowserMachine
	runs       []runRecord
	onMachines func(context.Context) error
	onRun      func(context.Context, string) error
	out        wire.BrowserRunResult
}

func (b *fencedBackend) Name() string  { return "ego" }
func (b *fencedBackend) Guarded() bool { return true }
func (b *fencedBackend) Machines(ctx context.Context) ([]wire.BrowserMachine, error) {
	if b.onMachines != nil {
		if err := b.onMachines(ctx); err != nil {
			return nil, err
		}
	}
	return append([]wire.BrowserMachine(nil), b.machines...), nil
}
func (b *fencedBackend) Run(ctx context.Context, extID, machineID, slot, script string, timeoutMS int, policy extwire.BrowserSitePolicy) (wire.BrowserRunResult, error) {
	if script != CloseTaskSpaceScript && b.onRun != nil {
		if err := b.onRun(ctx, script); err != nil {
			return wire.BrowserRunResult{}, err
		}
	}
	b.mu.Lock()
	b.runs = append(b.runs, runRecord{extID: extID, machineID: machineID, slot: slot, script: script, timeoutMS: timeoutMS, policy: policy})
	out := b.out
	b.mu.Unlock()
	return out, nil
}
func (b *fencedBackend) runSnapshot() []runRecord {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]runRecord(nil), b.runs...)
}
func (b *fencedBackend) closeCount() int {
	n := 0
	for _, r := range b.runSnapshot() {
		if r.script == CloseTaskSpaceScript {
			n++
		}
	}
	return n
}

func TestAgentBrowserRevocationFencesValidationToTrackWindow(t *testing.T) {
	for _, action := range []string{permissionmodel.AgentBrowserActionRun, permissionmodel.AgentBrowserActionLook} {
		t.Run(action, func(t *testing.T) {
			machinesEntered := make(chan struct{})
			allowMachines := make(chan struct{})
			backend := &fencedBackend{
				machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego", Online: true, Ready: true}},
				out:      wire.BrowserRunResult{Backend: "ego", Output: `{"value":"ok"}`},
				onMachines: func(ctx context.Context) error {
					close(machinesEntered)
					select {
					case <-allowMachines:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				},
			}
			bridge, _ := runTestBridge(backend)
			req := runRequest(action)
			if action == permissionmodel.AgentBrowserActionRun {
				req = req.WithScript(`return await page.title();`)
			}
			done := make(chan proto.ToolResult, 1)
			go func() { done <- Serve(context.Background(), req, bridge) }()
			<-machinesEntered
			rev, err := NewRevocation(RevokeReasonPolicyDowngrade, req.SessionID(), "", nil)
			if err != nil {
				t.Fatal(err)
			}
			if res := ServeRevocation(context.Background(), rev, bridge); res.IsError {
				t.Fatalf("revocation failed: %+v", res)
			}
			close(allowMachines)
			res := <-done
			if !res.IsError || !strings.Contains(res.Content[0].Text, "revoked") {
				t.Fatalf("racing request was not fenced: %+v", res)
			}
			if len(backend.runSnapshot()) != 0 || bridge.tracker.Len() != 0 {
				t.Fatalf("fenced request ran=%d active=%d", len(backend.runSnapshot()), bridge.tracker.Len())
			}
		})
	}
}

func TestAgentBrowserRevocationFencesInFlightRunAndReclaimsSpace(t *testing.T) {
	for _, action := range []string{permissionmodel.AgentBrowserActionRun, permissionmodel.AgentBrowserActionLook} {
		t.Run(action, func(t *testing.T) {
			runEntered := make(chan struct{})
			allowRun := make(chan struct{})
			backend := &fencedBackend{
				machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego", Online: true, Ready: true}},
				out:      wire.BrowserRunResult{Backend: "ego", Output: `{"value":"ok"}`},
				onRun: func(ctx context.Context, script string) error {
					close(runEntered)
					select {
					case <-allowRun:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				},
			}
			bridge, _ := runTestBridge(backend)
			req := runRequest(action)
			if action == permissionmodel.AgentBrowserActionRun {
				req = req.WithScript(`return await page.title();`)
			}
			done := make(chan proto.ToolResult, 1)
			go func() { done <- Serve(context.Background(), req, bridge) }()
			<-runEntered
			rev, err := NewRevocation(RevokeReasonKillSwitch, "", "mac", nil)
			if err != nil {
				t.Fatal(err)
			}
			if res := ServeRevocation(context.Background(), rev, bridge); res.IsError {
				t.Fatalf("kill switch cleanup failed: %+v", res)
			}
			if backend.closeCount() != 1 {
				t.Fatalf("revocation close count = %d, want 1", backend.closeCount())
			}
			close(allowRun)
			res := <-done
			if !res.IsError || !strings.Contains(res.Content[0].Text, "revoked") {
				t.Fatalf("in-flight request was not fenced: %+v", res)
			}
			if bridge.tracker.Len() != 0 || backend.closeCount() < 2 {
				t.Fatalf("in-flight cleanup active=%d closes=%d", bridge.tracker.Len(), backend.closeCount())
			}
		})
	}
}

func TestAgentBrowserRunScreenshotIsNotReadOnly(t *testing.T) {
	t.Parallel()
	policy := extwire.BrowserSitePolicy{Sites: []string{"https://example.com"}}
	script := `await page.screenshot({ path: "/tmp/pwn" }); return 1;`
	class, err := classifyRunScript(script, policy)
	if err != nil || class.class != runClassMutating || class.readOnly() {
		t.Fatalf("screenshot script classification = %+v, %v; want mutating", class, err)
	}
	backend := &syncBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego"}}}
	bridge, _ := runTestBridge(backend)
	req := runRequest(permissionmodel.AgentBrowserActionRun).WithScript(script)
	if res := Serve(context.Background(), req, bridge); !res.IsError || len(backend.runSnapshot()) != 0 {
		t.Fatalf("read-only screenshot write reached backend under developer velocity: %+v runs=%d", res, len(backend.runSnapshot()))
	}
	mutatingReq := req
	mutatingReq.policy = permissionmodel.FullCustodyPreset()
	if res := Serve(context.Background(), mutatingReq, bridge); res.IsError || len(backend.runSnapshot()) != 1 || backend.runSnapshot()[0].policy.ReadOnly {
		t.Fatalf("explicit mutating screenshot run = %+v runs=%+v", res, backend.runSnapshot())
	}
}
