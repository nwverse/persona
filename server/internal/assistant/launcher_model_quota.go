package assistant

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// AGY subscriptions have model-specific tiers. A failure is not evidence that every model is exhausted.
func (r LauncherHealth) agyQuota() bool {
	return r.Kind == errKindUsageLimit && (r.Agent == "agy" || r.Launcher == "agy")
}

func sessionLimitModels(sess proto.Session, text string) []string {
	if (sess.Agent == "agy" || sess.Launcher == "agy") && sess.Model != "" {
		return []string{"model:" + strings.ToLower(sess.Model)}
	}
	return limitFamilies(text)
}

// agyModelQuota returns only the exact model's live evidence. Unknown models never exclude the whole launcher.
func (r LauncherHealth) agyModelQuota(model string) (*time.Time, bool) {
	if !r.agyQuota() || !r.unusable() || model == "" {
		return nil, false
	}
	key := "model:" + strings.ToLower(model)
	for _, name := range r.limitModels() {
		if name != key {
			continue
		}
		if reset, ok := r.limitResets()[name]; ok {
			if !reset.After(time.Now()) {
				return nil, false
			}
			return &reset, true
		}
		return nil, true
	}
	return nil, false
}

func (s *Service) modelQuotaUnavailable(ctx context.Context, machine, launcher, model string) (LauncherHealth, bool) {
	h, _ := s.launcherHealth(ctx, machine, launcher)
	_, blocked := h.agyModelQuota(model)
	return h, blocked
}

func (s *Service) launcherModelQuotaView(ctx context.Context, machine, launcher string, models proto.LauncherModels) map[string]*time.Time {
	h, _ := s.launcherHealth(ctx, machine, launcher)
	var limits map[string]*time.Time
	for _, model := range models.Models {
		ids := append([]string{model.ID, model.Resolved}, model.Aliases...)
		for _, id := range ids {
			if reset, blocked := h.agyModelQuota(id); blocked {
				if limits == nil {
					limits = map[string]*time.Time{}
				}
				limits[model.ID] = reset
				break
			}
		}
	}
	return limits
}
