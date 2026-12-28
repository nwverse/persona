package xcall

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// VoiceModels is the cached response payload from a voice extension's GET /models endpoint.
type VoiceModels struct {
	Models  []assistantwire.ModelChoice `json:"models"`
	Default string                      `json:"default"`
}

const (
	VoiceModelsTTL          = 30 * time.Second
	VoiceModelsErrTTL       = 5 * time.Second
	VoiceModelsFetchTimeout = 5 * time.Second
)

// VoiceModelCache caches voice extension model choices with per-extension singleflight,
// runtime-instance fencing, short positive/negative TTLs, and explicit lifecycle invalidation.
type VoiceModelCache struct {
	mu       sync.Mutex
	now      func() time.Time
	entries  map[string]voiceModelCacheEntry
	inflight map[string]*voiceModelFlight
	gen      uint64
}

type voiceModelCacheEntry struct {
	token     any
	res       VoiceModels
	err       error
	expiresAt time.Time
}

type voiceModelFlight struct {
	done  chan struct{}
	token any
	gen   uint64
	res   VoiceModels
	err   error
}

func (c *VoiceModelCache) currentTime() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func cloneVoiceModels(m VoiceModels) VoiceModels {
	m.Models = slices.Clone(m.Models)
	return m
}

// Invalidate drops cached and in-flight model choices for id (empty id clears all entries)
// and advances the cache generation so racing in-flight fetches cannot repopulate stale data.
func (c *VoiceModelCache) Invalidate(id string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	if id == "" {
		clear(c.entries)
		clear(c.inflight)
		return
	}
	extID := strings.TrimPrefix(id, "plugin.")
	delete(c.entries, extID)
	delete(c.inflight, extID)
}

// Get returns cached model choices for extID fenced by runtimeToken, or coalesces a single
// HTTP fetch against client across concurrent callers.
func (c *VoiceModelCache) Get(ctx context.Context, extID string, runtimeToken any, client *http.Client) (VoiceModels, error) {
	var zero VoiceModels
	c.mu.Lock()
	now := c.currentTime()
	if entry, ok := c.entries[extID]; ok && entry.token == runtimeToken && now.Before(entry.expiresAt) {
		c.mu.Unlock()
		return cloneVoiceModels(entry.res), entry.err
	}
	if ctx.Err() != nil {
		c.mu.Unlock()
		return zero, i18n.Err("hub-model_extensions.unreadable")
	}
	if fl, ok := c.inflight[extID]; ok && fl.token == runtimeToken {
		c.mu.Unlock()
		select {
		case <-fl.done:
			return cloneVoiceModels(fl.res), fl.err
		case <-ctx.Done():
			return zero, i18n.Err("hub-model_extensions.unreadable")
		}
	}
	if c.inflight == nil {
		c.inflight = make(map[string]*voiceModelFlight)
	}
	fl := &voiceModelFlight{done: make(chan struct{}), token: runtimeToken, gen: c.gen}
	c.inflight[extID] = fl
	c.mu.Unlock()

	go func() {
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), VoiceModelsFetchTimeout)
		defer cancel()
		res, err := fetchVoiceModels(fetchCtx, client)

		c.mu.Lock()
		if c.inflight[extID] == fl {
			delete(c.inflight, extID)
		}
		fl.res, fl.err = res, err
		if c.gen == fl.gen {
			if c.entries == nil {
				c.entries = make(map[string]voiceModelCacheEntry)
			}
			ttl := VoiceModelsTTL
			if err != nil {
				ttl = VoiceModelsErrTTL
			}
			c.entries[extID] = voiceModelCacheEntry{
				token:     runtimeToken,
				res:       cloneVoiceModels(res),
				err:       err,
				expiresAt: c.currentTime().Add(ttl),
			}
		}
		c.mu.Unlock()
		close(fl.done)
	}()

	select {
	case <-fl.done:
		return cloneVoiceModels(fl.res), fl.err
	case <-ctx.Done():
		return zero, i18n.Err("hub-model_extensions.unreadable")
	}
}

func fetchVoiceModels(ctx context.Context, client *http.Client) (VoiceModels, error) {
	var result VoiceModels
	req, err := http.NewRequestWithContext(ctx, "GET", "http://plugin/models", nil)
	if err != nil {
		return result, err
	}
	response, err := client.Do(req)
	if err != nil {
		return result, i18n.Err("hub-model_extensions.unreadable")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return result, i18n.Err("hub-model_extensions.unavailable")
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&result); err != nil {
		return result, i18n.Err("hub-model_extensions.malformed")
	}
	return result, nil
}
