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
	"strings"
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
	if len(tools) != 2 || tools[0].Name != permissionmodel.AgentBrowserToolMachines || tools[1].Name != permissionmodel.AgentBrowserToolLook {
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
	if out := g.Serve(context.Background(), NewIncoming("mcp.tools", "s1", false, fresh, "", nil), h.host()); len(out.(map[string]any)["tools"].([]proto.Tool)) != 2 {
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
			if accept && len(tools) != 2 {
				rt.Fatalf("live ticket gen %d refused while enabled at gen %d", held.gen, after.RevocationGen())
			}
			if !accept && len(tools) != 0 {
				rt.Fatalf("revoked ticket gen %d accepted while enabled=%v at gen %d", held.gen, after.Enabled(), after.RevocationGen())
			}
		}
	})
}
