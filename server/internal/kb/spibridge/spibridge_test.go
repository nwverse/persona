package spibridge

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func newTestAEADSidecarHandler(t *testing.T, expectedToken string) (http.Handler, *sidecarRecorder) {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}

	rec := &sidecarRecorder{}
	mux := http.NewServeMux()
	checkAuth := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return false
		}
		if r.Header.Get("X-Persona-KB-SPI-Version") != ProtocolVersion {
			http.Error(w, "missing version header", http.StatusBadRequest)
			return false
		}
		if expectedToken != "" && r.Header.Get("Authorization") != "Bearer "+expectedToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return false
		}
		return true
	}

	mux.HandleFunc("/v1/blob/seal", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		var req struct {
			Scope     kbwire.KeyScope `json:"scope"`
			AAD       string          `json:"aad"`
			Plaintext string          `json:"plaintext"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		aad, err := base64.StdEncoding.DecodeString(req.AAD)
		if err != nil {
			http.Error(w, "bad aad", http.StatusBadRequest)
			return
		}
		pt, err := base64.StdEncoding.DecodeString(req.Plaintext)
		if err != nil {
			http.Error(w, "bad plaintext", http.StatusBadRequest)
			return
		}
		nonce := make([]byte, aead.NonceSize())
		if _, err := rand.Read(nonce); err != nil {
			http.Error(w, "rng", http.StatusInternalServerError)
			return
		}
		fullAAD := append([]byte(string(req.Scope)+"|"), aad...)
		ct := append([]byte("SPI1"), nonce...)
		ct = aead.Seal(ct, nonce, pt, fullAAD)
		rec.recordSeal(req.Scope)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"ciphertext": base64.StdEncoding.EncodeToString(ct),
		})
	})

	mux.HandleFunc("/v1/blob/open", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		var req struct {
			Scope      kbwire.KeyScope `json:"scope"`
			AAD        string          `json:"aad"`
			Ciphertext string          `json:"ciphertext"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		aad, err := base64.StdEncoding.DecodeString(req.AAD)
		if err != nil {
			http.Error(w, "bad aad", http.StatusBadRequest)
			return
		}
		ct, err := base64.StdEncoding.DecodeString(req.Ciphertext)
		if err != nil {
			http.Error(w, "bad ciphertext", http.StatusBadRequest)
			return
		}
		if len(ct) < 4+aead.NonceSize() || !bytes.Equal(ct[:4], []byte("SPI1")) {
			http.Error(w, "bad envelope", http.StatusBadRequest)
			return
		}
		nonce := ct[4 : 4+aead.NonceSize()]
		fullAAD := append([]byte(string(req.Scope)+"|"), aad...)
		pt, err := aead.Open(nil, nonce, ct[4+aead.NonceSize():], fullAAD)
		if err != nil {
			http.Error(w, "decrypt failed", http.StatusForbidden)
			return
		}
		rec.recordOpen(req.Scope)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"plaintext": base64.StdEncoding.EncodeToString(pt),
		})
	})

	mux.HandleFunc("/v1/context/put", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		var env kbwire.EntityEnvelope
		if err := json.NewDecoder(r.Body).Decode(&env); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		rec.recordPut(env)
		w.WriteHeader(http.StatusOK)
	})

	mux.HandleFunc("/v1/context/delete", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		var ref kbwire.EntityRef
		if err := json.NewDecoder(r.Body).Decode(&ref); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		rec.recordDelete(ref)
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("/v1/context/search", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		var q kbwire.ContextQuery
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		hits := rec.search(q)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"hits": hits})
	})

	return mux, rec
}

type sidecarRecorder struct {
	mu      sync.Mutex
	seals   int
	opens   int
	puts    []kbwire.EntityEnvelope
	deletes []kbwire.EntityRef
	hits    []kbwire.ContextHit
}

func (r *sidecarRecorder) recordSeal(kbwire.KeyScope) {
	r.mu.Lock()
	r.seals++
	r.mu.Unlock()
}

func (r *sidecarRecorder) recordOpen(kbwire.KeyScope) {
	r.mu.Lock()
	r.opens++
	r.mu.Unlock()
}

func (r *sidecarRecorder) recordPut(env kbwire.EntityEnvelope) {
	r.mu.Lock()
	r.puts = append(r.puts, env)
	r.mu.Unlock()
}

func (r *sidecarRecorder) recordDelete(ref kbwire.EntityRef) {
	r.mu.Lock()
	r.deletes = append(r.deletes, ref)
	r.mu.Unlock()
}

func (r *sidecarRecorder) setHits(hits []kbwire.ContextHit) {
	r.mu.Lock()
	r.hits = append([]kbwire.ContextHit(nil), hits...)
	r.mu.Unlock()
}

func (r *sidecarRecorder) search(kbwire.ContextQuery) []kbwire.ContextHit {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hits == nil {
		return []kbwire.ContextHit{}
	}
	return append([]kbwire.ContextHit(nil), r.hits...)
}

func startUnixSidecar(t *testing.T, handler http.Handler) string {
	t.Helper()
	// Use /tmp so Unix socket paths stay well below the 108-byte sun_path limit.
	sockDir, err := os.MkdirTemp("", "kbspi-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "spi.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(ln)
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		<-done
	})
	return "unix://" + sockPath
}

func writeTokenFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "spi.token")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestValidateConfigAndEndpointBoundaries(t *testing.T) {
	t.Parallel()

	valid := []kbwire.SPIEndpointConfig{
		{Endpoint: "unix:///tmp/kb-spi.sock"},
		{Endpoint: "http://127.0.0.1:9001", TimeoutMS: 5000},
		{Endpoint: "http://[::1]:9001", TimeoutMS: MaxTimeoutMS},
		{Endpoint: "http://127.0.0.1:9001/", TokenFile: "/var/run/kb/token"},
	}
	for _, cfg := range valid {
		if err := ValidateConfig(&kbwire.SPIConfig{BlobCodec: &cfg}); err != nil {
			t.Errorf("ValidateConfig(%+v) unexpected error: %v", cfg, err)
		}
	}

	invalid := []struct {
		name string
		cfg  kbwire.SPIEndpointConfig
	}{
		{"empty endpoint", kbwire.SPIEndpointConfig{}},
		{"localhost dns rejected", kbwire.SPIEndpointConfig{Endpoint: "http://localhost:8080"}},
		{"non-loopback ipv4", kbwire.SPIEndpointConfig{Endpoint: "http://10.0.0.1:8080"}},
		{"non-loopback other 127.x", kbwire.SPIEndpointConfig{Endpoint: "http://127.0.0.2:8080"}},
		{"remote hostname", kbwire.SPIEndpointConfig{Endpoint: "http://example.com:8080"}},
		{"https rejected", kbwire.SPIEndpointConfig{Endpoint: "https://127.0.0.1:8443"}},
		{"userinfo rejected", kbwire.SPIEndpointConfig{Endpoint: "http://user:pass@127.0.0.1:8080"}},
		{"unix userinfo rejected", kbwire.SPIEndpointConfig{Endpoint: "unix://user@localhost/tmp/a.sock"}},
		{"unix host rejected", kbwire.SPIEndpointConfig{Endpoint: "unix://localhost/tmp/a.sock"}},
		{"unix relative path", kbwire.SPIEndpointConfig{Endpoint: "unix://relative.sock"}},
		{"unix traversal", kbwire.SPIEndpointConfig{Endpoint: "unix:///tmp/../etc/spi.sock"}},
		{"unix query", kbwire.SPIEndpointConfig{Endpoint: "unix:///tmp/spi.sock?x=1"}},
		{"unix fragment", kbwire.SPIEndpointConfig{Endpoint: "unix:///tmp/spi.sock#frag"}},
		{"http query", kbwire.SPIEndpointConfig{Endpoint: "http://127.0.0.1:8080?x=1"}},
		{"http fragment", kbwire.SPIEndpointConfig{Endpoint: "http://127.0.0.1:8080#frag"}},
		{"http base path", kbwire.SPIEndpointConfig{Endpoint: "http://127.0.0.1:8080/prefix"}},
		{"http missing port", kbwire.SPIEndpointConfig{Endpoint: "http://127.0.0.1"}},
		{"http invalid port", kbwire.SPIEndpointConfig{Endpoint: "http://127.0.0.1:70000"}},
		{"control char endpoint", kbwire.SPIEndpointConfig{Endpoint: "http://127.0.0.1:8080\n"}},
		{"negative timeout", kbwire.SPIEndpointConfig{Endpoint: "http://127.0.0.1:8080", TimeoutMS: -1}},
		{"timeout over cap", kbwire.SPIEndpointConfig{Endpoint: "http://127.0.0.1:8080", TimeoutMS: MaxTimeoutMS + 1}},
		{"relative token_file", kbwire.SPIEndpointConfig{Endpoint: "http://127.0.0.1:8080", TokenFile: "relative.token"}},
		{"traversal token_file", kbwire.SPIEndpointConfig{Endpoint: "http://127.0.0.1:8080", TokenFile: "/tmp/../etc/token"}},
		{"control char token_file", kbwire.SPIEndpointConfig{Endpoint: "http://127.0.0.1:8080", TokenFile: "/tmp/a\x00b"}},
		{"ipv4-mapped ipv6 rejected", kbwire.SPIEndpointConfig{Endpoint: "http://[::ffff:127.0.0.1]:8080"}},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateConfig(&kbwire.SPIConfig{BlobCodec: &tc.cfg}); err == nil {
				t.Fatalf("ValidateConfig(%+v) succeeded, want error", tc.cfg)
			}
			if _, err := NewBlobCodec(tc.cfg); err == nil {
				t.Fatalf("NewBlobCodec(%+v) succeeded, want error", tc.cfg)
			}
			if _, err := NewContextBackend(tc.cfg); err == nil {
				t.Fatalf("NewContextBackend(%+v) succeeded, want error", tc.cfg)
			}
		})
	}
}

func TestBlobCodecAndContextBackendUnixAndLoopback(t *testing.T) {
	const secretToken = "unit-test-bearer-token-value"
	tokenFile := writeTokenFile(t, secretToken+"\n")
	handler, rec := newTestAEADSidecarHandler(t, secretToken)

	// Start both a Unix-socket server and an IPv4 loopback HTTP server.
	unixEndpoint := startUnixSidecar(t, handler)
	httpSrv := httptest.NewServer(handler)
	t.Cleanup(httpSrv.Close)

	endpoints := []struct {
		name     string
		endpoint string
	}{
		{"unix", unixEndpoint},
		{"loopback-v4", httpSrv.URL},
	}

	// Also exercise IPv6 loopback if available on this host.
	if ln6, err := net.Listen("tcp6", "[::1]:0"); err == nil {
		srv6 := &http.Server{Handler: handler}
		done6 := make(chan struct{})
		go func() {
			defer close(done6)
			_ = srv6.Serve(ln6)
		}()
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = srv6.Shutdown(ctx)
			<-done6
		})
		endpoints = append(endpoints, struct {
			name     string
			endpoint string
		}{"loopback-v6", "http://" + ln6.Addr().String()})
	}

	ctx := context.Background()
	sharedScope, err := kbwire.SharedKeyScope("team-alpha")
	if err != nil {
		t.Fatal(err)
	}

	for _, ep := range endpoints {
		t.Run(ep.name, func(t *testing.T) {
			cfg := kbwire.SPIEndpointConfig{
				Endpoint:  ep.endpoint,
				TokenFile: tokenFile,
				TimeoutMS: 3000,
			}
			codec, err := NewBlobCodec(cfg)
			if err != nil {
				t.Fatalf("NewBlobCodec: %v", err)
			}
			t.Cleanup(codec.Close)

			aad := []byte("kb/v1/projects/alpha/meta.json")
			plain := []byte(`{"slug":"alpha","name":"Alpha Project"}` + "\n")
			ct, err := codec.Seal(ctx, sharedScope, aad, plain)
			if err != nil {
				t.Fatalf("Seal: %v", err)
			}
			if bytes.Equal(ct, plain) {
				t.Fatalf("ciphertext unexpectedly equals plaintext")
			}
			got, err := codec.Open(ctx, sharedScope, aad, ct)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			if !bytes.Equal(got, plain) {
				t.Fatalf("Open = %q, want %q", got, plain)
			}
			// Wrong AAD must fail closed.
			if _, err := codec.Open(ctx, sharedScope, []byte("kb/v1/projects/other/meta.json"), ct); err == nil {
				t.Fatalf("Open with mismatched AAD succeeded")
			}
			// Empty plaintext round-trip.
			emptyCT, err := codec.Seal(ctx, kbwire.ScopePersonal, aad, nil)
			if err != nil {
				t.Fatalf("Seal empty: %v", err)
			}
			emptyPT, err := codec.Open(ctx, kbwire.ScopePersonal, aad, emptyCT)
			if err != nil || len(emptyPT) != 0 {
				t.Fatalf("Open empty = (%q, %v)", emptyPT, err)
			}

			backend, err := NewContextBackend(cfg)
			if err != nil {
				t.Fatalf("NewContextBackend: %v", err)
			}
			t.Cleanup(backend.Close)

			env := kbwire.EntityEnvelope{
				Kind:      kbwire.ContextEntityKindProject,
				ID:        "alpha",
				Name:      "Alpha",
				Summary:   "Bridge test",
				MetaJSON:  []byte(`{"slug":"alpha"}`),
				UpdatedAt: time.Now().UTC().Truncate(time.Second),
			}
			if err := backend.PutEntity(ctx, env); err != nil {
				t.Fatalf("PutEntity: %v", err)
			}
			if err := backend.DeleteEntity(ctx, kbwire.EntityRef{Kind: kbwire.ContextEntityKindProject, ID: "alpha"}); err != nil {
				t.Fatalf("DeleteEntity: %v", err)
			}
			wantHits := []kbwire.ContextHit{
				{Kind: kbwire.ContextEntityKindProject, ID: "alpha", Title: "Alpha", Snippet: "matched", Score: 0.9, Source: "sidecar"},
			}
			rec.setHits(wantHits)
			hits, err := backend.SearchContext(ctx, kbwire.ContextQuery{
				Query: "alpha",
				Kinds: []kbwire.ContextEntityKind{kbwire.ContextEntityKindProject},
				Limit: 5,
			})
			if err != nil {
				t.Fatalf("SearchContext: %v", err)
			}
			if len(hits) != 1 || hits[0] != wantHits[0] {
				t.Fatalf("hits = %+v, want %+v", hits, wantHits)
			}
		})
	}
}

func TestTokenFileAuthAndNoLeak(t *testing.T) {
	const token = "super-secret-token-never-log"
	tokenFile := writeTokenFile(t, token+"\r\n")
	handler, _ := newTestAEADSidecarHandler(t, "different-expected-token")
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	codec, err := NewBlobCodec(kbwire.SPIEndpointConfig{Endpoint: srv.URL, TokenFile: tokenFile})
	if err != nil {
		t.Fatalf("NewBlobCodec: %v", err)
	}
	t.Cleanup(codec.Close)

	_, err = codec.Seal(context.Background(), kbwire.ScopePersonal, []byte("aad"), []byte("hello"))
	if err == nil {
		t.Fatal("Seal succeeded with unauthorized token")
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("error leaked bearer token: %v", err)
	}

	// Missing token file fails closed at construction.
	if _, err := NewBlobCodec(kbwire.SPIEndpointConfig{
		Endpoint:  srv.URL,
		TokenFile: filepath.Join(t.TempDir(), "missing.token"),
	}); err == nil {
		t.Fatal("NewBlobCodec accepted missing token_file")
	}

	// Empty token file fails closed.
	emptyToken := writeTokenFile(t, "   \n")
	if _, err := NewBlobCodec(kbwire.SPIEndpointConfig{Endpoint: srv.URL, TokenFile: emptyToken}); err == nil {
		t.Fatal("NewBlobCodec accepted empty token_file")
	}

	// Deleting token_file after construction also fails closed on next request.
	if err := os.Remove(tokenFile); err != nil {
		t.Fatal(err)
	}
	if _, err := codec.Seal(context.Background(), kbwire.ScopePersonal, []byte("aad"), []byte("hello")); err == nil {
		t.Fatal("Seal succeeded after token_file removal")
	}
}

func TestFailClosedRedirectsBadResponsesLimitsAndValidation(t *testing.T) {
	ctx := context.Background()

	// 1. Redirects must be refused.
	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:1/other", http.StatusFound)
	}))
	t.Cleanup(redirectSrv.Close)
	codecRedir, err := NewBlobCodec(kbwire.SPIEndpointConfig{Endpoint: redirectSrv.URL})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(codecRedir.Close)
	if _, err := codecRedir.Seal(ctx, kbwire.ScopePersonal, nil, []byte("x")); err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("expected redirect rejection, got: %v", err)
	}

	// 2. Malformed JSON, missing fields, bad base64, invalid hits, non-200 status.
	var modeMu sync.Mutex
	mode := ""
	setMode := func(m string) {
		modeMu.Lock()
		mode = m
		modeMu.Unlock()
	}
	getMode := func() string {
		modeMu.Lock()
		defer modeMu.Unlock()
		return mode
	}
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch getMode() {
		case "status500":
			http.Error(w, "boom", http.StatusInternalServerError)
		case "badjson":
			_, _ = io.WriteString(w, "{not-json")
		case "trailingjson":
			_, _ = io.WriteString(w, `{"ciphertext":"YWJj"}{"extra":1}`)
		case "missingfield":
			_, _ = io.WriteString(w, `{}`)
		case "badbase64":
			_, _ = io.WriteString(w, `{"ciphertext":"!!!not-base64!!!","plaintext":"!!!not-base64!!!"}`)
		case "invalidhit":
			_, _ = io.WriteString(w, `{"hits":[{"kind":"unknown","id":"x"}]}`)
		case "badrecordinghit":
			_, _ = io.WriteString(w, `{"hits":[{"kind":"recordings","id":"not-a-uuid"}]}`)
		case "oversizedctx":
			_, _ = io.WriteString(w, `{"hits":[{"kind":"projects","id":"a","snippet":"`+strings.Repeat("x", MaxContextResponseBytes+1024)+`"}]}`)
		case "slow":
			select {
			case <-r.Context().Done():
			case <-time.After(300 * time.Millisecond):
				_, _ = io.WriteString(w, `{"ciphertext":"YWJj"}`)
			}
		}
	}))
	t.Cleanup(badSrv.Close)

	codec, err := NewBlobCodec(kbwire.SPIEndpointConfig{Endpoint: badSrv.URL, TimeoutMS: 100})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(codec.Close)
	backend, err := NewContextBackend(kbwire.SPIEndpointConfig{Endpoint: badSrv.URL, TimeoutMS: 100})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(backend.Close)

	for _, m := range []string{"status500", "badjson", "trailingjson", "missingfield", "badbase64", "slow"} {
		setMode(m)
		if _, err := codec.Seal(ctx, kbwire.ScopePersonal, nil, []byte("x")); err == nil {
			t.Errorf("Seal(%s) succeeded, want fail-closed error", m)
		}
		if _, err := codec.Open(ctx, kbwire.ScopePersonal, nil, []byte("x")); err == nil {
			t.Errorf("Open(%s) succeeded, want fail-closed error", m)
		}
	}

	for _, m := range []string{"status500", "badjson", "missingfield", "invalidhit", "badrecordinghit", "oversizedctx"} {
		setMode(m)
		if _, err := backend.SearchContext(ctx, kbwire.ContextQuery{Query: "q"}); err == nil {
			t.Errorf("SearchContext(%s) succeeded, want fail-closed error", m)
		}
	}

	// Client-side validation rejects invalid scope / query / envelope / ref before sending.
	if _, err := codec.Seal(ctx, kbwire.KeyScope(""), nil, []byte("x")); err == nil {
		t.Error("Seal accepted empty scope")
	}
	if _, err := codec.Open(ctx, kbwire.KeyScope("bad\nscope"), nil, []byte("x")); err == nil {
		t.Error("Open accepted control-char scope")
	}
	if _, err := backend.SearchContext(ctx, kbwire.ContextQuery{Query: "q", Limit: -1}); err == nil {
		t.Error("SearchContext accepted negative limit")
	}
	if _, err := backend.SearchContext(ctx, kbwire.ContextQuery{Query: "q", Kinds: []kbwire.ContextEntityKind{"bogus"}}); err == nil {
		t.Error("SearchContext accepted unknown entity kind")
	}
	if err := backend.PutEntity(ctx, kbwire.EntityEnvelope{Kind: "bogus", ID: "1"}); err == nil {
		t.Error("PutEntity accepted invalid envelope")
	}
	if err := backend.DeleteEntity(ctx, kbwire.EntityRef{Kind: kbwire.ContextEntityKindRecording, ID: "not-a-uuid"}); err == nil {
		t.Error("DeleteEntity accepted invalid recording ref")
	}

	// Oversized input payload rejected locally before HTTP send.
	oversized := make([]byte, MaxBlobPayloadBytes+1)
	if _, err := codec.Seal(ctx, kbwire.ScopePersonal, nil, oversized); err == nil {
		t.Error("Seal accepted oversized plaintext")
	}
	if _, err := codec.Open(ctx, kbwire.ScopePersonal, nil, oversized); err == nil {
		t.Error("Open accepted oversized ciphertext")
	}
	if err := backend.PutEntity(ctx, kbwire.EntityEnvelope{
		Kind:    kbwire.ContextEntityKindProject,
		ID:      "big",
		Summary: strings.Repeat("a", MaxContextRequestBytes+1024),
	}); err == nil {
		t.Error("PutEntity accepted oversized request payload")
	}
}

func TestBridgeConcurrentCallsUnderRace(t *testing.T) {
	handler, _ := newTestAEADSidecarHandler(t, "race-token")
	ep := startUnixSidecar(t, handler)
	tokenFile := writeTokenFile(t, "race-token\n")

	cfg := kbwire.SPIEndpointConfig{Endpoint: ep, TokenFile: tokenFile, TimeoutMS: 5000}
	codec, err := NewBlobCodec(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(codec.Close)
	backend, err := NewContextBackend(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(backend.Close)

	var wg sync.WaitGroup
	errCh := make(chan error, 32)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx := context.Background()
			aad := []byte("kb/v1/projects/p/meta.json")
			plain := []byte(`{"slug":"p","name":"P"}`)
			ct, err := codec.Seal(ctx, kbwire.ScopePersonal, aad, plain)
			if err != nil {
				errCh <- err
				return
			}
			got, err := codec.Open(ctx, kbwire.ScopePersonal, aad, ct)
			if err != nil {
				errCh <- err
				return
			}
			if !bytes.Equal(got, plain) {
				errCh <- io.ErrUnexpectedEOF
				return
			}
			if err := backend.PutEntity(ctx, kbwire.EntityEnvelope{Kind: kbwire.ContextEntityKindProject, ID: "p", Name: "P"}); err != nil {
				errCh <- err
				return
			}
			if _, err := backend.SearchContext(ctx, kbwire.ContextQuery{Query: "P"}); err != nil {
				errCh <- err
				return
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent call failed: %v", err)
	}
}
