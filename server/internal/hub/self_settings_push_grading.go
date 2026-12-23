package hub

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/i18n"
)

const pushGradingSelfSettingKey = httpauth.PushGradingKey

func (h *Hub) appendScalarSelfSettings(out []selfSetting, withStore, withPush bool) []selfSetting {
	var pushOn func() bool
	var setPush func(context.Context, bool) error
	if withPush {
		pushOn, setPush = h.push.pushGradingOn, h.setPushGrading
	}
	var rd func(context.Context) (i18n.Lang, bool, error)
	var wr func(context.Context, i18n.Lang) (bool, error)
	var rm func(context.Context) (bool, error)
	var sm func(context.Context, bool) error
	if withStore {
		rd = func(ctx context.Context) (i18n.Lang, bool, error) {
			st, err := h.accountLanguage(ctx)
			return st.Locale, st.Configured, err
		}
		wr = func(ctx context.Context, l i18n.Lang) (bool, error) {
			_, c, err := h.setAccountLanguage(ctx, l)
			return c, err
		}
		rm, sm = h.manualRead, h.saveManualRead
	}
	httpauth.HubSelfSettingSpecs(h.userLang, pushOn, setPush, rd, wr, h.assistantUpdated, rm, sm,
		func(k, t, a, v string, g func(context.Context) (string, error), fn func(context.Context, json.RawMessage) (string, func(context.Context) (string, error), error)) {
			out = append(out, selfSetting{key: k, title: t, about: a, value: v, get: g, set: func(ctx context.Context, raw json.RawMessage) (*selfChange, error) {
				summary, apply, err := fn(ctx, raw)
				if err != nil {
					return nil, err
				}
				sc := &selfChange{summary: summary}
				if apply != nil {
					sc.apply = func(ctx context.Context, _ map[string]string) (string, error) { return apply(ctx) }
				}
				return sc, nil
			}})
		})
	return out
}
