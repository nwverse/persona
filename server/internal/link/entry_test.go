package link

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// entryHost is the public name the tests' entry hubs go by, as a hub names its members; the entry dialer connects it
// to the fake's local listener.
const entryHost = "entry.example.test"

// fakeEntry is a mesh member as an entry hub: over TLS of its own, it takes a CONNECT only for the hub's tunnel name
// and relays the bytes to the hub without reading them.
type fakeEntry struct {
	url      string // https://entry.example.test:<port>
	pin      string
	addr     string
	target   string       // the one CONNECT target it takes
	upstream atomic.Value // string: where its tunnels go (the hub)
	refuse   atomic.Int32 // a status to answer CONNECT with instead
	down     atomic.Bool  // not running: connections to it are refused
	dials    atomic.Int32 // TCP connections Link opened to it
	connects atomic.Int32 // tunnels it opened
	mu       sync.Mutex
	conns    []net.Conn
}

func newFakeEntry(t *testing.T, target, upstream string) *fakeEntry {
	t.Helper()
	e := &fakeEntry{target: target}
	e.upstream.Store(upstream)
	cert, _ := selfSigned(t, entryHost)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(e.serve))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	t.Cleanup(func() {
		srv.Close()
		e.drop()
	})
	e.addr = srv.Listener.Addr().String()
	_, port, _ := net.SplitHostPort(e.addr)
	e.url = "https://" + net.JoinHostPort(entryHost, port)
	sum := sha256.Sum256(cert.Leaf.RawSubjectPublicKeyInfo)
	e.pin = base64.RawURLEncoding.EncodeToString(sum[:])
	restore := UseDialerForTesting(func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != net.JoinHostPort(entryHost, port) {
			return (&net.Dialer{Timeout: dialTimeout}).DialContext(ctx, network, addr)
		}
		e.dials.Add(1)
		if e.down.Load() {
			return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
		}
		return (&net.Dialer{}).DialContext(ctx, network, e.addr)
	})
	t.Cleanup(restore)
	return e
}

func (e *fakeEntry) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect || r.Host != e.target {
		http.Error(w, "CONNECT target is not the primary hub", http.StatusForbidden)
		return
	}
	if code := e.refuse.Load(); code != 0 {
		http.Error(w, "refused", int(code))
		return
	}
	up, err := net.Dial("tcp", e.upstream.Load().(string))
	if err != nil {
		http.Error(w, "primary hub is unreachable", http.StatusServiceUnavailable)
		return
	}
	down, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		_ = up.Close()
		return
	}
	e.connects.Add(1)
	e.mu.Lock()
	e.conns = append(e.conns, up, down)
	e.mu.Unlock()
	_, _ = io.WriteString(down, "HTTP/1.1 200 Connection Established\r\n\r\n")
	go func() { _, _ = io.Copy(up, down); _ = up.Close() }()
	go func() { _, _ = io.Copy(down, up); _ = down.Close() }()
}

// drop ends every tunnel, as a restart of the entry hub does.
func (e *fakeEntry) drop() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, c := range e.conns {
		_ = c.Close()
	}
	e.conns = nil
}

// entryTestConfig is a pairing with hub only behind blocked (its direct address) and the hub's tunnel address on
// that port, with entry as its entry hub.
func entryTestConfig(hub *sshTestHub, blocked *gatedDirectListener, entry *fakeEntry) Config {
	port := portOf(blocked.url)
	return Config{Hub: "h1", Machine: "laptop", FP: hub.pin, Token: "jd_ssh",
		Endpoints: []Endpoint{{URL: blocked.url, Kind: "lan"}, {URL: "https://h1.persona.invalid:" + port, Kind: "name"}},
		Via:       []Entry{{URL: entry.url, FP: entry.pin}}}
}

func tunnelTarget(blocked *gatedDirectListener) string {
	return "h1.persona.invalid:" + portOf(blocked.url)
}

func TestPairLinkCarriesTheEntryHubs(t *testing.T) {
	raw := "persona://link?" + url.Values{
		"url": {"http://192.0.2.10:18660"}, "tls": {"18662"}, "fp": {"hubpin"}, "hub": {"H1"}, "token": {"jp_1"}, "machine": {"laptop"},
		"alt": {"https://h1.persona.invalid:18662"},
		"via": {"https://Entry.Example.com", "https://203.0.113.7:8443/", "http://plain.example.com", "https://user:pw@x.example.com",
			"https://entry.example.com", "https://h2.persona.invalid:443", "https://a.example.com", "https://b.example.com"},
		"via_fp": {"", "pin7"},
	}.Encode()
	_, c, err := parsePairLink(raw)
	requireNoError(t, err)
	want := []Entry{{URL: "https://entry.example.com"}, {URL: "https://203.0.113.7:8443", FP: "pin7"},
		{URL: "https://a.example.com"}, {URL: "https://b.example.com"}}
	requireThat(t, slices.Equal(c.Via, want), "via %+v", c.Via)
	requireEqual(t, entryTarget(&c), "https://h1.persona.invalid:18662")
	requireThat(t, slices.Equal(c.EntryHubs(), want), "usable %+v", c.EntryHubs())

	// A link from a hub without members names none; a hub without its own TLS has no tunnel address to reach.
	_, plain, err := parsePairLink("persona://link?" + url.Values{"url": {"http://192.0.2.10:18660"}, "tls": {"18662"}, "fp": {"hubpin"},
		"hub": {"h1"}, "token": {"jp_1"}}.Encode())
	requireNoError(t, err)
	requireThat(t, plain.Via == nil && plain.EntryHubs() == nil, "no via: %+v", plain.Via)
	unpinned := c
	unpinned.FP, unpinned.Trust = "", TrustSystem
	requireThat(t, unpinned.EntryHubs() == nil, "a hub checked by system CAs has no tunnel address: %+v", unpinned.EntryHubs())
	other := c
	other.Endpoints = []Endpoint{{URL: "https://h2.persona.invalid:18662"}}
	requireThat(t, other.EntryHubs() == nil, "another hub's tunnel address is not this hub's")
}

func TestEntryHubsComeAfterTheComputersOwnRoutes(t *testing.T) {
	entries := []Entry{{URL: "https://entry.example.com"}}
	tunnel := []Endpoint{{URL: "https://192.0.2.10:18662"}, {URL: "https://h1.persona.invalid:18662"}}
	for _, tc := range []struct {
		name   string
		config Config
		proxy  bool
		last   string
		want   []string
	}{
		{"direct first", Config{}, false, "", []string{"", KindEntry}},
		{"the last route first", Config{}, false, KindEntry, []string{KindEntry, ""}},
		{"after an environment proxy", Config{}, true, "", []string{"", KindProxy, KindEntry}},
		{"ahead of an environment proxy when it worked last", Config{}, true, KindEntry, []string{KindEntry, "", KindProxy}},
		{"never ahead of a proxy set here", Config{Proxy: "http://proxy.example:8080"}, true, KindEntry, []string{"", KindProxy, KindEntry}},
		{"before SSH", Config{SSH: &SSH{Server: "s"}}, false, "", []string{"", KindEntry, KindSSH}},
		{"proxy first", Config{Proxy: "http://proxy.example:8080", ProxyFirst: true}, true, KindEntry, []string{KindProxy, "", KindEntry}},
		{"proxy only", Config{Proxy: "http://proxy.example:8080", ProxyAlways: true}, true, KindEntry, []string{KindProxy}},
		{"SSH only", Config{SSH: &SSH{Server: "s", Always: true}}, false, KindEntry, []string{KindSSH}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.config
			c.Hub, c.FP, c.Endpoints, c.Via = "h1", "pin", tunnel, entries
			got := routeOrder(&c, tc.proxy, tc.last)
			requireThat(t, slices.Equal(got, tc.want), "got %q, want %q", got, tc.want)
			c.Via = nil
			requireThat(t, !slices.Contains(routeOrder(&c, tc.proxy, tc.last), KindEntry), "an entry route without entry hubs")
		})
	}
}

// Given only its pairing link, a computer that cannot reach the hub pairs and links through the entry hub the link
// names, streams included, the hub's pin checked inside; a reconnect goes there at once.
func TestPairAndLinkThroughAnEntryHub(t *testing.T) {
	hub := newSSHTestHub(t, "")
	blocked := newGatedDirectListener(t, hub.target, false)
	entry := newFakeEntry(t, tunnelTarget(blocked), hub.target)
	node := newFakeNode(t)
	path := newConfigPath(t)
	rawLink := "persona://link?" + url.Values{
		"url": {"http://127.0.0.1:1"}, "tls": {portOf(blocked.url)}, "fp": {hub.pin}, "hub": {"h1"}, "token": {"jp_pair"},
		"machine": {"laptop"}, "alt": {"https://" + tunnelTarget(blocked)}, "via": {entry.url}, "via_fp": {entry.pin},
	}.Encode()
	c, err := Pair(context.Background(), rawLink, "", "", path)
	requireThat(t, err == nil, "pair: %v", err)
	requireThat(t, c.Token == "jd_ssh" && entry.connects.Load() == 1 && blocked.attempts.Load() > 0,
		"paired %+v (entry tunnels %d, direct attempts %d)", c, entry.connects.Load(), blocked.attempts.Load())
	saved, err := Load(path)
	requireNoError(t, err)
	requireThat(t, slices.Equal(saved.Via, []Entry{{URL: entry.url, FP: entry.pin}}) && saved.Proxy == "", "link.json %+v", saved)

	ch, _ := runLink(t, Options{Path: path, Target: node.path, PairCheck: 30 * time.Millisecond, DirectRetryEvery: time.Hour})
	st := waitFor(t, ch, inState("connected"))
	requireThat(t, st.Kind == KindEntry && st.Address == entry.url && st.Proxy == "", "status %+v", st)
	first := <-hub.links
	requireEqual(t, first.hello.Address, "https://"+tunnelTarget(blocked))
	checkProxyStream(t, hub, first.conn)
	requireThat(t, entry.connects.Load() == 3, "tunnels for pairing, the link and its stream: %d", entry.connects.Load())

	// The entry hub restarts: while it is away, the link says that is what fails; then it comes back through it.
	entry.down.Store(true)
	entry.drop()
	waitFor(t, ch, func(s Status) bool {
		return s.State == "waiting" && strings.Contains(s.Error, defaultText("link-errors.entry_unreachable"))
	})
	entry.down.Store(false)
	back := waitFor(t, ch, func(s Status) bool { return s.State == "connected" && s.Conn > st.Conn })
	requireThat(t, back.Kind == KindEntry && back.Address == entry.url, "after the restart: %+v", back)
	<-hub.links

	// What worked is remembered: the next dial goes to the entry hub first, the blocked direct address untried.
	saved, err = Load(path)
	requireNoError(t, err)
	memory := routeMemory{path: path, addresses: net.InterfaceAddrs, network: systemDirectNetwork}
	last := memory.beforeDial(saved)
	if hint := readRouteHint(path); hint.Kind != "" {
		requireEqual(t, last, KindEntry)
	} else {
		last = KindEntry // no usable local address here to bind a hint to: the run keeps it in memory only
	}
	attempts := blocked.attempts.Load()
	l, err := dialActive(context.Background(), saved, "", last, &memory)
	requireNoError(t, err)
	l.closeNow()
	requireThat(t, l.ep.Kind == KindEntry && blocked.attempts.Load() == attempts, "after an entry link: %+v (direct %d → %d)",
		l.ep, attempts, blocked.attempts.Load())
}

// While on an entry hub, Link keeps trying the hub directly; once it answers, the tunnel is left.
func TestEntryRouteSwitchesBackToDirect(t *testing.T) {
	hub := newSSHTestHub(t, "")
	blocked := newGatedDirectListener(t, hub.target, false)
	entry := newFakeEntry(t, tunnelTarget(blocked), hub.target)
	path := newConfigPath(t)
	saveTestConfig(t, path, entryTestConfig(hub, blocked, entry))
	ch, _ := runLink(t, Options{Path: path, PairCheck: 30 * time.Millisecond, DirectRetryEvery: 100 * time.Millisecond})
	st := waitFor(t, ch, inState("connected"))
	requireThat(t, st.Kind == KindEntry, "status %+v", st)
	overEntry := <-hub.links
	blocked.allowed.Store(true)
	back := waitFor(t, ch, func(s Status) bool { return s.State == "connected" && s.Kind != KindEntry })
	requireThat(t, back.Kind == "lan" && back.Address == blocked.url, "back direct: %+v", back)
	<-hub.links
	receiveWithin(t, overEntry.ended, 5*time.Second, "the link through the entry hub stayed open")
	_, err := os.Stat(RouteHintPath(path))
	requireThat(t, errors.Is(err, os.ErrNotExist), "the entry route is still remembered: %v", err)
}

// A hub that answers directly is reached directly: its entry hubs are never dialed.
func TestReachableHubNeedsNoEntryHub(t *testing.T) {
	hub := newSSHTestHub(t, "")
	direct := newGatedDirectListener(t, hub.target, true)
	entry := newFakeEntry(t, tunnelTarget(direct), hub.target)
	path := newConfigPath(t)
	rawLink := "persona://link?" + url.Values{
		"url": {"http://127.0.0.1:1"}, "tls": {portOf(direct.url)}, "fp": {hub.pin}, "hub": {"h1"}, "token": {"jp_pair"},
		"machine": {"laptop"}, "alt": {"https://" + tunnelTarget(direct)}, "via": {entry.url}, "via_fp": {entry.pin},
	}.Encode()
	_, err := Pair(context.Background(), rawLink, "", "", path)
	requireNoError(t, err)
	ch, _ := runLink(t, Options{Path: path, PairCheck: 30 * time.Millisecond, DirectRetryEvery: time.Hour})
	st := waitFor(t, ch, inState("connected"))
	requireThat(t, st.Kind == "lan" && st.Address == direct.url, "status %+v", st)
	<-hub.links
	requireThat(t, entry.dials.Load() == 0, "the entry hub was dialed %d times", entry.dials.Load())
}

// A proxy set on this computer keeps working as it did and wins: with proxy-only mode the entry hubs are never tried.
func TestExplicitProxyWinsOverEntryHubs(t *testing.T) {
	hub := newSSHTestHub(t, "")
	blocked := newGatedDirectListener(t, hub.target, false)
	entry := newFakeEntry(t, tunnelTarget(blocked), hub.target)
	proxy := newConnectProxy(t, hub.target, nil)
	cfg := entryTestConfig(hub, blocked, entry)
	cfg.Proxy, cfg.ProxyAlways = proxy.url, true
	l, err := dialActive(context.Background(), &cfg, "", KindEntry, nil)
	requireNoError(t, err)
	l.closeNow()
	requireThat(t, l.ep.Kind == KindProxy && entry.dials.Load() == 0 && proxy.connects.Load() == 1,
		"proxy only: %+v (entry dials %d, CONNECTs %d)", l.ep, entry.dials.Load(), proxy.connects.Load())

	// Without proxy-only mode the computer's proxy still goes before the entry hubs, even after one worked.
	cfg.ProxyAlways = false
	l, err = dialActive(context.Background(), &cfg, "", KindEntry, nil)
	requireNoError(t, err)
	l.closeNow()
	requireThat(t, l.ep.Kind == KindProxy && entry.dials.Load() == 0, "proxy before entry: %+v (entry dials %d)", l.ep, entry.dials.Load())

	// When the proxy fails, the entry hub is the next route.
	proxy.refuse.Store(http.StatusForbidden)
	l, err = dialActive(context.Background(), &cfg, "", "", nil)
	requireNoError(t, err)
	l.closeNow()
	requireThat(t, l.ep.Kind == KindEntry && entry.connects.Load() == 1, "entry after the proxy: %+v", l.ep)
}

// Each hop that fails is named in plain words: the entry hub itself, its limit, or the hub beyond it.
func TestEntryFailuresSayWhichHopFailed(t *testing.T) {
	hub := newSSHTestHub(t, "")
	blocked := newGatedDirectListener(t, hub.target, false)
	entry := newFakeEntry(t, tunnelTarget(blocked), hub.target)
	cfg := entryTestConfig(hub, blocked, entry)
	try := func(c Config) (string, error) {
		t.Helper()
		l, err := dialEntry(context.Background(), &c)
		requireThat(t, err != nil, "dialed %+v", l)
		requireThat(t, !errors.Is(err, errPin) && !errors.Is(err, errCredentialRefused), "a hop failure blames the hub: %v", err)
		text := summaryText(i18n.En, err)
		requireThat(t, strings.HasPrefix(text, i18n.T(i18n.En, "link-errors.kind_entry")+" "+entryHost+":"), "summary %q", text)
		return text, err
	}
	for _, tc := range []struct {
		name  string
		setup func(*Config)
		key   string
		args  i18n.Args
	}{
		{"offline", func(*Config) { entry.down.Store(true) }, "link-errors.entry_unreachable", nil},
		{"per-network limit", func(*Config) { entry.refuse.Store(http.StatusTooManyRequests) }, "link-errors.entry_busy", i18n.Args{"status": 429}},
		{"hub unreachable from it", func(*Config) { entry.refuse.Store(http.StatusServiceUnavailable) }, "link-errors.entry_no_hub", i18n.Args{"status": 503}},
		{"refused", func(*Config) { entry.refuse.Store(http.StatusForbidden) }, "link-errors.entry_rejected", i18n.Args{"status": 403}},
		{"another key", func(c *Config) { c.Via = []Entry{{URL: entry.url, FP: hub.pin}} }, "link-errors.entry_tls_failed", nil},
		{"untrusted without a pin", func(c *Config) { c.Via = []Entry{{URL: entry.url}} }, "link-errors.entry_tls_failed", nil},
		{"the hub is silent behind it", func(*Config) { entry.upstream.Store(strings.TrimPrefix(blocked.url, "https://")) },
			"link-errors.entry_hub_silent", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry.down.Store(false)
			entry.refuse.Store(0)
			entry.upstream.Store(hub.target)
			c := cfg
			tc.setup(&c)
			text, err := try(c)
			want := i18n.T(i18n.En, tc.key, tc.args)
			requireThat(t, strings.HasSuffix(text, want), "%q does not end with %q", text, want)
			// The status file keeps the canonical wording; another language reads it back the same as it says it.
			requireEqual(t, StatusErrorText(i18n.Ja, summary(err)), summaryText(i18n.Ja, err))
		})
	}

	// A wrong hub behind a willing entry hub is the hub's pin, as directly.
	other := newSSHTestHub(t, "")
	entry.down.Store(false)
	entry.refuse.Store(0)
	entry.upstream.Store(other.target)
	_, err := dialEntry(context.Background(), &cfg)
	requireThat(t, errors.Is(err, errPin), "a wrong hub through the entry hub: %v", err)
}

// The hub's endpoints updates add, change and remove entry hubs without pairing again; an older hub or manager
// that says nothing of them leaves them as they are, and the entry hub a link runs through stays while it does.
func TestEndpointsUpdateTheEntryHubs(t *testing.T) {
	path := newConfigPath(t)
	saveTestConfig(t, path, Config{Hub: "h1", Machine: "laptop", FP: "pin", Token: "jd_x",
		Endpoints: []Endpoint{{URL: "https://192.0.2.10:18662", Kind: "lan"}, {URL: "https://h1.persona.invalid:18662", Kind: "name"}}})
	c, err := Load(path)
	requireNoError(t, err)
	l := &link{again: make(chan struct{}, 1)}
	rep := &reporter{}
	o := Options{Path: path, Logf: func(string, ...any) {}}
	push := func(raw string) []Entry {
		t.Helper()
		var m Message
		requireNoError(t, json.Unmarshal([]byte(raw), &m))
		l.endpoints(m, c, o, rep)
		saved, err := Load(path)
		requireNoError(t, err)
		requireThat(t, slices.Equal(saved.Via, c.Via), "link.json %+v, running %+v", saved.Via, c.Via)
		return saved.Via
	}
	a, b := Entry{URL: "https://a.example.com", FP: "pa"}, Entry{URL: "https://b.example.com"}
	requireThat(t, slices.Equal(push(`{"type":"endpoints","via":[{"url":"https://a.example.com","fp":"pa"}]}`), []Entry{a}), "added")
	requireThat(t, slices.Equal(push(`{"type":"endpoints","endpoints":[{"url":"https://192.0.2.10:18662","kind":"lan"}]}`), []Entry{a}),
		"a list without via keeps them")
	requireThat(t, slices.Equal(push(`{"type":"endpoints","via":[{"url":"https://b.example.com"}]}`), []Entry{b}), "changed")
	requireThat(t, len(push(`{"type":"endpoints","via":[]}`)) == 0, "removed")

	// Connected through b, a list without b keeps it last until the link runs another way.
	push(`{"type":"endpoints","via":[{"url":"https://b.example.com"}]}`)
	l.entry = b.URL
	requireThat(t, slices.Equal(push(`{"type":"endpoints","via":[{"url":"https://a.example.com","fp":"pa"}]}`), []Entry{a, b}), "kept in use")
	l.entry = ""
	requireThat(t, slices.Equal(push(`{"type":"endpoints","via":[]}`), []Entry(nil)), "removed once off it")
}
