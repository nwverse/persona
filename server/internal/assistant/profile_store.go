package assistant

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/i18n"
)

var errProfileConflict = i18n.Err("extension-status.settings_moved")

// profileWrite binds every part of a settings edit to the same store and the revision used to compute it. A custom
// writer may include other rows, but must make the revision check inside its transaction, never before it.
type profileWrite struct {
	store    Store
	revision int64
}

type profileSave func(context.Context, profileWrite, Settings) error

func (s *Service) profileForEdit(ctx context.Context) (Settings, profileWrite, error) {
	w := profileWrite{store: s.store()}
	var v Settings
	var err error
	if w.store == nil {
		// No database at admission: the cache is the only copy.
		s.prefs.mu.Lock()
		if s.prefs.cached != nil {
			v = *s.prefs.cached
		}
		s.prefs.mu.Unlock()
	} else if rs, ok := w.store.(conversationGroupRevisionStore); ok {
		v, w.revision, err = readRevisionProfile(ctx, rs)
	} else if attention, ok := w.store.(attentionPreferenceStore); ok {
		v.attentionDigest, err = attention.SettingsWithAttentionDigest(ctx, settingsKey, &v)
	} else {
		_, err = w.store.Setting(ctx, settingsKey, &v)
	}
	if err != nil {
		s.logf("assistant: settings: %v", err)
		return Settings{}, w, errAssistantSettingsUnread
	}
	return v, w, nil
}

func readRevisionProfile(ctx context.Context, rs conversationGroupRevisionStore) (Settings, int64, error) {
	var v Settings
	if st, ok := rs.(interface {
		SettingsWithAttentionDigestRevision(context.Context, string, any) (int64, *int, error)
	}); ok {
		rev, digest, err := st.SettingsWithAttentionDigestRevision(ctx, settingsKey, &v)
		v.attentionDigest = digest
		return v, rev, err
	}
	rev, _, err := rs.SettingWithRevision(ctx, settingsKey, &v)
	if attention, ok := rs.(attentionPreferenceStore); ok && err == nil {
		// The CAS always uses the profile and revision from the first read. The digest is a separate row.
		var ignore Settings
		v.attentionDigest, err = attention.SettingsWithAttentionDigest(ctx, settingsKey, &ignore)
	}
	return v, rev, err
}

func checkedProfileSave(saved bool, err error) error {
	if err == nil && !saved {
		return errProfileConflict
	}
	return err
}

func (w profileWrite) expected() map[string]int64 {
	return map[string]int64{settingsKey: w.revision}
}

func (w profileWrite) put(ctx context.Context, values map[string]any) error {
	if rs, ok := w.store.(conversationGroupRevisionStore); ok {
		_, saved, err := rs.CompareSettingsRevisions(ctx, w.expected(), values)
		return checkedProfileSave(saved, err)
	}
	if len(values) == 1 {
		for key, value := range values {
			return w.store.PutSetting(ctx, key, value)
		}
	}
	if batch, ok := w.store.(interface {
		PutSettings(context.Context, map[string]any) error
	}); ok {
		return batch.PutSettings(ctx, values)
	}
	return errors.New("profile changes need atomic settings storage")
}

func (w profileWrite) putWithDigest(ctx context.Context, values map[string]any, digest *int) error {
	if digest == nil {
		return w.put(ctx, values)
	}
	if _, ok := w.store.(conversationGroupRevisionStore); ok {
		if st, ok := w.store.(interface {
			CompareSettingsWithAttentionDigest(context.Context, map[string]int64, map[string]any, int) (bool, error)
		}); ok {
			return checkedProfileSave(st.CompareSettingsWithAttentionDigest(ctx, w.expected(), values, *digest))
		}
	} else if st, ok := w.store.(attentionPreferenceStore); ok {
		if len(values) == 0 {
			return st.PutAttentionDigest(ctx, *digest)
		}
		return st.PutSettingsWithAttentionDigest(ctx, values, *digest)
	}
	return errAttentionPrefsStore
}
