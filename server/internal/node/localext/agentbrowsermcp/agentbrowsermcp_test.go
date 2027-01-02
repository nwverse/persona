package agentbrowsermcp

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/permissionmodel"
	"github.com/nwverse/persona/server/internal/proto"
)

func testSetup(t *testing.T) (*Gate, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PERSONA_HOME", "")
	path := nodeclient.LaunchKeyPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat("ab", 32)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	return GateFor(dir), dir
}

func enable(t *testing.T, g *Gate) {
	t.Helper()
	if err := g.SetAllowedSites([]string{"https://example.com/"}); err != nil {
		t.Fatal(err)
	}
	if err := g.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
}

func mint(t *testing.T, g *Gate, runtimeID, sessionID string) string {
	t.Helper()
	out, err := g.MintBrowserTicket(runtimeID, false, json.RawMessage(`{"session_id":"`+sessionID+`"}`), func(string) error { return nil })
	if err != nil {
		t.Fatalf("mint ticket: %v", err)
	}
	token, _ := out["token"].(string)
	if token == "" {
		t.Fatal("empty ticket")
	}
	return token
}

type captureHost struct {
	calls []map[string]any
	guest bool
	known bool
	owns  bool
	load  error
	res   proto.ToolResult
}

func (c *captureHost) host() Host {
	return NewHost(
		func(runtimeID, sessionID string) (bool, bool, bool, bool) {
			return runtimeID == "rt-1", false, c.owns, c.known
		},
		nil,
		func(string) bool { return c.guest },
		func(context.Context) error { return c.load },
		nil,
		func(_ context.Context, meta map[string]any, out any) error {
			c.calls = append(c.calls, meta)
			*(out.(*proto.ToolResult)) = c.res
			return nil
		},
	)
}

func defaultHost() *captureHost {
	return &captureHost{known: true, owns: true, res: proto.TextResult("ok", false)}
}

func TestAgentBrowserGateDefaultOffAndDecoupledFromAgentMCPPolicy(t *testing.T) {
	g, dir := testSetup(t)
	st, err := g.State()
	if err != nil || st.Enabled() || st.RevocationGen() != 0 || len(st.AllowedSites()) != 0 {
		t.Fatalf("default gate = %+v, %v", st, err)
	}
	// A permissive third-party agent-mcp-policy.json does not enable the browser gate.
	if err := os.WriteFile(filepath.Join(dir, "agent-mcp-policy.json"), []byte(`{"default":{"mode":"inherit"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	g2 := GateFor(dir)
	if st, _ := g2.State(); st.Enabled() {
		t.Fatal("agent-mcp-policy.json enabled the browser gate")
	}
	if _, err := g2.MintBrowserTicket("rt-1", false, json.RawMessage(`{"session_id":"s1"}`), func(string) error { return nil }); err == nil {
		t.Fatal("default-off gate minted a ticket")
	}
	h := defaultHost()
	if out := g2.Serve(context.Background(), NewIncoming("mcp.tools", "s1", false, "rt-1:1:2:0:deadbeef", "", nil), h.host()); len(out.(map[string]any)["tools"].([]proto.Tool)) != 0 {
		t.Fatalf("default-off list = %+v", out)
	}
	if res := g2.Serve(context.Background(), NewIncoming("mcp.call", "s1", false, "x", permissionmodel.AgentBrowserToolMachines, nil), h.host()); !res.(proto.ToolResult).IsError {
		t.Fatalf("default-off call = %+v", res)
	}
}

func TestAgentBrowserTicketRevocationTTLAndKillSwitch(t *testing.T) {
	g, dir := testSetup(t)
	enable(t, g)
	base := time.Unix(1_800_000_000, 0).UTC()
	g.now = func() time.Time { return base }
	token := mint(t, g, "rt-1", "s1")
	if !strings.HasPrefix(token, "rt-1:") || len(strings.Split(token, ":")) != 5 {
		t.Fatalf("ticket format = %q", token)
	}
	h := defaultHost()
	st, _ := g.State()
	if st.RevocationGen() != 0 {
		t.Fatalf("initial revocation gen = %d", st.RevocationGen())
	}
	out := g.Serve(context.Background(), NewIncoming("mcp.tools", "s1", false, token, "", nil), h.host())
	tools := out.(map[string]any)["tools"].([]proto.Tool)
	if len(tools) != 4 || tools[0].Name != permissionmodel.AgentBrowserToolMachines || tools[1].Name != permissionmodel.AgentBrowserToolLook || tools[2].Name != permissionmodel.AgentBrowserToolRun || tools[3].Name != permissionmodel.AgentBrowserToolFetchDownload {
		t.Fatalf("enabled tools = %+v", tools)
	}

	// Expired ticket fails closed.
	g.now = func() time.Time { return base.Add(TicketTTL + time.Second) }
	if out := g.Serve(context.Background(), NewIncoming("mcp.tools", "s1", false, token, "", nil), h.host()); len(out.(map[string]any)["tools"].([]proto.Tool)) != 0 {
		t.Fatal("expired ticket listed tools")
	}
	g.now = func() time.Time { return base }

	// Kill switch bumps revocation_gen immediately and invalidates active tickets.
	if err := g.KillSwitch(); err != nil {
		t.Fatal(err)
	}
	st, _ = g.State()
	if st.Enabled() || st.RevocationGen() != 1 {
		t.Fatalf("after kill switch = %+v", st)
	}
	raw, err := os.ReadFile(filepath.Join(dir, policyFileName))
	if err != nil || !strings.Contains(string(raw), `"revocation_gen":1`) || strings.Contains(string(raw), `"enabled":true`) {
		t.Fatalf("persisted gate = %s, %v", raw, err)
	}
	if out := g.Serve(context.Background(), NewIncoming("mcp.tools", "s1", false, token, "", nil), h.host()); len(out.(map[string]any)["tools"].([]proto.Tool)) != 0 {
		t.Fatal("post-kill-switch ticket listed tools")
	}
	if res := g.Serve(context.Background(), NewIncoming("mcp.call", "s1", false, token, permissionmodel.AgentBrowserToolMachines, nil), h.host()); !res.(proto.ToolResult).IsError {
		t.Fatal("post-kill-switch ticket called hub")
	}

	// Re-enabling keeps the bumped generation: old tickets stay dead, new tickets work.
	if err := g.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	if out := g.Serve(context.Background(), NewIncoming("mcp.tools", "s1", false, token, "", nil), h.host()); len(out.(map[string]any)["tools"].([]proto.Tool)) != 0 {
		t.Fatal("old generation ticket survived re-enable")
	}
	fresh := mint(t, g, "rt-1", "s1")
	if out := g.Serve(context.Background(), NewIncoming("mcp.tools", "s1", false, fresh, "", nil), h.host()); len(out.(map[string]any)["tools"].([]proto.Tool)) != 4 {
		t.Fatal("fresh ticket rejected")
	}
	// Turning the toggle off also bumps the generation.
	if err := g.SetEnabled(false); err != nil {
		t.Fatal(err)
	}
	st, _ = g.State()
	if st.RevocationGen() != 2 || st.Enabled() {
		t.Fatalf("disable state = %+v", st)
	}
}

func TestAgentBrowserTicketRejectsWrongRuntimeSessionGuestAndDomain(t *testing.T) {
	g, _ := testSetup(t)
	enable(t, g)
	token := mint(t, g, "rt-1", "s1")
	h := defaultHost()

	// Wrong session binding: token minted for s1 presented for s2.
	badSession := NewIncoming("mcp.tools", "s2", false, token, "", nil)
	if out := g.Serve(context.Background(), badSession, h.host()); len(out.(map[string]any)["tools"].([]proto.Tool)) != 0 {
		t.Fatal("ticket accepted for a different session")
	}
	// Wrong runtime ownership: runtime id mismatch or known session owned by another runtime.
	wrongRuntime := defaultHost()
	wrongRuntime.owns = false
	if out := g.Serve(context.Background(), NewIncoming("mcp.tools", "s1", false, token, "", nil), wrongRuntime.host()); len(out.(map[string]any)["tools"].([]proto.Tool)) != 0 {
		t.Fatal("ticket accepted for a runtime that does not own the session")
	}
	if out := g.Serve(context.Background(), NewIncoming("mcp.tools", "s1", false, strings.Replace(token, "rt-1:", "rt-2:", 1), "", nil), h.host()); len(out.(map[string]any)["tools"].([]proto.Tool)) != 0 {
		t.Fatal("tampered runtime id accepted")
	}
	// Call requires the session to be known and owned.
	unknownCall := defaultHost()
	unknownCall.known = false
	if res := g.Serve(context.Background(), NewIncoming("mcp.call", "s1", false, token, permissionmodel.AgentBrowserToolMachines, nil), unknownCall.host()); !res.(proto.ToolResult).IsError {
		t.Fatal("call on unlisted session accepted")
	}
	// Guest sessions fail closed for list and call.
	guestHost := defaultHost()
	guestHost.guest = true
	if out := g.Serve(context.Background(), NewIncoming("mcp.tools", "s1", false, token, "", nil), guestHost.host()); len(out.(map[string]any)["tools"].([]proto.Tool)) != 0 {
		t.Fatal("guest listed tools")
	}
	if res := g.Serve(context.Background(), NewIncoming("mcp.call", "s1", false, token, permissionmodel.AgentBrowserToolMachines, nil), guestHost.host()); !res.(proto.ToolResult).IsError {
		t.Fatal("guest called hub")
	}
	if out := g.Serve(context.Background(), NewIncoming("mcp.tools", "s1", true, token, "", nil), h.host()); len(out.(map[string]any)["tools"].([]proto.Tool)) != 0 {
		t.Fatal("guest hint listed tools")
	}
	// State not loaded fails closed.
	notLoaded := defaultHost()
	notLoaded.load = context.Canceled
	if len(g.Serve(context.Background(), NewIncoming("mcp.tools", "s1", false, token, "", nil), notLoaded.host()).(map[string]any)["tools"].([]proto.Tool)) != 0 {
		t.Fatal("loaded state failure listed tools")
	}
	// A2A ticket domain is distinct and cannot be replayed as a browser ticket.
	a2a, err := A2ADigest("rt-1", "s1")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := parseBrowserTicket("rt-1:"+a2a, "s1"); ok {
		t.Fatal("A2A ticket parsed as browser ticket")
	}
	browserToken := mint(t, g, "rt-1", "s1")
	if strings.Contains(browserToken, ":") && strings.Contains(a2a, strings.Split(browserToken, ":")[4]) {
		t.Fatal("browser ticket reused A2A MAC")
	}
}

func TestAgentBrowserScopedSurfaceRejectsSessionArgRawCDPAndCookies(t *testing.T) {
	g, _ := testSetup(t)
	enable(t, g)
	token := mint(t, g, "rt-1", "s1")
	h := defaultHost()
	host := h.host()

	// Normal valid look forwards canonical metadata to the hub.
	lookArgs := json.RawMessage(`{"machine":"mac","slot":"main","full":true}`)
	res := g.Serve(context.Background(), NewIncoming("mcp.call", "s1", false, token, permissionmodel.AgentBrowserToolLook, lookArgs), host)
	if res.(proto.ToolResult).IsError || len(h.calls) != 1 {
		t.Fatalf("valid look = %+v calls=%d", res, len(h.calls))
	}
	meta := h.calls[0]
	if meta["action"] != permissionmodel.AgentBrowserActionLook || meta["session_id"] != "s1" || meta["runtime_id"] != "rt-1" ||
		meta["machine"] != "mac" || meta["slot"] != "main" || meta["full"] != true {
		t.Fatalf("hub meta = %+v", meta)
	}
	sites, _ := meta["allowed_sites"].([]string)
	if len(sites) != 1 || sites[0] != "https://example.com" {
		t.Fatalf("hub allowed sites = %+v", meta["allowed_sites"])
	}
	h.calls = nil

	for _, args := range []string{
		`{"machine":"mac","session":"persona-x"}`,
		`{"machine":"mac","script":"await page.goto('https://evil.test')"}`,
		`{"machine":"mac","cdp":"Target.getTargets"}`,
		`{"machine":"mac","method":"Network.getAllCookies"}`,
		`{"machine":"mac","url":"https://evil.test"}`,
		`{"machine":"mac","site_policy":"legacy"}`,
		`{"machine":"mac","cookies":[]}`,
		`{"machine":"mac","unknown":true}`,
		`{"machine":"mac","slot":"UPPER"}`,
		`{"machine":""}`,
	} {
		res := g.Serve(context.Background(), NewIncoming("mcp.call", "s1", false, token, permissionmodel.AgentBrowserToolLook, json.RawMessage(args)), host)
		if !res.(proto.ToolResult).IsError || len(h.calls) != 0 {
			t.Fatalf("look args %s accepted: %+v calls=%d", args, res, len(h.calls))
		}
	}
	for _, name := range []string{
		"browser.cookies.list", "browser.cookies.import", "browser.cookies.export", "browser.cookies.clear",
		"browser_run", "browser_fetch_download", "cdp.send", "agent.browser.look", "agent.browser.run",
	} {
		res := g.Serve(context.Background(), NewIncoming("mcp.call", "s1", false, token, name, json.RawMessage(`{}`)), host)
		if !res.(proto.ToolResult).IsError || len(h.calls) != 0 {
			t.Fatalf("tool %s accepted: %+v calls=%d", name, res, len(h.calls))
		}
	}
	if res := g.Serve(context.Background(), NewIncoming("mcp.call", "s1", false, token, permissionmodel.AgentBrowserToolMachines, json.RawMessage(`{"session":"x"}`)), host); !res.(proto.ToolResult).IsError || len(h.calls) != 0 {
		t.Fatal("machines accepted session arg")
	}
	if res := g.Serve(context.Background(), NewIncoming("mcp.call", "s1", false, token, permissionmodel.AgentBrowserToolMachines, json.RawMessage(`{}`)), host); res.(proto.ToolResult).IsError || len(h.calls) != 1 || h.calls[0]["action"] != permissionmodel.AgentBrowserActionMachines {
		t.Fatalf("machines call = %+v calls=%+v", res, h.calls)
	}
}

func TestA2ATicketFormatPreservedAcrossSharedHelpers(t *testing.T) {
	g, _ := testSetup(t)
	_ = g
	key := strings.Repeat("ab", 32)
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = mac.Write([]byte("persona-runtime-a2a-v1\x00rt-1\x00s1"))
	want := hex.EncodeToString(mac.Sum(nil))
	got, err := A2ADigest("rt-1", "s1")
	if err != nil || got != want {
		t.Fatalf("A2ADigest = %q, %v; want %q", got, err, want)
	}
	runtimeID, ok := VerifyA2AToken("rt-1:"+want, "s1")
	if !ok || runtimeID != "rt-1" {
		t.Fatalf("VerifyA2AToken = %q, %v", runtimeID, ok)
	}
	if _, ok := VerifyA2AToken("rt-1:"+want, "s2"); ok {
		t.Fatal("A2A ticket verified for another session")
	}
	out, err := MintA2AToken(json.RawMessage(`{"session_id":"s1"}`), "rt-1", false, true, func(string) error { return nil })
	if err != nil || out["token"] != "rt-1:"+want {
		t.Fatalf("MintA2AToken = %+v, %v", out, err)
	}
	if _, err := MintA2AToken(json.RawMessage(`{"session_id":"s1"}`), "rt-1", true, true, nil); err == nil {
		t.Fatal("daemon minted A2A ticket")
	}
	if _, err := MintA2AToken(json.RawMessage(`{"session_id":"s1"}`), "rt-1", false, true, func(string) error { return errors.New("guest") }); err == nil {
		t.Fatal("refused session got A2A ticket")
	}
	if _, err := MintA2AToken(json.RawMessage(`{"session_id":"s1"}`), "rt-1", false, false, func(string) error { return nil }); err == nil {
		t.Fatal("nil node minted A2A ticket")
	}
	if err := AllowRuntimeToken(true, func() bool { return false }, func() bool { return true }); err == nil {
		t.Fatal("loading node allowed runtime token")
	}
	if err := AllowRuntimeToken(false, func() bool { return true }, func() bool { return true }); err == nil {
		t.Fatal("guest allowed runtime token")
	}
	if err := AllowRuntimeToken(false, func() bool { return false }, func() bool { return false }); err == nil {
		t.Fatal("unasked runtime allowed token")
	}
	if err := AllowRuntimeToken(false, func() bool { return false }, func() bool { return true }); err != nil {
		t.Fatalf("valid runtime token refused: %v", err)
	}
}

func TestRapidAgentBrowserTicketParsingFailsClosed(t *testing.T) {
	g, _ := testSetup(t)
	enable(t, g)
	base := time.Unix(1_800_000_000, 0).UTC()
	g.now = func() time.Time { return base }
	valid := mint(t, g, "rt-1", "s1")
	rapid.Check(t, func(rt *rapid.T) {
		g.now = func() time.Time { return base }
		kind := rapid.SampledFrom([]string{"malformed", "tampered", "cross-domain", "wrong-runtime", "wrong-session", "expired", "future"}).Draw(rt, "kind")
		host := defaultHost()
		token := valid
		requestSession := "s1"
		switch kind {
		case "malformed":
			token = rapid.String().Draw(rt, "token")
			if token == valid {
				rt.Skip("random string equals the valid ticket")
			}
		case "tampered":
			idx := rapid.IntRange(0, len(valid)-1).Draw(rt, "index")
			replacement := rapid.SampledFrom([]byte("0123456789abcdefxyz:")).Draw(rt, "replacement")
			mutated := []byte(valid)
			if mutated[idx] == replacement {
				replacement = '0'
				if mutated[idx] == replacement {
					replacement = '1'
				}
			}
			mutated[idx] = replacement
			token = string(mutated)
		case "cross-domain":
			a2a, err := A2ADigest("rt-1", "s1")
			if err != nil {
				rt.Fatalf("A2ADigest: %v", err)
			}
			token = "rt-1:1:2:0:" + a2a
		case "wrong-runtime":
			host.owns = false
		case "wrong-session":
			requestSession = rapid.SampledFrom([]string{"s2", "other-session", "s1-other"}).Draw(rt, "session")
		case "expired":
			delta := rapid.IntRange(1, 3600).Draw(rt, "delta")
			g.now = func() time.Time { return base.Add(TicketTTL + time.Duration(delta)*time.Second) }
		case "future":
			delta := rapid.IntRange(clockSkewSecond+1, 3600).Draw(rt, "delta")
			g.now = func() time.Time { return base.Add(-time.Duration(delta) * time.Second) }
		}
		h := host.host()
		out := g.Serve(context.Background(), NewIncoming("mcp.tools", requestSession, false, token, "", nil), h)
		if tools := out.(map[string]any)["tools"].([]proto.Tool); len(tools) != 0 {
			rt.Fatalf("%s ticket listed tools for session %q: %q", kind, requestSession, token)
		}
		call := g.Serve(context.Background(), NewIncoming("mcp.call", requestSession, false, token, permissionmodel.AgentBrowserToolMachines, json.RawMessage(`{}`)), h)
		if !call.(proto.ToolResult).IsError || len(host.calls) != 0 {
			rt.Fatalf("%s ticket reached the hub for session %q: %q", kind, requestSession, token)
		}
	})
}

func TestRapidAgentBrowserGateRevocationTransitions(t *testing.T) {
	g, _ := testSetup(t)
	if err := g.SetAllowedSites([]string{"https://example.com"}); err != nil {
		t.Fatal(err)
	}
	base := time.Unix(1_800_000_000, 0).UTC()
	g.now = func() time.Time { return base }
	type heldTicket struct {
		token string
		gen   uint64
	}
	var tickets []heldTicket
	rapid.Check(t, func(rt *rapid.T) {
		before, err := g.State()
		if err != nil {
			rt.Fatalf("state: %v", err)
		}
		op := rapid.SampledFrom([]string{"enable", "disable", "kill", "mint", "read"}).Draw(rt, "op")
		expectedEnabled := before.Enabled()
		expectedGen := before.RevocationGen()
		switch op {
		case "enable":
			if err := g.SetEnabled(true); err != nil {
				rt.Fatalf("enable: %v", err)
			}
			expectedEnabled = true
		case "disable":
			if err := g.SetEnabled(false); err != nil {
				rt.Fatalf("disable: %v", err)
			}
			if before.Enabled() {
				expectedGen++
			}
			expectedEnabled = false
		case "kill":
			if err := g.KillSwitch(); err != nil {
				rt.Fatalf("kill: %v", err)
			}
			expectedGen++
			expectedEnabled = false
		case "mint":
			out, mintErr := g.MintBrowserTicket("rt-1", false, json.RawMessage(`{"session_id":"s1"}`), func(string) error { return nil })
			if before.Enabled() {
				if mintErr != nil {
					rt.Fatalf("enabled gate refused mint: %v", mintErr)
				}
				token, _ := out["token"].(string)
				if token == "" {
					rt.Fatal("empty ticket")
				}
				tickets = append(tickets, heldTicket{token: token, gen: before.RevocationGen()})
			} else if mintErr == nil {
				rt.Fatal("disabled gate minted a ticket")
			}
		case "read":
		}
		after, err := g.State()
		if err != nil {
			rt.Fatalf("state after %s: %v", op, err)
		}
		if after.RevocationGen() < before.RevocationGen() {
			rt.Fatalf("revocation_gen decreased from %d to %d", before.RevocationGen(), after.RevocationGen())
		}
		if after.Enabled() != expectedEnabled || after.RevocationGen() != expectedGen {
			rt.Fatalf("after %s: state=(enabled=%v, gen=%d), want (enabled=%v, gen=%d)", op, after.Enabled(), after.RevocationGen(), expectedEnabled, expectedGen)
		}
		h := defaultHost()
		for _, held := range tickets {
			out := g.Serve(context.Background(), NewIncoming("mcp.tools", "s1", false, held.token, "", nil), h.host())
			tools := out.(map[string]any)["tools"].([]proto.Tool)
			accept := after.Enabled() && held.gen == after.RevocationGen()
			if accept && len(tools) != 4 {
				rt.Fatalf("live ticket gen %d refused while enabled at gen %d", held.gen, after.RevocationGen())
			}
			if !accept && len(tools) != 0 {
				rt.Fatalf("revoked ticket gen %d accepted while enabled=%v at gen %d", held.gen, after.Enabled(), after.RevocationGen())
			}
		}
	})
}

func TestAgentBrowserRunAndDownloadScopedSurface(t *testing.T) {
	g, _ := testSetup(t)
	enable(t, g)
	token := mint(t, g, "rt-1", "s1")
	h := defaultHost()
	host := h.host()

	runArgs := json.RawMessage(`{"machine":"mac","slot":"work","script":"return await page.title();","timeout_ms":120000}`)
	res := g.Serve(context.Background(), NewIncoming("mcp.call", "s1", false, token, permissionmodel.AgentBrowserToolRun, runArgs), host)
	if res.(proto.ToolResult).IsError || len(h.calls) != 1 {
		t.Fatalf("valid run = %+v calls=%d", res, len(h.calls))
	}
	meta := h.calls[0]
	if meta["action"] != permissionmodel.AgentBrowserActionRun || meta["machine"] != "mac" || meta["slot"] != "work" ||
		meta["script"] != "return await page.title();" || meta["timeout_ms"] != 120000 || meta["session_id"] != "s1" || meta["runtime_id"] != "rt-1" {
		t.Fatalf("run hub meta = %+v", meta)
	}
	h.calls = nil
	dlArgs := json.RawMessage(`{"machine":"mac","slot":"work","filename":"report.pdf"}`)
	res = g.Serve(context.Background(), NewIncoming("mcp.call", "s1", false, token, permissionmodel.AgentBrowserToolFetchDownload, dlArgs), host)
	if res.(proto.ToolResult).IsError || len(h.calls) != 1 {
		t.Fatalf("valid download = %+v calls=%d", res, len(h.calls))
	}
	meta = h.calls[0]
	if meta["action"] != permissionmodel.AgentBrowserActionDownload || meta["machine"] != "mac" || meta["slot"] != "work" || meta["filename"] != "report.pdf" {
		t.Fatalf("download hub meta = %+v", meta)
	}
	h.calls = nil

	for _, args := range []string{
		`{"machine":"mac"}`,
		`{"machine":"mac","script":"   "}`,
		`{"machine":"mac","script":"return 1;","timeout_ms":120001}`,
		`{"machine":"mac","script":"return 1;","timeout_ms":-1}`,
		`{"machine":"mac","script":"return 1;","session":"persona-x"}`,
		`{"machine":"mac","script":"return 1;","cdp":"Target.getTargets"}`,
		`{"machine":"mac","script":"return 1;","unknown":true}`,
		`{"machine":"mac","script":"await page.fill('@1', {secret:'op://vault/item'})"}`,
		`{"machine":"mac","script":"return document.cookie"}`,
		`{"machine":"mac","script":"return await page.cdp('Target.getTargets')"}`,
		`{"machine":"mac","script":"await page.goto('http://example.com')"}`,
		`{"machine":"mac","script":"return 1;","slot":"UPPER"}`,
		`{"machine":""}`,
		`{"machine":"mac","script":"` + strings.Repeat("a", 64<<10+1) + `"}`,
	} {
		res := g.Serve(context.Background(), NewIncoming("mcp.call", "s1", false, token, permissionmodel.AgentBrowserToolRun, json.RawMessage(args)), host)
		if !res.(proto.ToolResult).IsError || len(h.calls) != 0 {
			t.Fatalf("run args %s accepted: %+v calls=%d", args, res, len(h.calls))
		}
	}
	for _, args := range []string{
		`{"machine":"mac"}`,
		`{"machine":"mac","filename":""}`,
		`{"machine":"mac","filename":"."}`,
		`{"machine":"mac","filename":".."}`,
		`{"machine":"mac","filename":"../secret"}`,
		`{"machine":"mac","filename":"a/b"}`,
		`{"machine":"mac","filename":"a\\b"}`,
		`{"machine":"mac","filename":"a\u0000b"}`,
		`{"machine":"mac","filename":"a\nb"}`,
		`{"machine":"mac","filename":"report.pdf","session":"persona-x"}`,
		`{"machine":"mac","filename":"report.pdf","unknown":true}`,
		`{"machine":"mac","filename":"report.pdf","slot":"UPPER"}`,
		`{"filename":"report.pdf"}`,
	} {
		res := g.Serve(context.Background(), NewIncoming("mcp.call", "s1", false, token, permissionmodel.AgentBrowserToolFetchDownload, json.RawMessage(args)), host)
		if !res.(proto.ToolResult).IsError || len(h.calls) != 0 {
			t.Fatalf("download args %s accepted: %+v calls=%d", args, res, len(h.calls))
		}
	}
	for _, name := range []string{
		"agent.browser.secret_fill", "agent.browser.policy_change", "agent_browser_secret_fill",
		"agent_browser_cookie_access", "browser.cookies.list", "cdp.send",
	} {
		res := g.Serve(context.Background(), NewIncoming("mcp.call", "s1", false, token, name, json.RawMessage(`{}`)), host)
		if !res.(proto.ToolResult).IsError || len(h.calls) != 0 {
			t.Fatalf("tool %s accepted: %+v calls=%d", name, res, len(h.calls))
		}
	}
}

type revokeRecorder struct {
	events []revocation
	err    error
}

func (r *revokeRecorder) record(_ context.Context, reason, sessionID, runtimeID, machine string, taskSpaces []string) error {
	r.events = append(r.events, revocation{reason: reason, sessionID: sessionID, runtimeID: runtimeID, machine: machine, taskSpaces: taskSpaces})
	return r.err
}

func TestAgentBrowserActiveTaskSpaceCleanupOnRevocation(t *testing.T) {
	g, _ := testSetup(t)
	enable(t, g)
	rec := &revokeRecorder{}
	g.SetRevoker(rec.record)
	token := mint(t, g, "rt-1", "s1")
	h := defaultHost()
	host := h.host()
	// Track two task spaces via look and run calls.
	if res := g.Serve(context.Background(), NewIncoming("mcp.call", "s1", false, token, permissionmodel.AgentBrowserToolLook, json.RawMessage(`{"machine":"mac","slot":"main"}`)), host); res.(proto.ToolResult).IsError {
		t.Fatalf("look failed: %+v", res)
	}
	if res := g.Serve(context.Background(), NewIncoming("mcp.call", "s1", false, token, permissionmodel.AgentBrowserToolRun, json.RawMessage(`{"machine":"mac","slot":"work","script":"return 1;"}`)), host); res.(proto.ToolResult).IsError {
		t.Fatalf("run failed: %+v", res)
	}
	mainSpace := TaskSpaceName("s1", "main")
	workSpace := TaskSpaceName("s1", "work")
	// Superset allowlist change is not a downgrade.
	before, _ := g.State()
	if err := g.SetAllowedSites([]string{"https://example.com", "https://b.example.com"}); err != nil {
		t.Fatal(err)
	}
	after, _ := g.State()
	if after.RevocationGen() != before.RevocationGen() || len(rec.events) != 0 {
		t.Fatalf("superset allowlist bumped gen or revoked: %+v events=%+v", after, rec.events)
	}
	// Policy downgrade bumps gen and closes active spaces.
	if err := g.SetAllowedSites([]string{"https://example.com"}); err != nil {
		t.Fatal(err)
	}
	after, _ = g.State()
	if after.RevocationGen() != before.RevocationGen()+1 {
		t.Fatalf("downgrade gen = %d, want %d", after.RevocationGen(), before.RevocationGen()+1)
	}
	if len(rec.events) != 1 || rec.events[0].reason != RevokeReasonPolicyDowngrade || len(rec.events[0].taskSpaces) != 2 ||
		!slices.Contains(rec.events[0].taskSpaces, mainSpace) || !slices.Contains(rec.events[0].taskSpaces, workSpace) {
		t.Fatalf("downgrade revocation = %+v", rec.events)
	}
	// Old ticket is dead after downgrade.
	if out := g.Serve(context.Background(), NewIncoming("mcp.tools", "s1", false, token, "", nil), host); len(out.(map[string]any)["tools"].([]proto.Tool)) != 0 {
		t.Fatal("ticket survived policy downgrade")
	}
	// Gate off also bumps gen and closes newly tracked spaces.
	rec.events = nil
	fresh := mint(t, g, "rt-1", "s1")
	if res := g.Serve(context.Background(), NewIncoming("mcp.call", "s1", false, fresh, permissionmodel.AgentBrowserToolLook, json.RawMessage(`{"machine":"mac","slot":"main"}`)), host); res.(proto.ToolResult).IsError {
		t.Fatalf("fresh look failed: %+v", res)
	}
	gen := after.RevocationGen()
	if err := g.SetEnabled(false); err != nil {
		t.Fatal(err)
	}
	st, _ := g.State()
	if st.Enabled() || st.RevocationGen() != gen+1 || len(rec.events) != 1 || rec.events[0].reason != RevokeReasonGateOff || len(rec.events[0].taskSpaces) != 1 {
		t.Fatalf("gate off state=%+v events=%+v", st, rec.events)
	}
	// Kill switch bumps gen and closes active spaces.
	if err := g.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	rec.events = nil
	fresh = mint(t, g, "rt-1", "s1")
	if res := g.Serve(context.Background(), NewIncoming("mcp.call", "s1", false, fresh, permissionmodel.AgentBrowserToolRun, json.RawMessage(`{"machine":"mac","slot":"main","script":"return 1;"}`)), host); res.(proto.ToolResult).IsError {
		t.Fatalf("fresh run failed: %+v", res)
	}
	beforeKill, _ := g.State()
	if err := g.KillSwitch(); err != nil {
		t.Fatal(err)
	}
	st, _ = g.State()
	if st.Enabled() || st.RevocationGen() != beforeKill.RevocationGen()+1 || len(rec.events) != 1 || rec.events[0].reason != RevokeReasonKillSwitch || len(rec.events[0].taskSpaces) != 1 {
		t.Fatalf("kill switch state=%+v events=%+v", st, rec.events)
	}
	// Session and machine revocation filters close only matching active spaces and persist the bumped generation.
	if err := g.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	rec.events = nil
	fresh = mint(t, g, "rt-1", "s1")
	if res := g.Serve(context.Background(), NewIncoming("mcp.call", "s1", false, fresh, permissionmodel.AgentBrowserToolLook, json.RawMessage(`{"machine":"mac","slot":"main"}`)), host); res.(proto.ToolResult).IsError {
		t.Fatalf("session look failed: %+v", res)
	}
	beforeSession, _ := g.State()
	if err := g.RevokeSession(context.Background(), "s1", ""); err != nil {
		t.Fatal(err)
	}
	st, _ = g.State()
	if st.RevocationGen() != beforeSession.RevocationGen()+1 || len(rec.events) != 1 || rec.events[0].reason != RevokeReasonSessionClosed || rec.events[0].sessionID != "s1" || len(rec.events[0].taskSpaces) != 1 {
		t.Fatalf("session revoke state=%+v events=%+v", st, rec.events)
	}
	rec.events = nil
	fresh = mint(t, g, "rt-1", "s1")
	if res := g.Serve(context.Background(), NewIncoming("mcp.call", "s1", false, fresh, permissionmodel.AgentBrowserToolLook, json.RawMessage(`{"machine":"mac","slot":"main"}`)), host); res.(proto.ToolResult).IsError {
		t.Fatalf("machine look failed: %+v", res)
	}
	beforeMachine, _ := g.State()
	if err := g.RevokeMachine(context.Background(), "mac", ""); err != nil {
		t.Fatal(err)
	}
	st, _ = g.State()
	if st.RevocationGen() != beforeMachine.RevocationGen()+1 || len(rec.events) != 1 || rec.events[0].reason != RevokeReasonMachineDisabled || rec.events[0].machine != "mac" || len(rec.events[0].taskSpaces) != 1 {
		t.Fatalf("machine revoke state=%+v events=%+v", st, rec.events)
	}
	// Tracked spaces are gone after revocation.
	if g.hasActiveSession("s1") {
		t.Fatal("active spaces remained after revocations")
	}
	// Revoker errors propagate while local revocation still applied.
	stNow, _ := g.State()
	if !g.trackActive("s1", "rt-1", "mac", "main", stNow.RevocationGen()) {
		t.Fatal("could not seed active space for revoker error test")
	}
	rec.err = errors.New("hub unavailable")
	if err := g.KillSwitch(); err == nil {
		t.Fatal("revoker error swallowed")
	}
	if st, _ := g.State(); st.Enabled() {
		t.Fatal("kill switch did not apply on revoker error")
	}
}

func TestAgentBrowserClosedSessionRevokesAndBumpsGeneration(t *testing.T) {
	g, _ := testSetup(t)
	enable(t, g)
	rec := &revokeRecorder{}
	g.SetRevoker(rec.record)
	token := mint(t, g, "rt-1", "s1")
	h := defaultHost()
	host := h.host()
	if res := g.Serve(context.Background(), NewIncoming("mcp.call", "s1", false, token, permissionmodel.AgentBrowserToolLook, json.RawMessage(`{"machine":"mac","slot":"main"}`)), host); res.(proto.ToolResult).IsError {
		t.Fatalf("look failed: %+v", res)
	}
	beforeClosed, _ := g.State()
	closedHost := defaultHost()
	closedHost.known = false
	closedHost.owns = false
	res := g.Serve(context.Background(), NewIncoming("mcp.call", "s1", false, token, permissionmodel.AgentBrowserToolLook, json.RawMessage(`{"machine":"mac","slot":"main"}`)), closedHost.host())
	if !res.(proto.ToolResult).IsError {
		t.Fatal("closed session call accepted")
	}
	st, _ := g.State()
	if st.RevocationGen() != beforeClosed.RevocationGen()+1 {
		t.Fatalf("closed session gen = %d, want %d", st.RevocationGen(), beforeClosed.RevocationGen()+1)
	}
	if len(rec.events) != 1 || rec.events[0].reason != RevokeReasonSessionClosed || rec.events[0].sessionID != "s1" || len(rec.events[0].taskSpaces) != 1 {
		t.Fatalf("closed session revoke = %+v", rec.events)
	}
}

func TestRapidAgentBrowserGateRevocationAndActiveCleanup(t *testing.T) {
	g, _ := testSetup(t)
	if err := g.SetAllowedSites([]string{"https://example.com", "https://b.example.com"}); err != nil {
		t.Fatal(err)
	}
	base := time.Unix(1_800_000_000, 0).UTC()
	g.now = func() time.Time { return base }
	var recMu sync.Mutex
	rec := &revokeRecorder{}
	g.SetRevoker(func(ctx context.Context, reason, sessionID, runtimeID, machine string, taskSpaces []string) error {
		recMu.Lock()
		defer recMu.Unlock()
		return rec.record(ctx, reason, sessionID, runtimeID, machine, taskSpaces)
	})
	rapid.Check(t, func(rt *rapid.T) {
		g.now = func() time.Time { return base }
		before, err := g.State()
		if err != nil {
			rt.Fatalf("state: %v", err)
		}
		op := rapid.SampledFrom([]string{"enable", "disable", "kill", "widen", "downgrade", "track", "revoke_session", "revoke_machine"}).Draw(rt, "op")
		switch op {
		case "enable":
			if err := g.SetEnabled(true); err != nil {
				rt.Fatalf("enable: %v", err)
			}
		case "disable":
			if err := g.SetEnabled(false); err != nil {
				rt.Fatalf("disable: %v", err)
			}
		case "kill":
			if err := g.KillSwitch(); err != nil {
				rt.Fatalf("kill: %v", err)
			}
		case "widen":
			if err := g.SetAllowedSites([]string{"https://example.com", "https://b.example.com", "https://c.example.com"}); err != nil {
				rt.Fatalf("widen: %v", err)
			}
		case "downgrade":
			if err := g.SetAllowedSites([]string{"https://example.com"}); err != nil {
				rt.Fatalf("downgrade: %v", err)
			}
		case "track":
			if before.Enabled() {
				out, mintErr := g.MintBrowserTicket("rt-1", false, json.RawMessage(`{"session_id":"s1"}`), func(string) error { return nil })
				if mintErr != nil {
					rt.Fatalf("mint: %v", mintErr)
				}
				token, _ := out["token"].(string)
				h := defaultHost()
				_ = g.Serve(context.Background(), NewIncoming("mcp.call", "s1", false, token, permissionmodel.AgentBrowserToolLook, json.RawMessage(`{"machine":"mac","slot":"main"}`)), h.host())
			}
		case "revoke_session":
			if err := g.RevokeSession(context.Background(), "s1", ""); err != nil {
				rt.Fatalf("revoke session: %v", err)
			}
		case "revoke_machine":
			if err := g.RevokeMachine(context.Background(), "mac", ""); err != nil {
				rt.Fatalf("revoke machine: %v", err)
			}
		}
		after, err := g.State()
		if err != nil {
			rt.Fatalf("state after %s: %v", op, err)
		}
		if after.RevocationGen() < before.RevocationGen() {
			rt.Fatalf("revocation_gen decreased from %d to %d", before.RevocationGen(), after.RevocationGen())
		}
		if !after.Enabled() && g.hasActiveSession("s1") {
			rt.Fatalf("disabled gate retained active task spaces after %s", op)
		}
	})
}

func TestAgentBrowserGateRevocationConcurrent(t *testing.T) {
	g, _ := testSetup(t)
	enable(t, g)
	var mu sync.Mutex
	seen := map[string]int{}
	g.SetRevoker(func(_ context.Context, reason, _, _, _ string, _ []string) error {
		mu.Lock()
		seen[reason]++
		mu.Unlock()
		return nil
	})
	token := mint(t, g, "rt-1", "s1")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			h := defaultHost()
			for j := 0; j < 20; j++ {
				_ = g.Serve(context.Background(), NewIncoming("mcp.call", "s1", false, token, permissionmodel.AgentBrowserToolLook, json.RawMessage(`{"machine":"mac","slot":"main"}`)), h.host())
				switch (i + j) % 4 {
				case 0:
					_ = g.SetAllowedSites([]string{"https://example.com"})
				case 1:
					_ = g.SetAllowedSites([]string{"https://example.com", "https://b.example.com"})
				case 2:
					_ = g.RevokeSession(context.Background(), "s1", "")
				case 3:
					_ = g.RevokeMachine(context.Background(), "mac", "")
				}
				_, _ = g.State()
			}
		}(i)
	}
	wg.Wait()
	stNow, err := g.State()
	if err != nil {
		t.Fatal(err)
	}
	if !g.trackActive("s1", "rt-1", "mac", "main", stNow.RevocationGen()) {
		t.Fatal("could not seed active space before final kill switch")
	}
	if err := g.KillSwitch(); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if seen[RevokeReasonKillSwitch] == 0 {
		t.Fatal("kill switch revoker not called under concurrency")
	}
	if g.hasActiveSession("s1") {
		t.Fatal("active task spaces remained after concurrent revocations")
	}
}

func TestAgentBrowserGateRevocationFencesTrackWindow(t *testing.T) {
	revocations := []struct {
		name string
		run  func(*Gate) error
	}{
		{"kill_switch", func(g *Gate) error { return g.KillSwitch() }},
		{"gate_off", func(g *Gate) error { return g.SetEnabled(false) }},
		{"policy_downgrade", func(g *Gate) error { return g.SetAllowedSites([]string{"https://other.example"}) }},
		{"session_closed", func(g *Gate) error { return g.RevokeSession(context.Background(), "s1", "") }},
		{"machine_disabled", func(g *Gate) error { return g.RevokeMachine(context.Background(), "mac", "") }},
	}
	for _, tc := range revocations {
		t.Run(tc.name, func(t *testing.T) {
			g, _ := testSetup(t)
			enable(t, g)
			token := mint(t, g, "rt-1", "s1")
			validationReached := make(chan struct{})
			revocationDone := make(chan struct{})
			hubCalls := 0
			host := NewHost(
				func(runtimeID, sessionID string) (bool, bool, bool, bool) {
					return runtimeID == "rt-1", false, true, true
				},
				nil,
				func(string) bool { return false },
				func(context.Context) error {
					close(validationReached)
					<-revocationDone
					return nil
				},
				nil,
				func(_ context.Context, _ map[string]any, out any) error {
					hubCalls++
					*(out.(*proto.ToolResult)) = proto.TextResult("ok", false)
					return nil
				},
			)
			done := make(chan any, 1)
			go func() {
				done <- g.Serve(context.Background(), NewIncoming("mcp.call", "s1", false, token, permissionmodel.AgentBrowserToolLook, json.RawMessage(`{"machine":"mac","slot":"main"}`)), host)
			}()
			<-validationReached
			if err := tc.run(g); err != nil {
				t.Fatalf("revocation %s: %v", tc.name, err)
			}
			if g.trackActive("s1", "rt-1", "mac", "main", 0) {
				t.Fatal("stale trackActive accepted after revocation")
			}
			close(revocationDone)
			out := <-done
			res, ok := out.(proto.ToolResult)
			if !ok || !res.IsError || !strings.Contains(res.Content[0].Text, "revoked") {
				t.Fatalf("racing request was not fenced: %+v", out)
			}
			if hubCalls != 0 {
				t.Fatalf("fenced request reached hub %d times", hubCalls)
			}
			if g.hasActiveSession("s1") {
				t.Fatal("fenced request left an active task space")
			}
		})
	}
}

func TestAgentBrowserGateRevocationFencesInFlightCallAndReclaims(t *testing.T) {
	for _, tc := range []struct {
		name string
		args json.RawMessage
		tool string
	}{
		{"look", json.RawMessage(`{"machine":"mac","slot":"main"}`), permissionmodel.AgentBrowserToolLook},
		{"run", json.RawMessage(`{"machine":"mac","slot":"main","script":"return 1;"}`), permissionmodel.AgentBrowserToolRun},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, _ := testSetup(t)
			enable(t, g)
			rec := &revokeRecorder{}
			g.SetRevoker(rec.record)
			token := mint(t, g, "rt-1", "s1")
			callEntered := make(chan struct{})
			releaseCall := make(chan struct{})
			hubCalls := 0
			host := NewHost(
				func(runtimeID, sessionID string) (bool, bool, bool, bool) {
					return runtimeID == "rt-1", false, true, true
				},
				nil,
				func(string) bool { return false },
				func(context.Context) error { return nil },
				nil,
				func(_ context.Context, _ map[string]any, out any) error {
					hubCalls++
					close(callEntered)
					<-releaseCall
					*(out.(*proto.ToolResult)) = proto.TextResult("ok", false)
					return nil
				},
			)
			done := make(chan any, 1)
			go func() {
				done <- g.Serve(context.Background(), NewIncoming("mcp.call", "s1", false, token, tc.tool, tc.args), host)
			}()
			<-callEntered
			if err := g.KillSwitch(); err != nil {
				t.Fatal(err)
			}
			close(releaseCall)
			out := <-done
			res, ok := out.(proto.ToolResult)
			if !ok || !res.IsError || !strings.Contains(res.Content[0].Text, "revoked") {
				t.Fatalf("in-flight call was not fenced: %+v", out)
			}
			if hubCalls != 1 {
				t.Fatalf("hub calls = %d, want 1", hubCalls)
			}
			if g.hasActiveSession("s1") {
				t.Fatal("in-flight call left an active task space")
			}
			taskSpace := TaskSpaceName("s1", "main")
			if len(rec.events) < 2 {
				t.Fatalf("revocation events = %+v, want in-flight reclaim notification", rec.events)
			}
			last := rec.events[len(rec.events)-1]
			if !slices.Contains(last.taskSpaces, taskSpace) {
				t.Fatalf("in-flight reclaim notification missing task space %q: %+v", taskSpace, last)
			}
		})
	}
}

func TestAgentBrowserGateRevocationWithoutActiveSpacesDoesNotNotifyUnscoped(t *testing.T) {
	g, _ := testSetup(t)
	enable(t, g)
	rec := &revokeRecorder{}
	g.SetRevoker(rec.record)
	// Policy downgrade, gate off and kill switch with no local active task spaces must only bump the
	// local generation; they must not send an unscoped revocation to the Hub that closes other computers.
	if err := g.SetAllowedSites([]string{"https://other.example"}); err != nil {
		t.Fatal(err)
	}
	if err := g.SetEnabled(false); err != nil {
		t.Fatal(err)
	}
	if err := g.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	if err := g.KillSwitch(); err != nil {
		t.Fatal(err)
	}
	if len(rec.events) != 0 {
		t.Fatalf("empty gate revocation notified the Hub with unscoped events: %+v", rec.events)
	}
	st, _ := g.State()
	if st.Enabled() || st.RevocationGen() != 3 {
		t.Fatalf("gate state after three revocations = %+v", st)
	}
}
