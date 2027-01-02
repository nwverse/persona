package sessioncache

import (
	"container/list"
	"context"
	"errors"
	"net/url"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/hub/files/servemime"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// MaxImageEntries bounds how many session images and previews stay cached in hub memory.
	MaxImageEntries = 512
	// MaxImageBytes bounds total memory held by cached session images and previews.
	MaxImageBytes = 32 << 20
	// MaxImageEntryBytes skips caching an oversized single image so one large original never evicts dozens of previews.
	MaxImageEntryBytes = 2 << 20
	// ImageTTL bounds how long a cached image or preview may be served without re-reading the source.
	ImageTTL = 10 * time.Minute
)

// ErrInvalidPreviewSize reports an out-of-range or malformed preview query parameter.
var ErrInvalidPreviewSize = errors.New("invalid image preview size")

type imageKey struct {
	session Key
	itemID  string
	preview int
}

type imageEntry struct {
	key       imageKey
	image     proto.Image
	bytes     int
	expiresAt time.Time
	elem      *list.Element
}

type imageCache struct {
	maxEntries int
	maxBytes   int
	maxEntry   int
	ttl        time.Duration

	lru       *list.List
	entries   map[imageKey]*imageEntry
	bySession map[Key]map[imageKey]struct{}
	total     int
}

func (ic *imageCache) limits() (maxEntries, maxBytes, maxEntry int, ttl time.Duration) {
	maxEntries = ic.maxEntries
	if maxEntries <= 0 {
		maxEntries = MaxImageEntries
	}
	maxBytes = ic.maxBytes
	if maxBytes <= 0 {
		maxBytes = MaxImageBytes
	}
	maxEntry = ic.maxEntry
	if maxEntry <= 0 {
		maxEntry = MaxImageEntryBytes
	}
	ttl = ic.ttl
	if ttl <= 0 {
		ttl = ImageTTL
	}
	return maxEntries, maxBytes, maxEntry, ttl
}

func imageEntryBytes(k imageKey, img proto.Image) int {
	return len(k.session.machineID) + len(k.session.sessionID) + len(k.itemID) +
		len(img.Mime) + len(img.Data) + len(img.Version) + 64
}

func imageCacheable(img proto.Image, preview int) bool {
	if img.Data == "" {
		return false
	}
	if preview != 0 {
		if img.Preview != preview || img.Version == "" {
			return false
		}
		if _, ok := servemime.Thumb(img.Mime); !ok {
			return false
		}
	}
	return true
}

func (ic *imageCache) getLocked(k imageKey, now time.Time) (proto.Image, bool) {
	e := ic.entries[k]
	if e == nil {
		return proto.Image{}, false
	}
	if !e.expiresAt.After(now) {
		ic.removeEntryLocked(e)
		return proto.Image{}, false
	}
	ic.lru.MoveToFront(e.elem)
	return e.image, true
}

func (ic *imageCache) putLocked(k imageKey, img proto.Image, now time.Time) {
	maxEntries, maxBytes, maxEntry, ttl := ic.limits()
	size := imageEntryBytes(k, img)
	if size <= 0 || size > maxEntry || size > maxBytes {
		return
	}
	if ic.lru == nil {
		ic.lru = list.New()
		ic.entries = map[imageKey]*imageEntry{}
		ic.bySession = map[Key]map[imageKey]struct{}{}
	}
	if prev := ic.entries[k]; prev != nil {
		ic.removeEntryLocked(prev)
	}
	e := &imageEntry{
		key:       k,
		image:     img,
		bytes:     size,
		expiresAt: now.Add(ttl),
	}
	e.elem = ic.lru.PushFront(e)
	ic.entries[k] = e
	sess := ic.bySession[k.session]
	if sess == nil {
		sess = map[imageKey]struct{}{}
		ic.bySession[k.session] = sess
	}
	sess[k] = struct{}{}
	ic.total += size
	ic.evictOverflowLocked(maxEntries, maxBytes, now)
}

func (ic *imageCache) evictOverflowLocked(maxEntries, maxBytes int, now time.Time) {
	for ic.lru != nil && (len(ic.entries) > maxEntries || ic.total > maxBytes) {
		back := ic.lru.Back()
		if back == nil {
			break
		}
		ic.removeEntryLocked(back.Value.(*imageEntry))
	}
	for ic.lru != nil {
		back := ic.lru.Back()
		if back == nil {
			break
		}
		e := back.Value.(*imageEntry)
		if e.expiresAt.After(now) {
			break
		}
		ic.removeEntryLocked(e)
	}
}

func (ic *imageCache) removeEntryLocked(e *imageEntry) {
	if e == nil {
		return
	}
	if e.elem != nil && ic.lru != nil {
		ic.lru.Remove(e.elem)
		e.elem = nil
	}
	delete(ic.entries, e.key)
	if sess := ic.bySession[e.key.session]; sess != nil {
		delete(sess, e.key)
		if len(sess) == 0 {
			delete(ic.bySession, e.key.session)
		}
	}
	ic.total -= e.bytes
	if ic.total < 0 {
		ic.total = 0
	}
}

func (ic *imageCache) evictSessionLocked(session Key) {
	sess := ic.bySession[session]
	if len(sess) == 0 {
		return
	}
	for k := range sess {
		ic.removeEntryLocked(ic.entries[k])
	}
}

func (ic *imageCache) evictMachineLocked(machineID string) {
	if len(ic.bySession) == 0 {
		return
	}
	var sessions []Key
	for session := range ic.bySession {
		if session.machineID == machineID {
			sessions = append(sessions, session)
		}
	}
	for _, session := range sessions {
		ic.evictSessionLocked(session)
	}
}

func (ic *imageCache) clearLocked() {
	ic.lru = nil
	ic.entries = nil
	ic.bySession = nil
	ic.total = 0
}

type imageFlights struct {
	mu sync.Mutex
	m  map[imageFlightKey]*imageFlight
}

type imageFlightKey struct {
	ticket  Ticket
	session Key
	itemID  string
	preview int
}

type imageFlight struct {
	done      chan struct{}
	image     proto.Image
	err       error
	completed bool
	waiters   int
	cancel    context.CancelFunc
}

func (r *imageFlights) forget(k imageFlightKey, f *imageFlight) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.m[k] == f {
		delete(r.m, k)
	}
}

// SessionImageParams parses the hub's session.image RPC parameters and optional preview bound from query values.
func SessionImageParams(sid, iid string, query url.Values) (map[string]any, int, error) {
	params := map[string]any{"session_id": sid, "item_id": iid}
	if !query.Has("preview") {
		return params, 0, nil
	}
	preview := atoi(query.Get("preview"))
	if preview <= 0 || preview > proto.ThumbMax {
		return nil, 0, ErrInvalidPreviewSize
	}
	params["preview"] = preview
	return params, preview, nil
}

// ReadImage serves a cached session image or preview when fresh and valid, or coalesces concurrent remote reads
// for the same (machine, session, item, preview) under the session's invalidation fence. Deleted sessions bypass
// the cache. Errors, legacy non-preview fallbacks, unsafe preview MIME types, and entries above MaxImageEntryBytes
// are returned to callers without being stored.
func (c *Cache) ReadImage(ctx context.Context, key Key, session Session, itemID string, preview int, read func(context.Context) (proto.Image, error)) (proto.Image, error) {
	if c == nil || session.deleted || itemID == "" || preview < 0 || preview > proto.ThumbMax {
		return read(ctx)
	}
	if err := ctx.Err(); err != nil {
		return proto.Image{}, err
	}
	k := imageKey{session: key, itemID: itemID, preview: preview}
	c.mu.Lock()
	ticket := Ticket{key: key, epoch: c.fenceEpochLocked(key), machineGen: c.machineGen[key.machineID], global: c.generation}
	now := c.nowLocked()
	if img, ok := c.images.getLocked(k, now); ok {
		c.mu.Unlock()
		return img, nil
	}
	c.mu.Unlock()

	fk := imageFlightKey{ticket: ticket, session: key, itemID: itemID, preview: preview}
	c.imageReads.mu.Lock()
	f := c.imageReads.m[fk]
	if f == nil {
		// Detach the first caller's cancellation and deadline so one short-lived waiter cannot abort co-waiters;
		// the shared read cancels only when every waiter has left.
		readCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		f = &imageFlight{done: make(chan struct{}), cancel: cancel}
		if c.imageReads.m == nil {
			c.imageReads.m = map[imageFlightKey]*imageFlight{}
		}
		c.imageReads.m[fk] = f
		go func() {
			defer func() {
				c.imageReads.forget(fk, f)
				cancel()
				close(f.done)
			}()
			img, err := read(readCtx)
			if err == nil && imageCacheable(img, preview) {
				c.mu.Lock()
				if c.ticketValidLocked(ticket) {
					c.images.putLocked(k, img, c.nowLocked())
				}
				c.mu.Unlock()
			}
			f.image, f.err = img, err
			f.completed = true
		}()
	}
	f.waiters++
	c.imageReads.mu.Unlock()

	select {
	case <-f.done:
		if !f.completed {
			return proto.Image{}, context.Canceled
		}
		return f.image, f.err
	case <-ctx.Done():
		c.imageReads.mu.Lock()
		f.waiters--
		if f.waiters == 0 {
			if c.imageReads.m[fk] == f {
				delete(c.imageReads.m, fk)
			}
			f.cancel()
		}
		c.imageReads.mu.Unlock()
		return proto.Image{}, ctx.Err()
	}
}

func (c *Cache) nowLocked() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}
