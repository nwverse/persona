package knowledge

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/spibridge"
	"github.com/nwverse/persona/server/internal/kbwire"
)

type testSPISidecar struct {
	mu       sync.Mutex
	seals    int
	opens    int
	puts     []kbwire.EntityEnvelope
	deletes  []kbwire.EntityRef
	hits     []kbwire.ContextHit
	failPut  bool
	endpoint string
}

func startTestSPISidecar(t *testing.T, expectedToken string, useUnix bool) *testSPISidecar {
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

	sc := &testSPISidecar{}
	mux := http.NewServeMux()
	authOK := func(w http.ResponseWriter, r *http.Request) bool {
		if expectedToken != "" && r.Header.Get("Authorization") != "Bearer "+expectedToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return false
		}
		if r.Header.Get("X-Persona-KB-SPI-Version") != spibridge.ProtocolVersion {
			http.Error(w, "bad version", http.StatusBadRequest)
			return false
		}
		return true
	}

	mux.HandleFunc("/v1/blob/seal", func(w http.ResponseWriter, r *http.Request) {
		if !authOK(w, r) {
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
			http.Error(w, "bad pt", http.StatusBadRequest)
			return
		}
		nonce := make([]byte, aead.NonceSize())
		if _, err := rand.Read(nonce); err != nil {
			http.Error(w, "rng", http.StatusInternalServerError)
			return
		}
		fullAAD := append([]byte(string(req.Scope)+"|"), aad...)
		ct := append([]byte("KBSPI1"), nonce...)
		ct = aead.Seal(ct, nonce, pt, fullAAD)
		sc.mu.Lock()
		sc.seals++
		sc.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"ciphertext": base64.StdEncoding.EncodeToString(ct)})
	})

	mux.HandleFunc("/v1/blob/open", func(w http.ResponseWriter, r *http.Request) {
		if !authOK(w, r) {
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
			http.Error(w, "bad ct", http.StatusBadRequest)
			return
		}
		if len(ct) < 6+aead.NonceSize() || !bytes.Equal(ct[:6], []byte("KBSPI1")) {
			http.Error(w, "bad envelope", http.StatusBadRequest)
			return
		}
		nonce := ct[6 : 6+aead.NonceSize()]
		fullAAD := append([]byte(string(req.Scope)+"|"), aad...)
		pt, err := aead.Open(nil, nonce, ct[6+aead.NonceSize():], fullAAD)
		if err != nil {
			http.Error(w, "decrypt failed", http.StatusForbidden)
			return
		}
		sc.mu.Lock()
		sc.opens++
		sc.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"plaintext": base64.StdEncoding.EncodeToString(pt)})
	})

	mux.HandleFunc("/v1/context/put", func(w http.ResponseWriter, r *http.Request) {
		if !authOK(w, r) {
			return
		}
		sc.mu.Lock()
		fail := sc.failPut
		sc.mu.Unlock()
		if fail {
			http.Error(w, "backend unavailable", http.StatusServiceUnavailable)
			return
		}
		var env kbwire.EntityEnvelope
		if err := json.NewDecoder(r.Body).Decode(&env); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		sc.mu.Lock()
		sc.puts = append(sc.puts, env)
		sc.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})

	mux.HandleFunc("/v1/context/delete", func(w http.ResponseWriter, r *http.Request) {
		if !authOK(w, r) {
			return
		}
		var ref kbwire.EntityRef
		if err := json.NewDecoder(r.Body).Decode(&ref); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		sc.mu.Lock()
		sc.deletes = append(sc.deletes, ref)
		sc.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("/v1/context/search", func(w http.ResponseWriter, r *http.Request) {
		if !authOK(w, r) {
			return
		}
		sc.mu.Lock()
		hits := append([]kbwire.ContextHit(nil), sc.hits...)
		sc.mu.Unlock()
		if hits == nil {
			hits = []kbwire.ContextHit{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"hits": hits})
	})

	if useUnix {
		sockDir, err := os.MkdirTemp("", "kbsvc-*")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
		sockPath := filepath.Join(sockDir, "spi.sock")
		ln, err := net.Listen("unix", sockPath)
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{Handler: mux}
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
		sc.endpoint = "unix://" + sockPath
		return sc
	}

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	sc.endpoint = srv.URL
	return sc
}

func newKBComponentWithConfig(t *testing.T, f *fakeHub, dir, configFile string, logf func(string, ...any)) *Component {
	t.Helper()
	if logf != nil {
		f.logf = logf
	}
	return newComponent(t, f, newKBStore(), Options{
		Dir:        dir,
		ConfigFile: configFile,
	})
}

func TestKnowledgeComponentSPISealContextAndReadOnlyEndToEnd(t *testing.T) {
	const token = "end-to-end-spi-secret-token"
	tokenFile := filepath.Join(t.TempDir(), "spi.token")
	if err := os.WriteFile(tokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	sc := startTestSPISidecar(t, token, true)
	sc.mu.Lock()
	sc.hits = []kbwire.ContextHit{
		{Kind: kbwire.ContextEntityKindProject, ID: "bridge-alpha", Title: "Bridge Alpha", Snippet: "external match", Score: 0.95, Source: "sidecar"},
	}
	sc.mu.Unlock()

	kbDir := t.TempDir()
	cfgFile := filepath.Join(t.TempDir(), "manager.json")
	cfgBody, err := json.Marshal(map[string]any{
		"kb": map[string]any{
			"spi": map[string]any{
				"blob_codec": map[string]any{
					"endpoint":   sc.endpoint,
					"token_file": tokenFile,
					"timeout_ms": 5000,
				},
				"context_backend": map[string]any{
					"endpoint":   sc.endpoint,
					"token_file": tokenFile,
					"timeout_ms": 5000,
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgFile, cfgBody, 0o600); err != nil {
		t.Fatal(err)
	}

	var logMu sync.Mutex
	var logs []string
	captureLog := func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}

	ctx := context.Background()
	rwComp := newKBComponentWithConfig(t, newFakeHub(), kbDir, cfgFile, captureLog)
	eng, err := rwComp.Get(ctx)
	if err != nil {
		t.Fatalf("rw Get: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	if err := eng.Store.PutProject(&kb.Project{
		Slug:    "bridge-alpha",
		Name:    "Bridge Alpha",
		Kind:    "short",
		Status:  "active",
		Created: now,
	}); err != nil {
		t.Fatalf("PutProject: %v", err)
	}
	if err := eng.Store.PutSummary(kb.KindProject, "bridge-alpha", "# Bridge Alpha\n\nSealed summary body.\n"); err != nil {
		t.Fatalf("PutSummary: %v", err)
	}

	// Verify on-disk meta.json and summary.md are sealed (never plaintext).
	metaDisk, err := os.ReadFile(filepath.Join(kbDir, "projects", "bridge-alpha", "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(metaDisk, []byte("KBSPI1")) || bytes.Contains(metaDisk, []byte("Bridge Alpha")) {
		t.Fatalf("meta.json on disk is not sealed: %q", metaDisk)
	}
	sumDisk, err := os.ReadFile(filepath.Join(kbDir, "projects", "bridge-alpha", "summary.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(sumDisk, []byte("KBSPI1")) || bytes.Contains(sumDisk, []byte("Sealed summary body")) {
		t.Fatalf("summary.md on disk is not sealed: %q", sumDisk)
	}

	// Verify DecodeKnowledgeSummary opens sealed summary bytes via the component's active BlobCodec.
	decoded, err := rwComp.DecodeKnowledgeSummary(ctx, filepath.Join(kbDir, "projects", "bridge-alpha", "summary.md"), sumDisk)
	if err != nil || !strings.Contains(string(decoded), "Sealed summary body.") {
		t.Fatalf("DecodeKnowledgeSummary = (%q, %v)", decoded, err)
	}

	// Verify ContextBackend received PutEntity and serves SearchExternalContext.
	sc.mu.Lock()
	putCount := len(sc.puts)
	sc.mu.Unlock()
	if putCount == 0 {
		t.Fatal("expected ContextBackend to receive PutEntity callbacks")
	}
	hits, err := eng.Store.SearchExternalContext(ctx, kb.ContextQuery{Query: "alpha"})
	if err != nil || len(hits) != 1 || hits[0].ID != "bridge-alpha" {
		t.Fatalf("SearchExternalContext = (%+v, %v)", hits, err)
	}

	// Verify ContextBackend error handler logs non-fatal callback failures without rolling back local writes or leaking token.
	sc.mu.Lock()
	sc.failPut = true
	sc.mu.Unlock()
	if err := eng.Store.PutProject(&kb.Project{
		Slug:    "bridge-beta",
		Name:    "Bridge Beta",
		Kind:    "short",
		Status:  "active",
		Created: now,
	}); err != nil {
		t.Fatalf("PutProject with failing ContextBackend: %v", err)
	}
	logMu.Lock()
	joinedLogs := strings.Join(logs, "\n")
	logMu.Unlock()
	if !strings.Contains(joinedLogs, "context_backend") {
		t.Fatalf("expected context_backend error log, got: %v", logs)
	}
	if strings.Contains(joinedLogs, token) {
		t.Fatalf("logs leaked bearer token: %s", joinedLogs)
	}

	// Verify DeleteEntity callback is delivered through the ContextBackend bridge.
	sc.mu.Lock()
	sc.failPut = false
	sc.mu.Unlock()
	if err := eng.Store.PutChat(&kb.Chat{ID: "example-c1", Source: "example", SourceID: "c1", Name: "Temp"}); err != nil {
		t.Fatalf("PutChat: %v", err)
	}
	if _, err := eng.ForgetSource("example"); err != nil {
		t.Fatalf("ForgetSource: %v", err)
	}
	sc.mu.Lock()
	delCount := len(sc.deletes)
	sc.mu.Unlock()
	if delCount == 0 {
		t.Fatal("expected ContextBackend to receive DeleteEntity callback on ForgetSource")
	}

	// Release lock and open the same sealed archive in ReadOnly mode with the same kb.spi config.
	rwComp.Close()

	roHub := newFakeHub()
	roHub.hello.KB = &assistantwire.KBSettings{ReadOnly: true}
	roComp := newKBComponentWithConfig(t, roHub, kbDir, cfgFile, nil)
	roEng, err := roComp.Get(ctx)
	if err != nil {
		t.Fatalf("read-only Get with kb.spi: %v", err)
	}
	pr, ok, err := roEng.Store.ProjectStrict("bridge-alpha")
	if err != nil || !ok || pr.Name != "Bridge Alpha" {
		t.Fatalf("read-only ProjectStrict = (%+v, %v, %v)", pr, ok, err)
	}
	roHits, err := roEng.Store.SearchExternalContext(ctx, kb.ContextQuery{Query: "alpha"})
	if err != nil || len(roHits) != 1 || roHits[0].ID != "bridge-alpha" {
		t.Fatalf("read-only SearchExternalContext = (%+v, %v)", roHits, err)
	}

	// Opening the sealed archive in ReadOnly mode WITHOUT kb.spi must fail closed (cannot validate ciphertext).
	roNoSPIHub := newFakeHub()
	roNoSPIHub.hello.KB = &assistantwire.KBSettings{ReadOnly: true}
	roNoSPI := newKBComponentWithConfig(t, roNoSPIHub, kbDir, "", nil)
	if _, err := roNoSPI.Get(ctx); !errors.Is(err, ErrKBNotOpen) {
		t.Fatalf("read-only Get without kb.spi on sealed archive = %v, want ErrKBNotOpen", err)
	}
}

func TestKnowledgeComponentSPIFailClosedOnBadConfigOrMissingToken(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		body string
	}{
		{
			name: "misspelled blobCodec key",
			body: `{"kb":{"spi":{"blobCodec":{"endpoint":"unix:///tmp/blob.sock"}}}}`,
		},
		{
			name: "misspelled tokenFile key",
			body: `{"kb":{"spi":{"blob_codec":{"endpoint":"http://127.0.0.1:9999","tokenFile":"/tmp/spi.token"}}}}`,
		},
		{
			name: "empty kb.spi object",
			body: `{"kb":{"spi":{}}}`,
		},
		{
			name: "non-loopback blob_codec",
			body: `{"kb":{"spi":{"blob_codec":{"endpoint":"http://example.com:8080"}}}}`,
		},
		{
			name: "missing blob_codec token_file",
			body: `{"kb":{"spi":{"blob_codec":{"endpoint":"http://127.0.0.1:9999","token_file":"/nonexistent/path/spi.token"}}}}`,
		},
		{
			name: "missing context_backend token_file",
			body: `{"kb":{"spi":{"context_backend":{"endpoint":"http://127.0.0.1:9999","token_file":"/nonexistent/path/spi.token"}}}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfgFile := filepath.Join(t.TempDir(), "manager.json")
			if err := os.WriteFile(cfgFile, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			// Read-write open must fail closed (never silently fall back to plaintext).
			rwDir := t.TempDir()
			rwComp := newKBComponentWithConfig(t, newFakeHub(), rwDir, cfgFile, nil)
			if _, err := rwComp.Get(ctx); !errors.Is(err, ErrKBNotOpen) {
				t.Fatalf("rw Get = %v, want ErrKBNotOpen (fail-closed)", err)
			}
			if rwComp.Current() != nil {
				t.Fatal("rw component published an engine despite invalid kb.spi config")
			}

			// Read-only open must also fail closed.
			roHub := newFakeHub()
			roHub.hello.KB = &assistantwire.KBSettings{ReadOnly: true}
			roComp := newKBComponentWithConfig(t, roHub, rwDir, cfgFile, nil)
			if _, err := roComp.Get(ctx); !errors.Is(err, ErrKBNotOpen) {
				t.Fatalf("ro Get = %v, want ErrKBNotOpen (fail-closed)", err)
			}
		})
	}
}
