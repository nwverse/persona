package assistant

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/startdefaults"
)

func parseStartDefaultsBody(raw []byte, allowNoExpiry bool, now time.Time) (StartDefaultsPolicy, bool, error) {
	var p StartDefaultsPolicy
	if err := startdefaults.StrictJSON(raw, &p); err != nil {
		return StartDefaultsPolicy{}, false, err
	}
	clearing := len(p.Rules) == 0
	if !clearing {
		if err := p.validate(allowNoExpiry, now); err != nil {
			return StartDefaultsPolicy{}, false, err
		}
	}
	return p, clearing, nil
}

// startDefaultsRoutes serves GET/PUT /api/v1/assistant/start-defaults and its read-only preview route.
func (s *Service) startDefaultsRoutes() {
	s.startDefaultsPreviewRoutes()
	s.handle("GET /api/v1/assistant/start-defaults", func(w http.ResponseWriter, r *http.Request) {
		startdefaults.ServeGet(w, r, func(ctx context.Context) any {
			if p := s.activeStartDefaults(ctx); p != nil {
				return p
			}
			return &StartDefaultsPolicy{Rules: []StartDefaultsRule{}}
		})
	})
	s.handle("PUT /api/v1/assistant/start-defaults", func(w http.ResponseWriter, r *http.Request) {
		startdefaults.ServePut(w, r, roleFull, roleExtension, ExtensionHeader, func(ctx context.Context, raw []byte, fromExtension bool, ext string, now time.Time) (any, int, error) {
			p, clearing, err := parseStartDefaultsBody(raw, !fromExtension, now)
			if err != nil {
				return nil, http.StatusBadRequest, err
			}
			if !clearing {
				p.By = "owner"
				if fromExtension {
					p.By = ext
				}
			}
			var saved StartDefaultsPolicy
			if _, err := s.updateSettings(ctx, func(v *Settings) error {
				if clearing {
					v.StartDefaults, saved = nil, StartDefaultsPolicy{Rules: []StartDefaultsRule{}}
				} else {
					v.StartDefaults, saved = &p, p
				}
				return nil
			}); err != nil {
				return nil, http.StatusInternalServerError, err
			}
			s.settingsChanged(ctx)
			return saved, http.StatusOK, nil
		})
	})
}
