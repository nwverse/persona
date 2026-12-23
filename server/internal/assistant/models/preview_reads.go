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
	LaunchersDefaultPermissionModesKey, ModelProfilesKey, ModelProfileStateKey, ModelTerminalCooldownKey, PurposeDisabledKey,
	ModelRecordKey("agent.new"),
}

// WithPreviewReads is ctx for a view that shows what one or more starts would use, and starts and writes nothing: each
// setting is read once for all of them, the model profiles' too, and the first read brings previewKeys in one
// statement. Under WithSettingsMemo alone the profiles are read every time, since an edit reads them before it writes.
func WithPreviewReads(ctx context.Context) context.Context {
	if m, ok := ctx.Value(SettingsMemoKey{}).(*settingsMemo); ok && m.preview {
		return ctx
	}
	return context.WithValue(ctx, SettingsMemoKey{}, &settingsMemo{vals: map[string]memoVal{}, preview: true})
}

// withoutSettingsMemo is ctx for work that goes on after the request it began in: that request's reads are not its own.
func withoutSettingsMemo(ctx context.Context) context.Context {
	if _, ok := ctx.Value(SettingsMemoKey{}).(*settingsMemo); !ok {
		return ctx
	}
	return context.WithValue(ctx, SettingsMemoKey{}, nil)
}

// previewSetting is MemoSetting under WithPreviewReads, and st.Setting in every other ctx.
func previewSetting(ctx context.Context, st platform.Store, key string, out any) (bool, error) {
	if m, ok := ctx.Value(SettingsMemoKey{}).(*settingsMemo); ok && m.preview {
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
