package models

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/platform"
)

// previewKeys are the settings working out what one start would use reads on most managers. A key that is missing here
// is still read once, in a statement of its own.
var previewKeys = []string{
	executionSettingsKey, discoveredOptInKey, LaunchersHiddenKey, LaunchersMachineKeysKey, LaunchersZshrcKey,
	ModelProfilesKey, ModelProfileStateKey, modelRolesKey, DirectionPinsKey, ModelRecordKey("agent.new"),
}

// PreviewReads are the settings as read to show what one or more starts would use: each is read once for all of them,
// and the first read brings previewKeys in one statement. What the process keeps for everybody (launcher and model
// lists, quotas, health, runtime declarations) works as in any other ctx, and what fills or stores such things leaves
// the preview first (outsidePreview): a value read here is never kept for a start.
type PreviewReads struct {
	mu     sync.Mutex
	primed bool
	vals   map[string]memoVal
	other  map[string]any // what previewOnce read, by name
}

func NewPreviewReads() *PreviewReads {
	return &PreviewReads{vals: map[string]memoVal{}, other: map[string]any{}}
}

type previewReadsKey struct{}

// In is ctx reading the settings through p.
func (p *PreviewReads) In(ctx context.Context) context.Context {
	return context.WithValue(ctx, previewReadsKey{}, p)
}

func previewOf(ctx context.Context) *PreviewReads {
	p, _ := ctx.Value(previewReadsKey{}).(*PreviewReads)
	return p
}

// outsidePreview is ctx reading the settings from the store: for what outlasts the preview it was called in. It leaves
// a settings memo behind too, since one started in the preview holds the preview's values.
func outsidePreview(ctx context.Context) context.Context {
	if previewOf(ctx) == nil {
		return ctx
	}
	return (*PreviewReads)(nil).In(context.WithValue(ctx, SettingsMemoKey{}, nil))
}

// previewSetting is st.Setting, which a preview answers from what it has read. Every call decodes into out anew.
func previewSetting(ctx context.Context, st platform.Store, key string, out any) (bool, error) {
	p := previewOf(ctx)
	if p == nil {
		return st.Setting(ctx, key, out)
	}
	v, err := p.read(ctx, st, key)
	if err != nil || !v.found {
		return false, err
	}
	return true, json.Unmarshal(v.raw, out)
}

// previewOnce is read, which a preview calls once for name unless it fails. Its callers share the answer and only read it.
func previewOnce[T any](ctx context.Context, name string, read func() (T, error)) (T, error) {
	p := previewOf(ctx)
	if p == nil {
		return read()
	}
	p.mu.Lock()
	kept, ok := p.other[name].(T)
	p.mu.Unlock()
	if ok {
		return kept, nil
	}
	v, err := read()
	if err == nil {
		p.mu.Lock()
		p.other[name] = v
		p.mu.Unlock()
	}
	return v, err
}

// read is key's value. A failed read is not kept: after a failed batch, each key is read, and fails, on its own.
func (p *PreviewReads) read(ctx context.Context, st platform.Store, key string) (memoVal, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	batch, ok := st.(interface {
		Settings(ctx context.Context, keys []string) (map[string]json.RawMessage, error)
	})
	if ok && !p.primed {
		p.primed = true
		if rows, err := batch.Settings(ctx, previewKeys); err == nil {
			for _, k := range previewKeys {
				raw, found := rows[k]
				p.vals[k] = memoVal{raw: raw, found: found}
			}
		}
	}
	if v, read := p.vals[key]; read {
		return v, nil
	}
	var raw json.RawMessage
	found, err := st.Setting(ctx, key, &raw)
	if err != nil {
		return memoVal{}, err
	}
	p.vals[key] = memoVal{raw: raw, found: found}
	return p.vals[key], nil
}

// forget lets the next read of key ask the store: it was written meanwhile. The nil p is no preview.
func (p *PreviewReads) forget(key string) {
	if p != nil {
		p.mu.Lock()
		delete(p.vals, key)
		p.mu.Unlock()
	}
}
