package hub

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/proto"
)

// The entry hub's public name in these tests, as the center names it to computers; the computer's network connects
// it to the entry hub's TLS listener.
const entryHubName = "entry.example.test"

// computerNetwork is the network of a computer the tests pair: it reaches the entry hub under its public name, and
// the center only while centerOpen is set. Every TCP connection Link opens goes through it, counted by where it went.
type computerNetwork struct {
	entryName   string       // entry.example.test:<port>
	entryAddr   atomic.Value // string: the entry hub's TLS listener
	centerAddrs []string
	centerOpen  atomic.Bool
	entryDown   atomic.Bool
	entryDials  atomic.Int32
	centerDials atomic.Int32
}

func newComputerNetwork(t *testing.T, center, entry *realTunnelHub) *computerNetwork {
	t.Helper()
	_, port, _ := net.SplitHostPort(entry.tlsAddr)
	n := &computerNetwork{entryName: net.JoinHostPort(entryHubName, port),
		centerAddrs: []string{center.plainAddr, center.tlsAddr, "127.0.0.1:1"}}
	n.entryAddr.Store(entry.tlsAddr)
	t.Cleanup(link.UseDialerForTesting(n.dial))
	return n
}

func (n *computerNetwork) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 5 * time.Second}
	host, _, _ := net.SplitHostPort(addr)
	switch {
	case addr == n.entryName:
		n.entryDials.Add(1)
		if n.entryDown.Load() {
			return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
		}
		return d.DialContext(ctx, network, n.entryAddr.Load().(string))
	case slices.Contains(n.centerAddrs, addr):
		n.centerDials.Add(1)
		if n.centerOpen.Load() {
			return d.DialContext(ctx, network, addr)
		}
		return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.EHOSTUNREACH}
	case strings.HasSuffix(host, ".persona.invalid"):
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ENETUNREACH}
}

// advertiseEntryName makes the entry hub's public address its name, as a member on the internet has, and waits
// until the center has it in the entry hub's record.
func advertiseEntryName(t *testing.T, center, entry *realTunnelHub) string {
	t.Helper()
	port, _ := entry.h.tlsPin()
	entryURL := "https://" + net.JoinHostPort(entryHubName, strconv.Itoa(port))
	// Its loopback address stays too: no computer is given it (it is not public), and the center redials it with it.
	setEntryEndpoints(entry, Endpoint{URL: entryURL, Kind: "name", Port: port, Scheme: "https"},
		Endpoint{URL: "https://" + entry.tlsAddr, Kind: "lan", Port: port, Scheme: "https"})
	eventually(t, 15*time.Second, "the center has the entry hub's public name", func() bool {
		v := center.h.meshView()
		vh := v.hubs[entry.h.hubID()]
		return vh != nil && vh.reachable && vh.rec != nil && slices.Contains(vh.rec.Endpoints, entryURL)
	})
	return entryURL
}

func setEntryEndpoints(entry *realTunnelHub, eps ...Endpoint) {
	entry.h.public.mu.Lock()
	entry.h.public.endpoints = eps
	entry.h.public.mu.Unlock()
	entry.h.meshPublish(true)
}

// restartRealTunnelHub stops rh and starts it again on the same addresses, directory (its TLS key) and store.
func restartRealTunnelHub(t *testing.T, rh *realTunnelHub, opts realTunnelHubOpts) *realTunnelHub {
	t.Helper()
	rh.h.stopPeerLinks()
	rh.cancel()
	err := <-rh.serveDone
	rh.serveDone <- err // for its cleanup
	opts.dir, opts.listen, opts.tlsListen = rh.dir, rh.plainAddr, rh.tlsAddr
	return startRealTunnelHub(t, opts)
}

// linkComputer adds a computer to center and returns its pairing code.
func linkComputer(t *testing.T, center *realTunnelHub, id string) *pairCode {
	t.Helper()
	if err := center.h.addMachine(&MachineConfig{ID: id, Name: "Entry Mac", Kind: kindLink}, "admin"); err != nil {
		t.Fatalf("add %s: %v", id, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pc, err := center.h.newPairCode(ctx, id)
	if err != nil {
		t.Fatalf("pairing code for %s: %v", id, err)
	}
	return pc
}

// computerReader reads the center's view of its computers as a signed-in phone does.
func computerReader(t *testing.T, pg *db.DB, center *realTunnelHub) func(path string) (int, []byte) {
	t.Helper()
	token := "jd_" + randomHex(24)
	if err := pg.CreateDeviceToken(context.Background(), db.DeviceToken{ID: "dev_" + randomHex(6), Name: "Phone", Kind: "phone", Role: roleFull},
		hashToken(token)); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 15 * time.Second}
	return func(path string) (int, []byte) {
		req, err := http.NewRequest(http.MethodGet, "http://"+center.plainAddr+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(ManagerHeader, devicesOwner)
		resp, err := client.Do(req)
		if err != nil {
			return 0, nil
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}
}

// onlineWithSession: the center has the computer online as its own link computer, and lists its session (which it
// reads from the computer's node over a stream through the link).
func onlineWithSession(get func(string) (int, []byte), machineID, sessionID string) func() bool {
	return func() bool {
		code, b := get("/api/v1/machines")
		var out struct {
			Machines []proto.Machine `json:"machines"`
		}
		if code != http.StatusOK || json.Unmarshal(b, &out) != nil {
			return false
		}
		i := slices.IndexFunc(out.Machines, func(m proto.Machine) bool { return m.ID == machineID })
		if i < 0 || !out.Machines[i].Online || out.Machines[i].HubID != hubB || out.Machines[i].Route == nil || out.Machines[i].Route.Via != kindLink {
			return false
		}
		code, b = get("/api/v1/sessions")
		return code == http.StatusOK && strings.Contains(string(b), sessionID)
	}
}

// runComputerLink runs persona-link on path until the test ends: its statuses come on the channel, and last is the
// latest one.
func runComputerLink(t *testing.T, path, node string) (statuses chan link.Status, last func() link.Status) {
	t.Helper()
	statuses = make(chan link.Status, 512)
	var latest atomic.Value
	latest.Store(link.Status{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = link.Run(ctx, link.Options{Path: path, Target: node, Version: "test", PingEvery: 300 * time.Millisecond, PingTimeout: 2 * time.Second,
			PairCheck: 50 * time.Millisecond,
			Status: func(s link.Status) {
				latest.Store(s)
				select {
				case statuses <- s:
				default:
				}
			}})
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return statuses, func() link.Status { return latest.Load().(link.Status) }
}

// linkedToNode: the hub took the link and got through to the computer's node over it.
func linkedToNode(s link.Status) bool { return s.State == "connected" && s.Node == "online" }

func waitLinkStatus(t *testing.T, ch chan link.Status, what string, ok func(link.Status) bool) link.Status {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for {
		select {
		case s := <-ch:
			if ok(s) {
				return s
			}
		case <-ctx.Done():
			t.Fatalf("no status: %s", what)
		}
	}
}

func readLinkJSON(t *testing.T, path string) *link.Config {
	t.Helper()
	c, err := link.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// A computer whose network cannot reach the center joins it with nothing but the pairing link the center issued:
// it pairs, links and serves its sessions through the entry hub the link names, and comes back through it after the
// entry hub restarts. The entry hub only relays: the computer is the center's own link computer.
func TestComputerJoinsThroughTheEntryHubFromItsPairingLinkPostgres(t *testing.T) {
	pg := setupTestDB(t)
	primary := startRealTunnelHub(t, realTunnelHubOpts{id: hubB, name: "Primary", store: pg, unreachable: true})
	entryOpts := realTunnelHubOpts{id: hubA, name: "Entry", store: newMeshStore()}
	entry := startRealTunnelHub(t, entryOpts)
	startPostgresDevicesManager(t, primary, pg)
	pairPrimaryToEntry(t, primary, entry)
	entryURL := advertiseEntryName(t, primary, entry)
	network := newComputerNetwork(t, primary, entry)
	_, entryPin := entry.h.tlsPin()

	const machineID, sessionID = "mac-entry", "agy-e2000000-0000-4000-8000-000000000002"
	pc := linkComputer(t, primary, machineID)
	if !slices.Equal(pc.Via, []string{entryURL}) || !slices.Equal(pc.ViaFP, []string{entryPin}) {
		t.Fatalf("the computer's pairing code names via %v %v, want %s", pc.Via, pc.ViaFP, entryURL)
	}
	q := mustQuery(t, pc.PairURL)
	tunnelURL := primary.h.linkTunnelURL()
	if !slices.Contains(q["alt"], tunnelURL) || !slices.Equal(q["via"], []string{entryURL}) || !slices.Equal(q["via_fp"], []string{entryPin}) {
		t.Fatalf("pairing link %s", pc.PairURL)
	}

	node, _ := startFakeResidentNode(t, "uid-mac-entry", sessionID, "Entry Session", nil)
	path := filepath.Join(t.TempDir(), "link.json")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := link.Pair(ctx, pc.PairURL, "", "", path); err != nil {
		t.Fatalf("pairing with only the pairing link: %v", err)
	}
	saved := readLinkJSON(t, path)
	if saved.Proxy != "" || saved.ProxyAlways || !slices.Equal(saved.Via, []link.Entry{{URL: entryURL, FP: entryPin}}) {
		t.Fatalf("link.json after pairing: proxy %q always %v via %+v", saved.Proxy, saved.ProxyAlways, saved.Via)
	}
	if network.centerDials.Load() == 0 || network.entryDials.Load() == 0 {
		t.Fatalf("pairing tried the center %d times, the entry hub %d", network.centerDials.Load(), network.entryDials.Load())
	}

	statuses, _ := runComputerLink(t, path, node)
	first := waitLinkStatus(t, statuses, "linked through the entry hub", linkedToNode)
	if first.Kind != link.KindEntry || first.Address != entryURL || first.Proxy != "" {
		t.Fatalf("connected %+v", first)
	}
	get := computerReader(t, pg, primary)
	eventually(t, 30*time.Second, "the computer online on the center with its session", onlineWithSession(get, machineID, sessionID))

	// The entry hub restarts. The computer comes back through it, still with no direct route to the center.
	entry = restartRealTunnelHub(t, entry, entryOpts)
	network.entryAddr.Store(entry.tlsAddr)
	advertiseEntryName(t, primary, entry)
	back := waitLinkStatus(t, statuses, "back through the restarted entry hub", func(s link.Status) bool {
		return linkedToNode(s) && s.Conn != first.Conn
	})
	if back.Kind != link.KindEntry || back.Address != entryURL {
		t.Fatalf("after the restart %+v", back)
	}
	eventually(t, 30*time.Second, "the computer online again with its session", onlineWithSession(get, machineID, sessionID))
}

// A center the computer reaches directly is used directly, though its pairing link names an entry hub; the
// endpoints updates then remove, change and add the entry hub in link.json without pairing again.
func TestReachableCenterUsesNoTunnelAndEndpointsFollowTheEntryHubPostgres(t *testing.T) {
	pg := setupTestDB(t)
	primary := startRealTunnelHub(t, realTunnelHubOpts{id: hubB, name: "Primary", store: pg})
	entry := startRealTunnelHub(t, realTunnelHubOpts{id: hubA, name: "Entry", store: newMeshStore()})
	startPostgresDevicesManager(t, primary, pg)
	pairPrimaryToEntry(t, primary, entry)
	entryURL := advertiseEntryName(t, primary, entry)
	network := newComputerNetwork(t, primary, entry)
	network.centerOpen.Store(true)
	_, entryPin := entry.h.tlsPin()

	pc := linkComputer(t, primary, "mac-direct")
	if !slices.Equal(pc.Via, []string{entryURL}) {
		t.Fatalf("pairing code via %v", pc.Via)
	}
	node, _ := startFakeResidentNode(t, "uid-mac-direct", "agy-e3000000-0000-4000-8000-000000000003", "Direct Session", nil)
	path := filepath.Join(t.TempDir(), "link.json")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := link.Pair(ctx, pc.PairURL, "", "", path); err != nil {
		t.Fatal(err)
	}
	statuses, last := runComputerLink(t, path, node)
	st := waitLinkStatus(t, statuses, "linked", linkedToNode)
	if st.Kind == link.KindEntry || st.Kind == link.KindProxy || network.entryDials.Load() != 0 {
		t.Fatalf("a reachable center through a tunnel: %+v (entry dials %d)", st, network.entryDials.Load())
	}
	viaOf := func() []link.Entry { return readLinkJSON(t, path).Via }
	eventually(t, 15*time.Second, "link.json names the entry hub", func() bool {
		return slices.Equal(viaOf(), []link.Entry{{URL: entryURL, FP: entryPin}})
	})

	// The entry hub has no public address any more: the endpoints update removes it.
	port, _ := entry.h.tlsPin()
	setEntryEndpoints(entry, Endpoint{URL: "https://" + entry.tlsAddr, Kind: "lan", Port: port, Scheme: "https"})
	eventually(t, 15*time.Second, "the entry hub removed from link.json", func() bool { return len(viaOf()) == 0 })
	// It comes back under another name: the update adds it as it is now.
	other := "https://" + net.JoinHostPort("entry2.example.test", strconv.Itoa(port))
	setEntryEndpoints(entry, Endpoint{URL: other, Kind: "name", Port: port, Scheme: "https"})
	eventually(t, 15*time.Second, "the entry hub's new name in link.json", func() bool {
		return slices.Equal(viaOf(), []link.Entry{{URL: other, FP: entryPin}})
	})
	if now := last(); network.entryDials.Load() != 0 || !linkedToNode(now) || now.Conn != st.Conn {
		t.Fatalf("the link moved: %+v (entry dials %d)", now, network.entryDials.Load())
	}
}

// Through an entry hub that is offline, that refuses (its per-network limit included) or that cannot reach the
// center, pairing fails saying which hop failed.
func TestEntryHubFailuresSayWhichHopFailed(t *testing.T) {
	primary := startRealTunnelHub(t, realTunnelHubOpts{id: hubB, name: "Primary", store: newMeshStore(), unreachable: true})
	entry := startRealTunnelHub(t, realTunnelHubOpts{id: hubA, name: "Entry", store: newMeshStore()})
	pairPrimaryToEntry(t, primary, entry)
	advertiseEntryName(t, primary, entry)
	network := newComputerNetwork(t, primary, entry)
	entryHop := "https://" + network.entryName // each line of the error says which route it is about
	// Issued while the entry hub is online and linked: its pairing link names it.
	cut := linkComputer(t, primary, "mac-cut")
	if len(cut.Via) != 1 {
		t.Fatalf("pairing code via %v", cut.Via)
	}

	pairFails := func(id, key string, args i18n.Args) {
		t.Helper()
		pc := linkComputer(t, primary, id)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, err := link.Pair(ctx, pc.PairURL, "", "", filepath.Join(t.TempDir(), "link.json"))
		if err == nil {
			t.Fatalf("%s paired", id)
		}
		text := link.ErrorText(i18n.Default, err)
		if want := entryHop + ": " + i18n.T(i18n.Default, key, args); !strings.Contains(text, want) {
			t.Fatalf("%s: %q does not say %q", id, text, want)
		}
	}

	// Offline.
	network.entryDown.Store(true)
	pairFails("mac-offline", "link-errors.entry_unreachable", nil)
	network.entryDown.Store(false)

	// The entry hub's limit of tunnels from one client address is as it was: four, then 429.
	centerPort, _ := primary.h.tlsPin()
	target := linkTunnelAuthority(primary.h.hubID(), centerPort)
	entryTLS := &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}} // a raw client; Link pins it
	var held []net.Conn
	for range maxLinkTunnelsPerIP {
		status, conn, _ := sendRawConnect(t, entry.tlsAddr, entryTLS, target, target)
		if status != http.StatusOK {
			t.Fatalf("tunnel %d: %d", len(held)+1, status)
		}
		held = append(held, conn)
	}
	if status, conn, _ := sendRawConnect(t, entry.tlsAddr, entryTLS, target, target); status != http.StatusTooManyRequests {
		t.Fatalf("over the limit: %d", status)
	} else {
		_ = conn.Close()
	}
	pairFails("mac-busy", "link-errors.entry_busy", i18n.Args{"status": http.StatusTooManyRequests})
	for _, c := range held {
		_ = c.Close()
	}

	// Refusing a target that is not its center.
	if status, conn, _ := sendRawConnect(t, entry.tlsAddr, entryTLS, "elsewhere.persona.invalid:443", "elsewhere.persona.invalid:443"); status != http.StatusForbidden {
		t.Fatalf("another target: %d", status)
	} else {
		_ = conn.Close()
	}

	// Online, but without its link to the center.
	primary.h.stopPeerLinks()
	eventually(t, 15*time.Second, "the entry hub lost the center", func() bool { return entry.h.peerLinkTo(primary.h.hubID()) == nil })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := link.Pair(ctx, cut.PairURL, "", "", filepath.Join(t.TempDir(), "link.json"))
	text := link.ErrorText(i18n.Default, err)
	if want := entryHop + ": " + i18n.T(i18n.Default, "link-errors.entry_no_hub", i18n.Args{"status": http.StatusServiceUnavailable}); err == nil || !strings.Contains(text, want) {
		t.Fatalf("cut off from the center: %q does not say %q", text, want)
	}
}

func mustQuery(t *testing.T, raw string) url.Values {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query()
}
