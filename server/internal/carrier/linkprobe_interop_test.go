package carrier_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/carrier"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub"
	"github.com/nwverse/persona/server/internal/hub/updateprogram/upgradetest"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

const probeOwnerToken = "link-probe-test-owner"

// TestLinkProbeInterop is the hub's side of android/linkprobe's LinkInteropTest: pair, online while unconfirmed, a call
// refused, drop, online again, revoke. The hub, its database and the carrier are real and on loopback. It runs only with
// LINKPROBE_PAIR_FILE, the file it writes the pairing link to (android/linkprobe/README.md "Interoperability").
func TestLinkProbeInterop(t *testing.T) {
	pairFile, database := os.Getenv("LINKPROBE_PAIR_FILE"), os.Getenv("PERSONA_TEST_DATABASE_URL")
	if pairFile == "" || database == "" {
		t.Skip("LINKPROBE_PAIR_FILE and PERSONA_TEST_DATABASE_URL are not both set: no Link Probe client to pair with")
	}
	h := startProbeHub(t, database)

	// A signed-in device adds the computer, so it waits to be confirmed. Nobody confirms it, as the README asks.
	var device struct {
		Token string `json:"token"`
	}
	h.do(t, probeOwnerToken, "POST", "/api/v1/auth/tokens", `{"name":"Test device"}`, &device)
	var pair struct {
		PairURL string `json:"pair_url"`
		Trust   string `json:"trust"`
	}
	h.do(t, device.Token, "POST", "/api/v1/auth/pair-codes", `{"add":{"id":"laptop","name":"laptop","os":"linux"}}`, &pair)
	if pair.Trust != "pending" {
		t.Fatalf("trust = %q, want pending", pair.Trust)
	}
	wire := startCuttableProxy(t, h.tls)
	if err := os.WriteFile(pairFile+".tmp", []byte(throughProxy(t, pair.PairURL, wire.port())), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(pairFile+".tmp", pairFile); err != nil {
		t.Fatal(err)
	}

	probeEventually(t, 5*time.Minute, "phone online", func() bool { return h.laptop(t).Online })
	m := h.laptop(t)
	if m.Link == nil || m.Trust != "pending" {
		t.Fatalf("online without a link, or confirmed: %+v", m)
	}
	t.Logf("online: hostname %q, trust %q", m.Hostname, m.Trust)
	status, body := h.send(t, probeOwnerToken, "GET", "/api/v1/machines/laptop/file?path=/etc/hosts", "")
	if status < 400 || !strings.Contains(body, "file.read") {
		t.Fatalf("file.read = %d %s, want the phone's refusal", status, body)
	}
	t.Logf("file.read refused: %d", status)

	since := m.Link.Since
	wire.cut(t)
	probeEventually(t, 30*time.Second, "phone online again", func() bool {
		n := h.laptop(t)
		return n.Online && n.Link != nil && !n.Link.Since.Equal(since)
	})
	t.Log("back online after the drop")

	var devices struct {
		Tokens []struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
		} `json:"tokens"`
	}
	h.do(t, probeOwnerToken, "GET", "/api/v1/auth/tokens", "", &devices)
	revoked := 0
	for _, d := range devices.Tokens {
		if d.Kind == "link" {
			h.do(t, probeOwnerToken, "DELETE", "/api/v1/auth/tokens/"+url.PathEscape(d.ID), "", nil)
			revoked++
		}
	}
	if revoked != 1 {
		t.Fatalf("revoked %d link credentials, want 1", revoked)
	}
	probeEventually(t, 10*time.Second, "phone offline", func() bool { return h.laptop(t).Link == nil })
	watch := time.NewTicker(50 * time.Millisecond)
	defer watch.Stop()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); <-watch.C {
		if h.laptop(t).Link != nil {
			t.Fatal("came back after revocation")
		}
	}
	t.Log("revoked and stayed away")
}

// probeHub is a running hub: its plain address and its TLS one, both on loopback.
type probeHub struct{ url, tls string }

func startProbeHub(t *testing.T, base string) *probeHub {
	t.Helper()
	dsn, _ := upgradetest.Database(t, base, db.HubSet)
	store, err := db.Open(t.Context(), dsn, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	const managerToken = "jb_link_probe_test"
	sum := sha256.Sum256([]byte(managerToken))
	err = store.SaveBusIdentity(t.Context(), db.BusIdentity{ID: assistantwire.AssistantID, Role: bus.RoleManager, Name: "carrier"}, hex.EncodeToString(sum[:]))
	store.Close()
	if err != nil {
		t.Fatal(err)
	}
	home, addr, tlsAddr := t.TempDir(), upgradetest.Address(t), upgradetest.Address(t)
	raw, err := json.Marshal(map[string]any{"listen": addr, "database_url": dsn, "token": probeOwnerToken, "public_url": "http://" + addr,
		"assistant": map[string]any{"external": true}, "machines": []any{}, "mesh": map[string]any{"discovery": false},
		"public": map[string]any{"tls_listen": tlsAddr, "advertise_ipv6": false, "advertise_lan": false}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "hub.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_HOME", home)
	t.Setenv("PERSONA_DATABASE_URL", "")
	t.Setenv("PERSONA_LISTEN", "")
	t.Setenv("PERSONA_PUBLIC_URL", "")
	h := &probeHub{url: "http://" + addr, tls: tlsAddr}
	runUntilCleanup(t, "hub", func(ctx context.Context) error { return hub.Run(ctx, update.Build{Version: "v0.0.0-test"}) })
	probeEventually(t, 60*time.Second, "the hub answers", func() bool {
		resp, err := http.Get(h.url + "/api/v1/health")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	options := carrier.Configure(h.url, managerToken, assistantwire.AssistantID).WithLogf(func(string, ...any) {})
	runUntilCleanup(t, "carrier", func(ctx context.Context) error { return carrier.Run(ctx, options) })
	return h
}

// runUntilCleanup runs a program until the test ends, and waits for it to stop.
func runUntilCleanup(t *testing.T, name string, run func(context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Errorf("the %s did not stop", name)
		}
	})
}

func (h *probeHub) send(t *testing.T, token, method, path, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, h.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header = http.Header{"Authorization": {"Bearer " + token}, "Content-Type": {"application/json"}, "X-Persona-Client": {"cli/dev"},
		"X-Persona-Client-Protocol": {strconv.Itoa(max(2, proto.MinClientProtocol))}, "X-Persona-Min-Hub-Protocol": {"1"},
		"X-Persona-App-Build": {strconv.Itoa(max(1, proto.MinAppBuild))}}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(raw)
}

// do is send for a call that must work; out, when not nil, is its answer.
func (h *probeHub) do(t *testing.T, token, method, path, body string, out any) {
	t.Helper()
	status, answer := h.send(t, token, method, path, body)
	if status != http.StatusOK {
		t.Fatalf("%s %s = %d %s", method, path, status, answer)
	}
	if out != nil {
		if err := json.NewDecoder(bytes.NewReader([]byte(answer))).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
}

// laptop is the paired computer as the apps see it; the zero value while the hub does not list it.
func (h *probeHub) laptop(t *testing.T) proto.Machine {
	t.Helper()
	var list struct {
		Machines []proto.Machine `json:"machines"`
	}
	h.do(t, probeOwnerToken, "GET", "/api/v1/machines", "", &list)
	for _, m := range list.Machines {
		if m.ID == "laptop" {
			return m
		}
	}
	return proto.Machine{}
}

func probeEventually(t *testing.T, within time.Duration, what string, ok func() bool) {
	t.Helper()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for deadline := time.Now().Add(within); !ok(); <-tick.C {
		if time.Now().After(deadline) {
			t.Fatalf("not within %s: %s", within, what)
		}
	}
}

// throughProxy is a pairing link whose hub is reached on port, with no other address to try.
func throughProxy(t *testing.T, link, port string) string {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	query := u.Query()
	if query.Get("fp") == "" || query.Get("tls") == "" {
		t.Fatal("the pairing link names no pinned TLS port")
	}
	query.Set("tls", port)
	query.Del("alt")
	u.RawQuery = query.Encode()
	return u.String()
}

// cuttableProxy forwards to a hub, and can cut every connection without a close frame, as a lost network does.
type cuttableProxy struct {
	listener net.Listener
	mu       sync.Mutex
	conns    map[net.Conn]struct{}
}

func startCuttableProxy(t *testing.T, target string) *cuttableProxy {
	t.Helper()
	listener, err := osproc.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &cuttableProxy{listener: listener, conns: map[net.Conn]struct{}{}}
	t.Cleanup(func() { _ = listener.Close(); p.closeAll() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", target)
			if err != nil {
				_ = client.Close()
				continue
			}
			p.mu.Lock()
			p.conns[client], p.conns[server] = struct{}{}, struct{}{}
			p.mu.Unlock()
			for _, pair := range [][2]net.Conn{{client, server}, {server, client}} {
				go func() {
					_, _ = io.Copy(pair[0], pair[1])
					_, _ = pair[0].Close(), pair[1].Close()
				}()
			}
		}
	}()
	return p
}

func (p *cuttableProxy) port() string {
	_, port, _ := net.SplitHostPort(p.listener.Addr().String())
	return port
}

func (p *cuttableProxy) closeAll() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := len(p.conns)
	for c := range p.conns {
		_ = c.Close()
	}
	clear(p.conns)
	return n
}

func (p *cuttableProxy) cut(t *testing.T) {
	t.Helper()
	if p.closeAll() == 0 {
		t.Fatal("no connection to cut")
	}
}
