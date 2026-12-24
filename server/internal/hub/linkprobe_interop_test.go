package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"
)

// TestLinkProbeInterop is the hub's side of android/linkprobe's LinkInteropTest: pair, online, a call refused, drop,
// online again, revoke. It runs only with LINKPROBE_PAIR_FILE, the file it writes the pairing link to
// (android/linkprobe/README.md "Interoperability").
func TestLinkProbeInterop(t *testing.T) {
	path := os.Getenv("LINKPROBE_PAIR_FILE")
	if path == "" {
		t.Skip("LINKPROBE_PAIR_FILE is not set: no Link Probe client to pair with")
	}
	h, m, _ := newLinkHub(t)
	h.setPendingLocal("laptop", time.Now(), true) // never confirmed, as the README asks
	w := securityRequest(h.routes(), "POST", "/api/v1/auth/pair-codes", h.cfg.Token, `{"machine":"laptop"}`, "127.0.0.1:1", false)
	requireCode(t, w, http.StatusOK, "")
	var p pairCode
	_ = json.Unmarshal(w.Body.Bytes(), &p)
	if err := os.WriteFile(path+".tmp", []byte(p.PairURL), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		t.Fatal(err)
	}
	eventually(t, 120*time.Second, "phone online", func() bool { return m.snapshot().Online })
	s := m.snapshot()
	b, _ := json.Marshal(s)
	t.Logf("machine: %s", b)
	var out map[string]any
	if err := m.call(context.Background(), "ping", nil, &out); err != nil {
		t.Fatalf("ping: %v", err)
	}
	err := m.call(context.Background(), "file.read", map[string]any{"path": "/etc/hosts"}, &out)
	t.Logf("file.read: %v", err)
	if err == nil {
		t.Fatal("the phone answered file.read")
	}
	since := s.Link.Since
	h.disconnectLinksForTest(t)
	eventually(t, 20*time.Second, "phone online again", func() bool {
		n := m.snapshot()
		return n.Online && n.Link != nil && !n.Link.Since.Equal(since)
	})
	t.Log("back online after the drop")
	list, lerr := h.store.DeviceTokens(context.Background())
	if lerr != nil {
		t.Fatal(lerr)
	}
	for _, d := range list {
		if d.Kind == "link" {
			if _, err := h.store.RevokeDeviceToken(context.Background(), d.ID); err != nil {
				t.Fatal(err)
			}
			h.revoked(d.ID)
		}
	}
	eventually(t, 10*time.Second, "phone offline", func() bool { return m.snapshot().Link == nil })
	watch := time.NewTicker(50 * time.Millisecond)
	defer watch.Stop()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); <-watch.C {
		if m.snapshot().Online {
			t.Fatal("came back after revocation")
		}
	}
	t.Log("revoked and stayed away")
}

// disconnectLinksForTest cuts every link socket without a close frame, as a lost network does.
func (h *Hub) disconnectLinksForTest(t *testing.T) {
	h.relay.mu.Lock()
	defer h.relay.mu.Unlock()
	if len(h.relay.links) == 0 {
		t.Error("no link to cut")
	}
	for l := range h.relay.links {
		go l.conn.CloseNow()
	}
}
