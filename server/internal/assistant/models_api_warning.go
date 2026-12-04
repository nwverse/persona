package assistant

import (
	"context"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/modelbulk"
	"github.com/nwverse/persona/server/internal/i18n"
)

func claudeAPIWarning(l i18n.Lang, base, model string) string {
	return modelbulk.ClaudeAPIWarning(l, base, model)
}

func (s *Service) bindingAPIWarning(ctx context.Context, kind string, b ModelBinding) string {
	if kind != "api" {
		return ""
	}
	if strings.HasPrefix(b.Provider, "legacy.") {
		c := s.legacyModelConfig(ctx, b.Provider)
		model := b.Model
		if model == "" {
			model = c.Model
		}
		return claudeAPIWarning(s.requestCtxLang(ctx), c.BaseURL, model)
	}
	if name, ok := strings.CutPrefix(b.Provider, "launcher."); ok {
		for _, p := range s.storedLaunchers(ctx) {
			if p.Name != name || p.BaseURL == "" || (p.Kind != "api" && !messagesAPI(p.API)) {
				continue
			}
			model := b.Model
			if model == "" {
				model = p.Model
			}
			if resolved, err := resolveAPITierAlias(p, model); err == nil {
				model = resolved
			}
			return claudeAPIWarning(s.requestCtxLang(ctx), p.LaunchBaseURL(), model)
		}
	}
	return ""
}

func (s *Service) apiRiskRoute() http.HandlerFunc {
	return modelbulk.APIRiskHandler(
		func(w http.ResponseWriter, r *http.Request, dst any) error { return decodeBody(w, r, dst, 1<<20) },
		writeBodyErr,
		func(ctx context.Context, purpose, provider, bindModel, name, base, model, preset string) string {
			if purpose != "" {
				if p, err := s.modelPurposeDef(ctx, purpose); err == nil {
					return s.bindingAPIWarning(ctx, p.Kind, ModelBinding{Provider: provider, Model: bindModel})
				}
				return ""
			}
			if preset != "" {
				if p, ok := s.presetByID(ctx, preset); ok {
					if base == "" {
						base = p.BaseURL
					}
					if model == "" {
						model = presetModel(p)
					}
				}
			}
			if name != "" {
				for _, p := range s.storedLaunchers(ctx) {
					if p.Name == name {
						if base == "" {
							base = p.LaunchBaseURL()
						}
						if model == "" {
							model = p.Model
						}
						break
					}
				}
			}
			return claudeAPIWarning(s.requestCtxLang(ctx), base, model)
		},
	)
}
