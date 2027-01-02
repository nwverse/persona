package httpauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func serveConnector(t *testing.T, a *Admin, id, body string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/admin/machines/{id}/connector", a.HandleMachineConnector)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/machines/"+id+"/connector", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}

func writeTestHubJSON(t *testing.T, dir string, machines []map[string]any) {
	t.Helper()
	raw, err := json.MarshalIndent(map[string]any{"machines": machines, "future": true}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hub.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readTestHubMachine(t *testing.T, dir, id string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "hub.json"))
	if err != nil {
		t.Fatal(err)
	}
	var root struct {
		Machines []map[string]any `json:"machines"`
	}
	if err := json.Unmarshal(b, &root); err != nil {
		t.Fatal(err)
	}
	for _, m := range root.Machines {
		if m["id"] == id {
			return m
		}
	}
	t.Fatalf("machine %q not found in hub.json: %s", id, b)
	return nil
}

func TestHandleMachineConnectorProxyUpdate(t *testing.T) {
	const pairLink = "persona://connector?addr=192.0.2.30:18663&fp=f&code=c"

	t.Run("omit_proxy_keeps_existing_without_persisting", func(t *testing.T) {
		var pairedAddr, pairedProxy string
		editKeptCalled := false
		md := MachineDeps{
			KnownEntry: func(id string) *MachineEntry {
				return &MachineEntry{ID: id, Kind: KindService, Address: "192.0.2.30:18663", Proxy: "socks5://192.0.2.5:1080"}
			},
			PairConnector: func(_ context.Context, _, _, addr, proxyURL string) (string, string, error) {
				pairedAddr, pairedProxy = addr, proxyURL
				return addr, "1.2.3", nil
			},
			EditKept: func(context.Context, string, map[string]any) (bool, error) {
				editKeptCalled = true
				return true, nil
			},
		}
		a := &Admin{d: Deps{Dir: t.TempDir(), Machines: md}}

		w := serveConnector(t, a, "vke-node", `{"pair_link":"`+pairLink+`"}`)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body %s", w.Code, w.Body.String())
		}
		if pairedAddr != "192.0.2.30:18663" || pairedProxy != "socks5://192.0.2.5:1080" {
			t.Fatalf("paired = (%q, %q), want (192.0.2.30:18663, socks5://192.0.2.5:1080)", pairedAddr, pairedProxy)
		}
		if editKeptCalled {
			t.Fatal("EditKept must not be called when neither address nor proxy changed")
		}
		var resp map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp["ok"] != true || resp["address"] != "192.0.2.30:18663" || resp["proxy"] != "socks5://192.0.2.5:1080" || resp["restart_required"] != false {
			t.Fatalf("resp = %v", resp)
		}
	})

	t.Run("echoing_redacted_proxy_with_at_does_not_overwrite_kept_credentials", func(t *testing.T) {
		editKeptCalled := false
		md := MachineDeps{
			KnownEntry: func(id string) *MachineEntry {
				return &MachineEntry{ID: id, Kind: KindService, Address: "192.0.2.30:18663", Proxy: "http://ops@192.0.2.225:3128"}
			},
			PairConnector: func(_ context.Context, _, _, addr, _ string) (string, string, error) {
				return addr, "1.2.3", nil
			},
			EditKept: func(context.Context, string, map[string]any) (bool, error) {
				editKeptCalled = true
				return true, nil
			},
		}
		a := &Admin{d: Deps{Dir: t.TempDir(), Machines: md}}

		w := serveConnector(t, a, "vke-node", `{"pair_link":"`+pairLink+`","proxy":"http://ops@192.0.2.225:3128"}`)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body %s", w.Code, w.Body.String())
		}
		if editKeptCalled {
			t.Fatal("EditKept must not be called when submitted proxy equals mc.Proxy")
		}
	})

	t.Run("kept_sets_http_proxy_and_address_atomically_and_redacts_response", func(t *testing.T) {
		var pairedAddr, pairedProxy string
		var edited map[string]any
		md := MachineDeps{
			KnownEntry: func(id string) *MachineEntry {
				return &MachineEntry{ID: id, Kind: KindService, Address: "127.0.0.1:18683", Proxy: ""}
			},
			PairConnector: func(_ context.Context, _, _, addr, proxyURL string) (string, string, error) {
				pairedAddr, pairedProxy = addr, proxyURL
				return addr, "2.0.0", nil
			},
			EditKept: func(_ context.Context, id string, set map[string]any) (bool, error) {
				if id != "vke-node" {
					t.Fatalf("EditKept id = %q", id)
				}
				edited = set
				return true, nil
			},
		}
		a := &Admin{d: Deps{Dir: t.TempDir(), Machines: md}}

		w := serveConnector(t, a, "vke-node", `{"pair_link":"`+pairLink+`","address":"198.51.100.80:18683","proxy":"  http://ops:s3cret-pass@192.0.2.225:3128  "}`)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body %s", w.Code, w.Body.String())
		}
		if pairedAddr != "198.51.100.80:18683" || pairedProxy != "http://ops:s3cret-pass@192.0.2.225:3128" {
			t.Fatalf("paired = (%q, %q)", pairedAddr, pairedProxy)
		}
		if edited["address"] != "198.51.100.80:18683" || edited["proxy"] != "http://ops:s3cret-pass@192.0.2.225:3128" {
			t.Fatalf("EditKept set = %#v", edited)
		}
		if strings.Contains(w.Body.String(), "s3cret-pass") {
			t.Fatalf("response leaked proxy password: %s", w.Body.String())
		}
		var resp map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp["proxy"] != "http://ops@192.0.2.225:3128" || resp["restart_required"] != false {
			t.Fatalf("resp = %v", resp)
		}
	})

	t.Run("kept_sets_socks5_proxy_only", func(t *testing.T) {
		var edited map[string]any
		md := MachineDeps{
			KnownEntry: func(id string) *MachineEntry {
				return &MachineEntry{ID: id, Kind: KindService, Address: "192.0.2.30:18663"}
			},
			PairConnector: func(_ context.Context, _, _, addr, proxyURL string) (string, string, error) {
				if proxyURL != "socks5://192.0.2.5:1080" {
					t.Fatalf("PairConnector proxy = %q", proxyURL)
				}
				return addr, "2.0.0", nil
			},
			EditKept: func(_ context.Context, _ string, set map[string]any) (bool, error) {
				edited = set
				return true, nil
			},
		}
		a := &Admin{d: Deps{Dir: t.TempDir(), Machines: md}}

		w := serveConnector(t, a, "vke-node", `{"pair_link":"`+pairLink+`","proxy":"socks5://192.0.2.5:1080"}`)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body %s", w.Code, w.Body.String())
		}
		if len(edited) != 1 || edited["proxy"] != "socks5://192.0.2.5:1080" {
			t.Fatalf("EditKept set = %#v, want only proxy", edited)
		}
	})

	t.Run("kept_clears_proxy_with_empty_string", func(t *testing.T) {
		var pairedProxy string
		var edited map[string]any
		md := MachineDeps{
			KnownEntry: func(id string) *MachineEntry {
				return &MachineEntry{ID: id, Kind: KindService, Address: "192.0.2.30:18663", Proxy: "http://192.0.2.5:3128"}
			},
			PairConnector: func(_ context.Context, _, _, addr, proxyURL string) (string, string, error) {
				pairedProxy = proxyURL
				return addr, "2.0.0", nil
			},
			EditKept: func(_ context.Context, _ string, set map[string]any) (bool, error) {
				edited = set
				return true, nil
			},
		}
		a := &Admin{d: Deps{Dir: t.TempDir(), Machines: md}}

		w := serveConnector(t, a, "vke-node", `{"pair_link":"`+pairLink+`","proxy":""}`)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body %s", w.Code, w.Body.String())
		}
		if pairedProxy != "" {
			t.Fatalf("PairConnector proxy = %q, want empty", pairedProxy)
		}
		v, hasProxy := edited["proxy"]
		if !hasProxy || v != nil {
			t.Fatalf("EditKept proxy = (%v, %v), want (nil, true) to delete key", v, hasProxy)
		}
		var resp map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp["proxy"] != "" || resp["restart_required"] != false {
			t.Fatalf("resp = %v", resp)
		}
	})

	t.Run("hub_json_sets_address_and_proxy_and_clears_proxy_key", func(t *testing.T) {
		dir := t.TempDir()
		writeTestHubJSON(t, dir, []map[string]any{
			{"id": "vke-node", "kind": "service", "address": "127.0.0.1:18683", "extra": "keep-me"},
		})
		cur := &MachineEntry{ID: "vke-node", Kind: KindService, Address: "127.0.0.1:18683"}
		md := MachineDeps{
			KnownEntry: func(string) *MachineEntry { copyEntry := *cur; return &copyEntry },
			PairConnector: func(_ context.Context, _, _, addr, _ string) (string, string, error) {
				return addr, "2.1.0", nil
			},
			EditKept: func(context.Context, string, map[string]any) (bool, error) { return false, nil },
		}
		a := &Admin{d: Deps{Dir: dir, Machines: md}}

		// Set address + http proxy.
		w := serveConnector(t, a, "vke-node", `{"pair_link":"`+pairLink+`","address":"198.51.100.80:18683","proxy":"http://192.0.2.225:3128"}`)
		if w.Code != http.StatusOK {
			t.Fatalf("set status = %d; body %s", w.Code, w.Body.String())
		}
		var resp map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp["restart_required"] != true || resp["proxy"] != "http://192.0.2.225:3128" {
			t.Fatalf("set resp = %v", resp)
		}
		m := readTestHubMachine(t, dir, "vke-node")
		if m["address"] != "198.51.100.80:18683" || m["proxy"] != "http://192.0.2.225:3128" || m["extra"] != "keep-me" {
			t.Fatalf("hub.json after set = %#v", m)
		}

		// Clear proxy with "".
		cur.Address, cur.Proxy = "198.51.100.80:18683", "http://192.0.2.225:3128"
		w = serveConnector(t, a, "vke-node", `{"pair_link":"`+pairLink+`","proxy":"   "}`)
		if w.Code != http.StatusOK {
			t.Fatalf("clear status = %d; body %s", w.Code, w.Body.String())
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp["restart_required"] != true || resp["proxy"] != "" {
			t.Fatalf("clear resp = %v", resp)
		}
		m = readTestHubMachine(t, dir, "vke-node")
		if _, exists := m["proxy"]; exists {
			t.Fatalf("hub.json still has proxy key after clear: %#v", m)
		}
		if m["address"] != "198.51.100.80:18683" || m["extra"] != "keep-me" {
			t.Fatalf("hub.json after clear = %#v", m)
		}
	})

	t.Run("invalid_proxy_returns_400_without_calling_pair_or_mutating_config", func(t *testing.T) {
		dir := t.TempDir()
		writeTestHubJSON(t, dir, []map[string]any{
			{"id": "vke-node", "kind": "service", "address": "127.0.0.1:18683", "proxy": "socks5://192.0.2.5:1080"},
		})
		md := MachineDeps{
			KnownEntry: func(id string) *MachineEntry {
				return &MachineEntry{ID: id, Kind: KindService, Address: "127.0.0.1:18683", Proxy: "socks5://192.0.2.5:1080"}
			},
			PairConnector: func(context.Context, string, string, string, string) (string, string, error) {
				t.Fatal("PairConnector must not be called for invalid proxy")
				return "", "", nil
			},
			EditKept: func(context.Context, string, map[string]any) (bool, error) {
				t.Fatal("EditKept must not be called for invalid proxy")
				return false, nil
			},
		}
		a := &Admin{d: Deps{Dir: dir, Machines: md}}

		w := serveConnector(t, a, "vke-node", `{"pair_link":"`+pairLink+`","proxy":"https://ops:s3cret-bad@192.0.2.225:3128"}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400; body %s", w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "s3cret-bad") {
			t.Fatalf("400 error leaked proxy secret: %s", w.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body["code"] != "invalid_proxy" {
			t.Fatalf("code = %v, want invalid_proxy; body %s", body["code"], w.Body.String())
		}
		m := readTestHubMachine(t, dir, "vke-node")
		if m["proxy"] != "socks5://192.0.2.5:1080" {
			t.Fatalf("hub.json mutated on invalid proxy: %#v", m)
		}
	})

	t.Run("pair_failure_does_not_persist_or_leak_proxy_secret", func(t *testing.T) {
		dir := t.TempDir()
		writeTestHubJSON(t, dir, []map[string]any{
			{"id": "vke-node", "kind": "service", "address": "127.0.0.1:18683"},
		})
		md := MachineDeps{
			KnownEntry: func(id string) *MachineEntry {
				return &MachineEntry{ID: id, Kind: KindService, Address: "127.0.0.1:18683"}
			},
			PairConnector: func(context.Context, string, string, string, string) (string, string, error) {
				return "", "", errors.New("http proxy CONNECT refused: 407 Proxy Authentication Required")
			},
			EditKept: func(context.Context, string, map[string]any) (bool, error) {
				t.Fatal("EditKept must not be called when pairing fails")
				return false, nil
			},
		}
		a := &Admin{d: Deps{Dir: dir, Machines: md}}

		w := serveConnector(t, a, "vke-node", `{"pair_link":"`+pairLink+`","address":"198.51.100.80:18683","proxy":"http://ops:topsecret@192.0.2.225:3128"}`)
		if w.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502; body %s", w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "topsecret") {
			t.Fatalf("502 error leaked proxy secret: %s", w.Body.String())
		}
		m := readTestHubMachine(t, dir, "vke-node")
		if m["address"] != "127.0.0.1:18683" {
			t.Fatalf("hub.json address mutated on pair failure: %#v", m)
		}
		if _, exists := m["proxy"]; exists {
			t.Fatalf("hub.json proxy mutated on pair failure: %#v", m)
		}
	})
}
