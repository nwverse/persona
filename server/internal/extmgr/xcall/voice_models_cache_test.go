package xcall

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func newTestUnixModelClient(t *testing.T, handler http.HandlerFunc) *http.Client {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "vmc-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "v.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", sock)
	}
	return &http.Client{Transport: &http.Transport{DialContext: dial}, Timeout: 5 * time.Second}
}

func TestVoiceModelCacheSingleflightTTLNegativeAndInvalidation(t *testing.T) {
	var hits atomic.Int64
	var mode atomic.Int32 // 0 = ok v1, 1 = 500 err, 2 = ok v2
	gate := make(chan struct{})
	hitStarted := make(chan struct{})
	var hitOnce sync.Once
	var useGate atomic.Bool

	client := newTestUnixModelClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		if useGate.Load() {
			hitOnce.Do(func() { close(hitStarted) })
			<-gate
		}
		switch mode.Load() {
		case 1:
			w.WriteHeader(http.StatusInternalServerError)
		case 2:
			_ = json.NewEncoder(w).Encode(VoiceModels{
				Default: "m2",
				Models:  []assistantwire.ModelChoice{{ID: "m2", Name: "Model 2"}},
			})
		default:
			_ = json.NewEncoder(w).Encode(VoiceModels{
				Default: "m1",
				Models:  []assistantwire.ModelChoice{{ID: "m1", Name: "Model 1"}},
			})
		}
	})

	var cache VoiceModelCache
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	cache.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	token1 := new(int)
	token2 := new(int)

	// Canceled context must not start a fetch or poison the cache.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := cache.Get(canceledCtx, "voice", token1, client); err == nil {
		t.Fatal("expected error for canceled context")
	}
	if hits.Load() != 0 {
		t.Fatalf("canceled context triggered %d HTTP hits, want 0", hits.Load())
	}

	// Singleflight: 8 concurrent callers trigger only 1 HTTP request.
	useGate.Store(true)
	var wg sync.WaitGroup
	results := make([]VoiceModels, 8)
	errs := make([]error, 8)
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = cache.Get(context.Background(), "voice", token1, client)
		}(i)
	}
	select {
	case <-hitStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for singleflight HTTP request to start")
	}
	close(gate)
	wg.Wait()
	useGate.Store(false)

	if hits.Load() != 1 {
		t.Fatalf("singleflight HTTP hits = %d, want 1", hits.Load())
	}
	for i := range 8 {
		if errs[i] != nil || results[i].Default != "m1" || len(results[i].Models) != 1 {
			t.Fatalf("caller %d = %+v %v", i, results[i], errs[i])
		}
	}
	// Mutating returned slice must not corrupt cached copy.
	results[0].Models[0].ID = "corrupted"
	cached, err := cache.Get(context.Background(), "voice", token1, client)
	if err != nil || len(cached.Models) != 1 || cached.Models[0].ID != "m1" || hits.Load() != 1 {
		t.Fatalf("cache hit after mutation = %+v %v hits=%d", cached, err, hits.Load())
	}

	// Positive TTL expiry (30s) triggers re-fetch; negative error is cached for 5s only.
	mode.Store(1)
	advance(VoiceModelsTTL + time.Second)
	if _, err := cache.Get(context.Background(), "voice", token1, client); err == nil {
		t.Fatal("expected error after server switched to 500")
	}
	if hits.Load() != 2 {
		t.Fatalf("hits after positive TTL expiry = %d, want 2", hits.Load())
	}
	advance(2 * time.Second)
	if _, err := cache.Get(context.Background(), "voice", token1, client); err == nil || hits.Load() != 2 {
		t.Fatalf("expected negative cache hit, err=%v hits=%d", err, hits.Load())
	}
	mode.Store(2)
	advance(VoiceModelsErrTTL)
	recovered, err := cache.Get(context.Background(), "voice", token1, client)
	if err != nil || recovered.Default != "m2" || hits.Load() != 3 {
		t.Fatalf("recovery = %+v %v hits=%d", recovered, err, hits.Load())
	}

	// Explicit invalidation forces immediate refresh within TTL.
	mode.Store(0)
	cache.Invalidate("plugin.voice")
	refreshed, err := cache.Get(context.Background(), "voice", token1, client)
	if err != nil || refreshed.Default != "m1" || hits.Load() != 4 {
		t.Fatalf("after invalidation = %+v %v hits=%d", refreshed, err, hits.Load())
	}

	// Runtime token swap bypasses stale entry automatically.
	mode.Store(2)
	swapped, err := cache.Get(context.Background(), "voice", token2, client)
	if err != nil || swapped.Default != "m2" || hits.Load() != 5 {
		t.Fatalf("after runtime token swap = %+v %v hits=%d", swapped, err, hits.Load())
	}

	// Invalidation during an in-flight request prevents stale response from repopulating cache.
	gate2 := make(chan struct{})
	hit2Started := make(chan struct{})
	var hit2Once sync.Once
	mode.Store(0)
	cache.Invalidate("voice")
	client2 := newTestUnixModelClient(t, func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		hit2Once.Do(func() { close(hit2Started) })
		<-gate2
		_ = json.NewEncoder(w).Encode(VoiceModels{Default: "stale"})
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = cache.Get(context.Background(), "voice", token2, client2)
	}()
	select {
	case <-hit2Started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for in-flight HTTP request to start")
	}
	cache.Invalidate("voice")
	close(gate2)
	<-done

	mode.Store(2)
	afterRace, err := cache.Get(context.Background(), "voice", token2, client)
	if err != nil || afterRace.Default != "m2" || hits.Load() != 7 {
		t.Fatalf("stale in-flight repopulated cache: %+v %v hits=%d", afterRace, err, hits.Load())
	}
}
