package models

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/platform"
)

// previewKeys are the settings working out what one start would use reads on most managers. A key that is missing here
// is still read once, in a statement of its own.
var previewKeys = []string{
	executionSettingsKey, discoveredOptInKey, LaunchersHiddenKey, LaunchersMachineKeysKey, LaunchersZshrcKey,
	ModelProfilesKey, ModelProfileStateKey, DirectionPinsKey, ModelRecordKey("agent.new"),
}

// PreviewReads are the settings read to show what one or more starts would use: each is read once for all of them, the
// model profiles' and the direction leads' pins too, and the first read brings previewKeys in one statement. Only for
// working out what is shown: what starts an Agent or edits a setting reads the store itself.
type PreviewReads struct{ memo *settingsMemo }

func NewPreviewReads() *PreviewReads {
	return &PreviewReads{&settingsMemo{vals: map[string]memoVal{}, preview: true}}
}

// In is ctx reading the settings through p.
func (p *PreviewReads) In(ctx context.Context) context.Context {
	return context.WithValue(ctx, SettingsMemoKey{}, p.memo)
}

// previewing says ctx reads the settings through a PreviewReads.
func previewing(ctx context.Context) bool {
	m, ok := ctx.Value(SettingsMemoKey{}).(*settingsMemo)
	return ok && m.preview
}

// withoutSettingsMemo is ctx for work that outlasts what ctx has read: a refresh that goes on after the request, a
// setting made from others.
func withoutSettingsMemo(ctx context.Context) context.Context {
	if _, ok := ctx.Value(SettingsMemoKey{}).(*settingsMemo); !ok {
		return ctx
	}
	return context.WithValue(ctx, SettingsMemoKey{}, nil)
}

// previewSetting is MemoSetting in a preview, and st.Setting in every other ctx: an edit reads a setting before it
// writes it, also in a request that keeps its other settings (WithSettingsMemo).
func previewSetting(ctx context.Context, st platform.Store, key string, out any) (bool, error) {
	if previewing(ctx) {
		return MemoSetting(ctx, st, key, out)
	}
	return st.Setting(ctx, key, out)
}

// prime reads previewKeys in one statement, once, for a preview's memo; it answers key when that is one of them. After
// a failed read each key is read, and fails, on its own.
func (m *settingsMemo) prime(ctx context.Context, st platform.Store, key string) (memoVal, bool) {
	batch, ok := st.(interface {
		Settings(ctx context.Context, keys []string) (map[string]json.RawMessage, error)
	})
	m.mu.Lock()
	first := ok && m.preview && !m.primed
	m.primed = m.primed || first
	m.mu.Unlock()
	if !first {
		return memoVal{}, false
	}
	rows, err := batch.Settings(ctx, previewKeys)
	if err != nil {
		return memoVal{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, k := range previewKeys {
		if _, read := m.vals[k]; !read {
			raw, found := rows[k]
			m.vals[k] = memoVal{raw: raw, found: found}
		}
	}
	v, hit := m.vals[key]
	return v, hit
}
