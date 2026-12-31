package durablehistory

import (
	"bytes"
	"container/list"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // decoders for image.Decode
	"image/jpeg"
	"image/png"
	"io"
	"sync"
	"time"

	_ "golang.org/x/image/bmp"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
	"golang.org/x/sync/singleflight"

	"github.com/nwverse/persona/server/internal/imageorient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	previewMaxSourceBytes = 64 << 20
	previewMaxPixels      = 100 << 20
	previewCacheEntries   = 256
	previewCacheBytes     = 16 << 20
	previewCacheMaxEntry  = 2 << 20
	previewRenderTimeout  = 25 * time.Second
)

var errInvalidPreviewSize = errors.New("invalid image preview size")

// Bound concurrent raster decodes in durable history so a burst of preview misses cannot starve memory or CPU.
var durablePreviewSlot = make(chan struct{}, 2)

type previewImageKey struct {
	machine   string
	sessionID string
	history   string
	itemID    string
	preview   int
	version   string
}

type previewImageEntry struct {
	key   previewImageKey
	raw   json.RawMessage
	bytes int
	elem  *list.Element
}

type previewImageCache struct {
	mu         sync.Mutex
	lru        *list.List
	entries    map[previewImageKey]*previewImageEntry
	total      int
	maxEntries int
	maxBytes   int
	maxEntry   int
	flights    singleflight.Group
}

func (c *previewImageCache) limits() (maxEntries, maxBytes, maxEntry int) {
	maxEntries = c.maxEntries
	if maxEntries <= 0 {
		maxEntries = previewCacheEntries
	}
	maxBytes = c.maxBytes
	if maxBytes <= 0 {
		maxBytes = previewCacheBytes
	}
	maxEntry = c.maxEntry
	if maxEntry <= 0 {
		maxEntry = previewCacheMaxEntry
	}
	return maxEntries, maxBytes, maxEntry
}

func (c *previewImageCache) get(k previewImageKey) (json.RawMessage, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[k]
	if e == nil {
		return nil, false
	}
	c.lru.MoveToFront(e.elem)
	return append(json.RawMessage(nil), e.raw...), true
}

func (c *previewImageCache) put(k previewImageKey, raw json.RawMessage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	maxEntries, maxBytes, maxEntry := c.limits()
	size := len(k.machine) + len(k.sessionID) + len(k.history) + len(k.itemID) + len(k.version) + len(raw) + 64
	if size <= 0 || size > maxEntry || size > maxBytes {
		return
	}
	if c.lru == nil {
		c.lru = list.New()
		c.entries = map[previewImageKey]*previewImageEntry{}
	}
	if prev := c.entries[k]; prev != nil {
		c.removeLocked(prev)
	}
	e := &previewImageEntry{
		key:   k,
		raw:   append(json.RawMessage(nil), raw...),
		bytes: size,
	}
	e.elem = c.lru.PushFront(e)
	c.entries[k] = e
	c.total += size
	for len(c.entries) > maxEntries || c.total > maxBytes {
		back := c.lru.Back()
		if back == nil {
			break
		}
		c.removeLocked(back.Value.(*previewImageEntry))
	}
}

func (c *previewImageCache) removeLocked(e *previewImageEntry) {
	if e == nil {
		return
	}
	if e.elem != nil && c.lru != nil {
		c.lru.Remove(e.elem)
		e.elem = nil
	}
	delete(c.entries, e.key)
	c.total -= e.bytes
	if c.total < 0 {
		c.total = 0
	}
}

func (c *previewImageCache) getOrRender(ctx context.Context, machine, sessionID, history, itemID string, preview int, source *proto.Image) (json.RawMessage, error) {
	if preview <= 0 || preview > proto.ThumbMax {
		return nil, errInvalidPreviewSize
	}
	version := source.ContentVersion()
	key := previewImageKey{
		machine:   machine,
		sessionID: sessionID,
		history:   history,
		itemID:    itemID,
		preview:   preview,
		version:   version,
	}
	if cached, ok := c.get(key); ok {
		return cached, nil
	}
	flightKey := fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%d\x00%s", machine, sessionID, history, itemID, preview, version)
	ch := c.flights.DoChan(flightKey, func() (any, error) {
		if cached, ok := c.get(key); ok {
			return cached, nil
		}
		renderCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), previewRenderTimeout)
		defer cancel()
		img, err := renderSessionImagePreviewBounded(renderCtx, source, preview)
		if err != nil {
			return nil, err
		}
		out, err := json.Marshal(img)
		if err != nil {
			return nil, err
		}
		c.put(key, out)
		return json.RawMessage(out), nil
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		raw, _ := res.Val.(json.RawMessage)
		return append(json.RawMessage(nil), raw...), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func renderSessionImagePreviewBounded(ctx context.Context, source *proto.Image, size int) (*proto.Image, error) {
	select {
	case durablePreviewSlot <- struct{}{}:
		defer func() { <-durablePreviewSlot }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return renderSessionImagePreview(source, size)
}

// renderSessionImagePreview scales a persisted session image down to size, matching the node's preview contract.
func renderSessionImagePreview(source *proto.Image, size int) (*proto.Image, error) {
	noPreview := &rpc.Error{Code: proto.CodeNoThumbnail, Message: "no preview for this image"}
	if source == nil || source.Data == "" || len(source.Data) > base64.StdEncoding.EncodedLen(previewMaxSourceBytes) {
		return nil, noPreview
	}
	data, err := base64.StdEncoding.DecodeString(source.Data)
	if err != nil || len(data) > previewMaxSourceBytes {
		return nil, noPreview
	}
	r := bytes.NewReader(data)
	cfg, format, err := image.DecodeConfig(r)
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > previewMaxPixels/cfg.Height {
		return nil, noPreview
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil, noPreview
	}
	preview := &proto.Image{Preview: size, Version: source.ContentVersion()}
	if max(cfg.Width, cfg.Height) <= size {
		preview.Mime, preview.Data = "image/"+format, source.Data
		return preview, nil
	}
	orientation := 1
	if format == "jpeg" {
		orientation = imageorient.JPEG(r, previewMaxSourceBytes)
		if _, err := r.Seek(0, io.SeekStart); err != nil {
			return nil, noPreview
		}
	}
	src, _, err := image.Decode(r)
	if err != nil {
		return nil, noPreview
	}
	if orientation >= 2 && orientation <= 8 {
		src = imageorient.Image{Image: src, Orientation: orientation}
	}
	mimeType, encoded, err := encodePreviewThumb(src, size)
	if err != nil {
		return nil, noPreview
	}
	preview.Mime = mimeType
	preview.Data = base64.StdEncoding.EncodeToString(encoded)
	return preview, nil
}

func encodePreviewThumb(img image.Image, size int) (string, []byte, error) {
	o, ok := img.(interface{ Opaque() bool })
	opaque := ok && o.Opaque()
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w > size || h > size {
		if w >= h {
			w, h = size, max(1, h*size/b.Dx())
		} else {
			w, h = max(1, w*size/b.Dy()), size
		}
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)
		img = dst
	}
	var buf bytes.Buffer
	if opaque {
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 82}); err != nil {
			return "", nil, err
		}
		return "image/jpeg", buf.Bytes(), nil
	}
	if err := png.Encode(&buf, img); err != nil {
		return "", nil, err
	}
	return "image/png", buf.Bytes(), nil
}
