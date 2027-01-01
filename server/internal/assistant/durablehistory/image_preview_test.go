package durablehistory

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type imageItemStore struct {
	*pageStore
	items map[string]*logwire.Item
}

func (s *imageItemStore) ConversationItem(_ context.Context, machine, sid, history, itemID string) (*logwire.Item, error) {
	return s.items[machine+"|"+sid+"|"+history+"|"+itemID], nil
}

func newImagePreviewFixture(t *testing.T, items []proto.Item, rev int64) (*Component, *deltaHost, *deltaNode, *imageItemStore) {
	t.Helper()
	c, host, node, base := newDeltaFixture(t)
	st := &imageItemStore{pageStore: base, items: map[string]*logwire.Item{}}
	host.SetStore(st)
	host.setSession(proto.Session{SessionID: "s1", Assistant: true, Rev: rev})
	seedDeltaHistory(t, base, items, rev)
	for _, it := range items {
		copyIt := it
		st.items["pc|s1|h1|"+it.ID] = &logwire.Item{Item: copyIt, Complete: true}
	}
	return c, host, node, st
}

func makeTestPNG(t *testing.T, w, h int, alpha uint8) string {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(x % 255), G: uint8(y % 255), B: 180, A: alpha})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func decodeReturnedImage(t *testing.T, raw json.RawMessage) (proto.Image, image.Config) {
	t.Helper()
	var img proto.Image
	if err := json.Unmarshal(raw, &img); err != nil {
		t.Fatalf("unmarshal proto.Image: %v", err)
	}
	data, err := base64.StdEncoding.DecodeString(img.Data)
	if err != nil {
		t.Fatalf("decode base64: %v", err)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode image config: %v", err)
	}
	return img, cfg
}

func TestDurableHistoryImagePreviewLocalScaleAndCache(t *testing.T) {
	bigOpaque := makeTestPNG(t, 1200, 600, 255)
	smallAlpha := makeTestPNG(t, 120, 80, 128)
	c, _, node, _ := newImagePreviewFixture(t, []proto.Item{
		{ID: "1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "screenshots"},
		{ID: "1#media0", Seq: 2, Role: "user", Kind: proto.KindImage, Image: &proto.Image{Mime: "image/png", Data: bigOpaque}},
		{ID: "1#media1", Seq: 3, Role: "assistant", Kind: proto.KindImage, Image: &proto.Image{Mime: "image/png", Data: smallAlpha}},
	}, 5)

	callImage := func(itemID string, preview int) (json.RawMessage, bool, error) {
		params := map[string]any{"session_id": "s1", "item_id": itemID}
		if preview != 0 {
			params["preview"] = preview
		}
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		return c.Answer(t.Context(), "pc", "session.image", raw)
	}

	// Preview=800 scales 1200x600 opaque PNG locally to 800x400 JPEG without calling the remote node.
	raw800, handled, err := callImage("1#media0", 800)
	if err != nil || !handled {
		t.Fatalf("preview 800: handled=%v err=%v", handled, err)
	}
	img800, cfg800 := decodeReturnedImage(t, raw800)
	if img800.Preview != 800 || img800.Version == "" || img800.Mime != "image/jpeg" {
		t.Fatalf("preview 800 metadata = %+v", img800)
	}
	if cfg800.Width != 800 || cfg800.Height != 400 {
		t.Fatalf("preview 800 dims = %dx%d, want 800x400", cfg800.Width, cfg800.Height)
	}
	if len(node.snapshot()) != 0 {
		t.Fatalf("durable preview penetrated node: %+v", node.snapshot())
	}

	// Repeated preview=800 hits the in-memory preview cache and returns identical payload.
	raw800Hit, handled, err := callImage("1#media0", 800)
	if err != nil || !handled || !bytes.Equal(raw800, raw800Hit) {
		t.Fatalf("cache hit mismatch: handled=%v err=%v equal=%v", handled, err, bytes.Equal(raw800, raw800Hit))
	}

	// Preview=320 produces an isolated 320x160 preview, while preview=0 returns the original 1200x600 PNG.
	raw320, handled, err := callImage("1#media0", 320)
	if err != nil || !handled {
		t.Fatalf("preview 320: handled=%v err=%v", handled, err)
	}
	img320, cfg320 := decodeReturnedImage(t, raw320)
	if img320.Preview != 320 || cfg320.Width != 320 || cfg320.Height != 160 {
		t.Fatalf("preview 320 = %+v (%dx%d)", img320, cfg320.Width, cfg320.Height)
	}

	rawOrig, handled, err := callImage("1#media0", 0)
	if err != nil || !handled {
		t.Fatalf("original: handled=%v err=%v", handled, err)
	}
	imgOrig, cfgOrig := decodeReturnedImage(t, rawOrig)
	if imgOrig.Preview != 0 || imgOrig.Mime != "image/png" || cfgOrig.Width != 1200 || cfgOrig.Height != 600 {
		t.Fatalf("original = %+v (%dx%d)", imgOrig, cfgOrig.Width, cfgOrig.Height)
	}

	// Small transparent image is never enlarged and preserves PNG format.
	rawSmall, handled, err := callImage("1#media1", 800)
	if err != nil || !handled {
		t.Fatalf("small preview: handled=%v err=%v", handled, err)
	}
	imgSmall, cfgSmall := decodeReturnedImage(t, rawSmall)
	if imgSmall.Preview != 800 || imgSmall.Mime != "image/png" || cfgSmall.Width != 120 || cfgSmall.Height != 80 {
		t.Fatalf("small preview = %+v (%dx%d)", imgSmall, cfgSmall.Width, cfgSmall.Height)
	}
}

func TestDurableHistoryImagePreviewValidationAndDirtyFallthrough(t *testing.T) {
	c, _, _, _ := newImagePreviewFixture(t, []proto.Item{
		{ID: "1#media0", Seq: 1, Role: "user", Kind: proto.KindImage, Image: &proto.Image{
			Mime: "image/png", Data: base64.StdEncoding.EncodeToString([]byte("not-a-valid-png")),
		}},
	}, 2)

	// Invalid preview bounds return an error immediately.
	for _, bad := range []int{-1, proto.ThumbMax + 1} {
		raw, _ := json.Marshal(map[string]any{"session_id": "s1", "item_id": "1#media0", "preview": bad})
		_, handled, err := c.Answer(t.Context(), "pc", "session.image", raw)
		if !handled || !errors.Is(err, errInvalidPreviewSize) {
			t.Fatalf("preview=%d: handled=%v err=%v, want errInvalidPreviewSize", bad, handled, err)
		}
	}

	// Corrupt raster image returns proto.CodeNoThumbnail.
	rawCorrupt, _ := json.Marshal(map[string]any{"session_id": "s1", "item_id": "1#media0", "preview": 800})
	_, handled, err := c.Answer(t.Context(), "pc", "session.image", rawCorrupt)
	var rpcErr *rpc.Error
	if !handled || !errors.As(err, &rpcErr) || rpcErr.Code != proto.CodeNoThumbnail {
		t.Fatalf("corrupt image: handled=%v err=%v, want %s", handled, err, proto.CodeNoThumbnail)
	}

	// Marking conversation changed makes durable history fall through cleanly.
	c.MarkChanged("pc", "s1")
	_, handled, err = c.Answer(t.Context(), "pc", "session.image", rawCorrupt)
	if handled || err != nil {
		t.Fatalf("dirty conversation: handled=%v err=%v, want fallthrough", handled, err)
	}
}

func TestPreviewImageCacheSingleflightAndBounds(t *testing.T) {
	cache := previewImageCache{
		maxEntries: 2,
		maxBytes:   512,
		maxEntry:   300,
	}
	big := proto.Image{Mime: "image/png", Data: makeTestPNG(t, 400, 200, 255)}

	// Concurrent getOrRender for the same key coalesces through singleflight.
	const n = 6
	var wg sync.WaitGroup
	outs := make([]json.RawMessage, n)
	errs := make([]error, n)
	var completed atomic.Int32
	for i := range n {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			outs[idx], errs[idx] = cache.getOrRender(t.Context(), "pc", "s1", "h1", "1#media0", 200, &big)
			if errs[idx] == nil {
				completed.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if completed.Load() != n {
		t.Fatalf("completed = %d, want %d (errs=%v)", completed.Load(), n, errs)
	}
	for i := 1; i < n; i++ {
		if !bytes.Equal(outs[0], outs[i]) {
			t.Fatalf("caller %d received different bytes", i)
		}
	}

	// LRU eviction bounds entries and skips oversized entries.
	k1 := previewImageKey{machine: "pc", sessionID: "s1", history: "h1", itemID: "a", preview: 200, version: "v1"}
	k2 := previewImageKey{machine: "pc", sessionID: "s1", history: "h1", itemID: "b", preview: 200, version: "v2"}
	k3 := previewImageKey{machine: "pc", sessionID: "s1", history: "h1", itemID: "c", preview: 200, version: "v3"}
	kBig := previewImageKey{machine: "pc", sessionID: "s1", history: "h1", itemID: "big", preview: 200, version: "vb"}

	bounded := previewImageCache{maxEntries: 2, maxBytes: 512, maxEntry: 250}
	bounded.put(k1, json.RawMessage(`{"data":"one"}`))
	bounded.put(k2, json.RawMessage(`{"data":"two"}`))
	if _, ok := bounded.get(k1); !ok {
		t.Fatal("expected k1 hit")
	}
	bounded.put(k3, json.RawMessage(`{"data":"three"}`))
	if _, ok := bounded.get(k2); ok {
		t.Fatal("expected LRU k2 to be evicted")
	}
	bounded.put(kBig, bytes.Repeat([]byte("a"), 300))
	if _, ok := bounded.get(kBig); ok {
		t.Fatal("oversized entry must not be stored")
	}
	if _, ok := bounded.get(k1); !ok {
		t.Fatal("oversized entry must not evict existing k1")
	}
}
