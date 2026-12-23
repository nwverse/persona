package hub

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/server/internal/hub/selfsettingshelpers"
	"github.com/nwverse/persona/server/internal/i18n"
)

const pushGradingSelfSettingKey = selfsettingshelpers.PushGradingKey

func (h *Hub) makeSelfSetting(key, title, about, value string, get func(context.Context) (string, error), fn func(context.Context, json.RawMessage) (string, func(context.Context) (string, error), error)) selfSetting {
	return selfSetting{key: key, title: title, about: about, value: value, get: get, set: func(ctx context.Context, raw json.RawMessage) (*selfChange, error) {
		summary, apply, err := fn(ctx, raw)
		if err != nil {
			return nil, err
		}
		sc := &selfChange{summary: summary}
		if apply != nil {
			sc.apply = func(ctx context.Context, _ map[string]string) (string, error) { return apply(ctx) }
		}
		return sc, nil
	}}
}

func (h *Hub) pushGradingSelfSetting() selfSetting {
	t, a, v := selfsettingshelpers.PushGradingMeta(h.userLang())
	return h.makeSelfSetting(pushGradingSelfSettingKey, t, a, v, func(context.Context) (string, error) { return fmt.Sprint(h.push.pushGradingOn()), nil }, selfsettingshelpers.PushGradingSet(h.userLang, h.push.pushGradingOn, h.setPushGrading))
}

func (h *Hub) accountLanguageSelfSetting() selfSetting {
	t, a, v := selfsettingshelpers.AccountLanguageMeta(h.userLang())
	rd := func(ctx context.Context) (i18n.Lang, error) { st, err := h.accountLanguage(ctx); return st.Locale, err }
	wr := func(ctx context.Context, l i18n.Lang) (bool, error) {
		_, c, err := h.setAccountLanguage(ctx, l)
		return c, err
	}
	return h.makeSelfSetting("account.language", t, a, v, selfsettingshelpers.AccountLanguageGet(rd), selfsettingshelpers.AccountLanguageSet(h.userLang, rd, wr, h.assistantUpdated))
}

func (h *Hub) manualReadSelfSetting() selfSetting {
	t, a, v := selfsettingshelpers.ManualReadMeta(h.userLang())
	return h.makeSelfSetting("sessions.manual_read", t, a, v, selfsettingshelpers.ManualReadGet(h.manualRead), selfsettingshelpers.ManualReadSet(h.userLang, h.manualRead, h.saveManualRead))
}
