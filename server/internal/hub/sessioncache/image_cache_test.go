package sessioncache

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func previewImg(data string, preview int) proto.Image {
	img := proto.Image{Mime: "image/jpeg", Data: data}
	if preview != 0 {
		img.Preview = preview
		img.Version = "v-" + data
	}
	return img
}

func TestSessionImageParams(t *testing.T) {
	params, preview, err := SessionImageParams("s1", "item#media0", url.Values{})
	if err != nil || preview != 0 || params["session_id"] != "s1" || params["item_id"] != "item#media0" {
		t.Fatalf("no preview: params=%v preview=%d err=%v", params, preview, err)
	}
	if _, ok := params["preview"]; ok {
		t.Fatalf("unexpected preview param when omitted: %v", params)
	}

	params, preview, err = SessionImageParams("s1", "item#media0", url.Values{"preview": {"800"}})
	if err != nil || preview != 800 || params["preview"] != 800 {
		t.Fatalf("preview=800: params=%v preview=%d err=%v", params, preview, err)
	}

	for _, bad := range []string{"", "0", "-1", "abc", fmt.Sprintf("%d", proto.ThumbMax+1)} {
		if _, _, err := SessionImageParams("s1", "item#media0", url.Values{"preview": {bad}}); !errors.Is(err, ErrInvalidPreviewSize) {
			t.Fatalf("preview=%q: err=%v, want ErrInvalidPreviewSize", bad, err)
		}
	}
}

func TestReadImageCacheHitSizeAndSessionIsolation(t *testing.T) {
	var c Cache
	ctx := t.Context()
	sess := Session{listed: true, rev: 1}
	kA := keyOf("m1", "s1")
	kB := keyOf("m1", "s2")
	kM2 := keyOf("m2", "s1")

	var calls atomic.Int32
	read := func(tag string, preview int) func(context.Context) (proto.Image, error) {
		return func(context.Context) (proto.Image, error) {
			calls.Add(1)
			return previewImg(tag, preview), nil
		}
	}

	// First fetch populates cache; repeated fetch hits cache with no extra read.
	got1, err := c.ReadImage(ctx, kA, sess, "1#media0", 800, read("m1-s1-800", 800))
	if err != nil || got1.Data != "m1-s1-800" || got1.Preview != 800 {
		t.Fatalf("first read = %+v, %v", got1, err)
	}
	got2, err := c.ReadImage(ctx, kA, sess, "1#media0", 800, read("unexpected", 800))
	if err != nil || got2 != got1 {
		t.Fatalf("cached hit = %+v, %v; want %+v", got2, err, got1)
	}
	if calls.Load() != 1 {
		t.Fatalf("backend calls = %d, want 1", calls.Load())
	}

	// Different preview sizes (320, 800, 0) stay strictly isolated.
	got320, err := c.ReadImage(ctx, kA, sess, "1#media0", 320, read("m1-s1-320", 320))
	if err != nil || got320.Data != "m1-s1-320" || got320.Preview != 320 {
		t.Fatalf("preview 320 = %+v, %v", got320, err)
	}
	gotOrig, err := c.ReadImage(ctx, kA, sess, "1#media0", 0, read("m1-s1-orig", 0))
	if err != nil || gotOrig.Data != "m1-s1-orig" || gotOrig.Preview != 0 {
		t.Fatalf("original = %+v, %v", gotOrig, err)
	}

	// Different sessions and machines with the same itemID + preview stay isolated.
	gotB, err := c.ReadImage(ctx, kB, sess, "1#media0", 800, read("m1-s2-800", 800))
	if err != nil || gotB.Data != "m1-s2-800" {
		t.Fatalf("other session = %+v, %v", gotB, err)
	}
	gotM2, err := c.ReadImage(ctx, kM2, sess, "1#media0", 800, read("m2-s1-800", 800))
	if err != nil || gotM2.Data != "m2-s1-800" {
		t.Fatalf("other machine = %+v, %v", gotM2, err)
	}
	if calls.Load() != 5 {
		t.Fatalf("backend calls = %d, want 5", calls.Load())
	}

	// Re-checking original 800 key still hits cache.
	gotAgain, err := c.ReadImage(ctx, kA, sess, "1#media0", 800, read("unexpected", 800))
	if err != nil || gotAgain != got1 || calls.Load() != 5 {
		t.Fatalf("re-hit = %+v, %v, calls=%d", gotAgain, err, calls.Load())
	}
}

func waitForImageWaiters(t *testing.T, c *Cache, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		c.imageReads.mu.Lock()
		total := 0
		for _, f := range c.imageReads.m {
			total += f.waiters
		}
		c.imageReads.mu.Unlock()
		if total == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("image flight waiters = %d, want %d", total, want)
		}
		runtime.Gosched()
	}
}

func TestReadImageSingleflightAndCancelIsolation(t *testing.T) {
	var c Cache
	k := keyOf("m1", "s1")
	sess := Session{listed: true, rev: 1}

	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})

	const n = 8
	var wg sync.WaitGroup
	results := make([]proto.Image, n)
	errs := make([]error, n)

	for i := range n {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = c.ReadImage(t.Context(), k, sess, "5#media0", 800, func(context.Context) (proto.Image, error) {
				if calls.Add(1) == 1 {
					close(started)
				}
				<-release
				return previewImg("shared-800", 800), nil
			})
		}(i)
	}

	<-started
	waitForImageWaiters(t, &c, n)
	close(release)
	wg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("concurrent reads triggered %d backend calls, want 1", calls.Load())
	}
	for i := range n {
		if errs[i] != nil || results[i].Data != "shared-800" {
			t.Fatalf("caller %d = %+v, %v", i, results[i], errs[i])
		}
	}

	// Caller 1 cancelling early must not cancel caller 2; cancelling all waiters cancels backend.
	var c2 Cache
	ctx1, cancel1 := context.WithCancel(t.Context())
	defer cancel1()
	readStarted := make(chan struct{})
	readRelease := make(chan struct{})
	var backendCtxErr atomic.Value

	var wg2 sync.WaitGroup
	wg2.Add(2)
	var err1, err2 error
	var img2 proto.Image
	readFn := func(rctx context.Context) (proto.Image, error) {
		select {
		case <-readStarted:
		default:
			close(readStarted)
		}
		<-readRelease
		if rctx.Err() != nil {
			backendCtxErr.Store(rctx.Err())
		}
		return previewImg("survived-cancel", 800), rctx.Err()
	}

	go func() {
		defer wg2.Done()
		_, err1 = c2.ReadImage(ctx1, k, sess, "6#media0", 800, readFn)
	}()
	<-readStarted
	go func() {
		defer wg2.Done()
		img2, err2 = c2.ReadImage(t.Context(), k, sess, "6#media0", 800, readFn)
	}()
	waitForImageWaiters(t, &c2, 2)
	cancel1()
	waitForImageWaiters(t, &c2, 1)
	close(readRelease)
	wg2.Wait()

	if !errors.Is(err1, context.Canceled) {
		t.Fatalf("cancelled caller err = %v, want context.Canceled", err1)
	}
	if err2 != nil || img2.Data != "survived-cancel" || backendCtxErr.Load() != nil {
		t.Fatalf("surviving caller = %+v, %v (backendCtxErr=%v)", img2, err2, backendCtxErr.Load())
	}

	// When the sole waiter cancels, the backend context must be cancelled too.
	ctxSole, cancelSole := context.WithCancel(t.Context())
	backendCanceled := make(chan struct{})
	go func() {
		_, _ = c2.ReadImage(ctxSole, k, sess, "7#media0", 800, func(rctx context.Context) (proto.Image, error) {
			cancelSole()
			<-rctx.Done()
			close(backendCanceled)
			return proto.Image{}, rctx.Err()
		})
	}()
	select {
	case <-backendCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("backend context was not cancelled after all waiters left")
	}
}

func TestReadImageInvalidationFenceAndDeletedBypass(t *testing.T) {
	var c Cache
	ctx := t.Context()
	sess := Session{listed: true, rev: 1}
	k1 := keyOf("m1", "s1")
	k2 := keyOf("m1", "s2")
	k3 := keyOf("m2", "s1")

	var reads atomic.Int32
	fetch := func(v string) func(context.Context) (proto.Image, error) {
		return func(context.Context) (proto.Image, error) {
			reads.Add(1)
			return previewImg(v, 800), nil
		}
	}

	_, _ = c.ReadImage(ctx, k1, sess, "1#media0", 800, fetch("v1"))
	_, _ = c.ReadImage(ctx, k2, sess, "1#media0", 800, fetch("v2"))
	_, _ = c.ReadImage(ctx, k3, sess, "1#media0", 800, fetch("v3"))
	if reads.Load() != 3 {
		t.Fatalf("initial reads = %d, want 3", reads.Load())
	}

	// Session invalidation evicts only k1.
	c.Invalidate("m1", "s1")
	got, _ := c.ReadImage(ctx, k1, sess, "1#media0", 800, fetch("v1-refreshed"))
	if got.Data != "v1-refreshed" || reads.Load() != 4 {
		t.Fatalf("after session invalidate: got=%+v reads=%d", got, reads.Load())
	}
	if got2, _ := c.ReadImage(ctx, k2, sess, "1#media0", 800, fetch("unexpected")); got2.Data != "v2" {
		t.Fatalf("unrelated session evicted: got=%+v", got2)
	}

	// Machine invalidation evicts m1 sessions but keeps m2.
	c.InvalidateMachine("m1")
	if got3, _ := c.ReadImage(ctx, k3, sess, "1#media0", 800, fetch("unexpected")); got3.Data != "v3" {
		t.Fatalf("other machine evicted: got=%+v", got3)
	}
	if got2, _ := c.ReadImage(ctx, k2, sess, "1#media0", 800, fetch("v2-refreshed")); got2.Data != "v2-refreshed" {
		t.Fatalf("m1 session not evicted: got=%+v", got2)
	}

	// History change via ObserveIndexHistory invalidates session images.
	c.Store(k3, sess, Query{}, latestPage("hist-a", false, userItem(1, "hi")))
	c.ObserveIndexHistory(k3, sess, "hist-b")
	if got3, _ := c.ReadImage(ctx, k3, sess, "1#media0", 800, fetch("v3-hist-b")); got3.Data != "v3-hist-b" {
		t.Fatalf("history change did not evict image: got=%+v", got3)
	}

	// Clear drops all images.
	c.Clear()
	if got3, _ := c.ReadImage(ctx, k3, sess, "1#media0", 800, fetch("v3-cleared")); got3.Data != "v3-cleared" {
		t.Fatalf("clear did not evict image: got=%+v", got3)
	}

	// Invalidation while a read is in flight fences out stale cache writeback.
	started := make(chan struct{})
	release := make(chan struct{})
	var staleRes proto.Image
	done := make(chan struct{})
	go func() {
		defer close(done)
		staleRes, _ = c.ReadImage(ctx, k1, sess, "9#media0", 800, func(context.Context) (proto.Image, error) {
			close(started)
			<-release
			return previewImg("stale-inflight", 800), nil
		})
	}()
	<-started
	c.Invalidate("m1", "s1")
	close(release)
	<-done
	if staleRes.Data != "stale-inflight" {
		t.Fatalf("in-flight caller got %+v", staleRes)
	}
	fresh, _ := c.ReadImage(ctx, k1, sess, "9#media0", 800, fetch("fresh-after-fence"))
	if fresh.Data != "fresh-after-fence" {
		t.Fatalf("stale in-flight response poisoned cache: got %+v", fresh)
	}

	// Deleted session bypasses cache completely.
	delSess := Session{deleted: true}
	var delCalls int
	for i := range 2 {
		_, _ = c.ReadImage(ctx, k1, delSess, "9#media0", 800, func(context.Context) (proto.Image, error) {
			delCalls++
			return previewImg(fmt.Sprintf("del-%d", i), 800), nil
		})
	}
	if delCalls != 2 {
		t.Fatalf("deleted session calls = %d, want 2", delCalls)
	}
}

func TestReadImageBoundsTTLAndSafetyGuards(t *testing.T) {
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	c := Cache{
		now: func() time.Time { return now },
		images: imageCache{
			maxEntries: 2,
			maxBytes:   512,
			maxEntry:   300,
			ttl:        5 * time.Minute,
		},
	}
	ctx := t.Context()
	k := keyOf("m1", "s1")
	sess := Session{listed: true, rev: 1}

	var calls int
	read := func(img proto.Image, err error) func(context.Context) (proto.Image, error) {
		return func(context.Context) (proto.Image, error) {
			calls++
			return img, err
		}
	}

	// Errors, empty data, legacy non-preview fallbacks, and unsafe preview MIMEs must never be cached.
	if _, err := c.ReadImage(ctx, k, sess, "err", 800, read(proto.Image{}, errors.New("boom"))); err == nil {
		t.Fatal("expected error")
	}
	_, _ = c.ReadImage(ctx, k, sess, "empty", 800, read(proto.Image{Mime: "image/png", Preview: 800, Version: "v"}, nil))
	_, _ = c.ReadImage(ctx, k, sess, "legacy", 800, read(proto.Image{Mime: "image/png", Data: "raw", Preview: 0, Version: ""}, nil))
	_, _ = c.ReadImage(ctx, k, sess, "svg", 800, read(proto.Image{Mime: "image/svg+xml", Data: "PHN2Zz4=", Preview: 800, Version: "v1"}, nil))
	_, _ = c.ReadImage(ctx, k, sess, "html", 800, read(proto.Image{Mime: "text/html", Data: "PGgxPg==", Preview: 800, Version: "v1"}, nil))
	if len(c.images.entries) != 0 {
		t.Fatalf("unsafe/invalid entries cached: %d", len(c.images.entries))
	}

	// LRU maxEntries=2 evicts least-recently-used entry.
	_, _ = c.ReadImage(ctx, k, sess, "i1", 800, read(previewImg("a1", 800), nil))
	_, _ = c.ReadImage(ctx, k, sess, "i2", 800, read(previewImg("a2", 800), nil))
	// Touch i1 so i2 becomes LRU.
	_, _ = c.ReadImage(ctx, k, sess, "i1", 800, read(previewImg("unused", 800), nil))
	// Adding i3 evicts i2.
	_, _ = c.ReadImage(ctx, k, sess, "i3", 800, read(previewImg("a3", 800), nil))
	if len(c.images.entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(c.images.entries))
	}
	if _, ok := c.images.entries[imageKey{session: k, itemID: "i2", preview: 800}]; ok {
		t.Fatal("expected LRU entry i2 to be evicted")
	}

	// Oversized single entry (> maxEntry=300) is returned but does not evict existing entries.
	big := previewImg(strings.Repeat("x", 350), 800)
	gotBig, err := c.ReadImage(ctx, k, sess, "big", 800, read(big, nil))
	if err != nil || len(gotBig.Data) != 350 {
		t.Fatalf("oversized read = len %d, %v", len(gotBig.Data), err)
	}
	if len(c.images.entries) != 2 {
		t.Fatalf("oversized entry altered cached count: %d", len(c.images.entries))
	}

	// TTL expiry forces a re-read.
	callsBefore := calls
	now = now.Add(6 * time.Minute)
	gotExpired, err := c.ReadImage(ctx, k, sess, "i1", 800, read(previewImg("a1-fresh", 800), nil))
	if err != nil || gotExpired.Data != "a1-fresh" || calls != callsBefore+1 {
		t.Fatalf("after TTL: got=%+v err=%v calls=%d (before %d)", gotExpired, err, calls, callsBefore)
	}
}
