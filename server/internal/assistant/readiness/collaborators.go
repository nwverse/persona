package readiness

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const defaultHistoryTimeout = 5 * time.Second

var errModelsUnavailable = errors.New("assistant readiness: models unavailable")

// NodeAnnouncer reports the capabilities announced by a computer's physical node.
type NodeAnnouncer interface {
	NodeAnnounced(id, capability string) bool
}

type collaborators struct {
	modelsOf         func() *models.Component
	historyTimeoutOf func() time.Duration
	nodesOf          func() NodeAnnouncer
}

// Option configures independent construction-time collaborators on a Component.
type Option func(*Component)

// WithCollaborators wires independent Core collaborators and dynamic timeout readers directly onto Component without
// routing them through Host. Any omitted or nil-returning collaborator fails closed:
//   - modelsOf: the models component for launcher health, configuration, scope, and main launcher resolution (nil fails
//     closed: mainLauncherNow returns "", requestCtxLang falls back to i18n.From(ctx).Or(host.Lang(ctx)), launcher
//     queries report unknown/unavailable, probe target refuses with errModelsUnavailable, and cache/health writes are
//     no-ops).
//   - historyTimeoutOf: dynamic deadline reader for detached store writes (nil or non-positive falls back to
//     defaultHistoryTimeout).
//   - nodesOf: physical-device capability announcer (nil or nil-returning fails closed with false).
func WithCollaborators(
	modelsOf func() *models.Component,
	historyTimeoutOf func() time.Duration,
	nodesOf func() NodeAnnouncer,
) Option {
	return func(c *Component) {
		c.deps = collaborators{
			modelsOf:         modelsOf,
			historyTimeoutOf: historyTimeoutOf,
			nodesOf:          nodesOf,
		}
	}
}

func (c *Component) modelsComp() *models.Component {
	if c == nil || c.deps.modelsOf == nil {
		return nil
	}
	return c.deps.modelsOf()
}

func (c *Component) historyTimeout() time.Duration {
	if c != nil && c.deps.historyTimeoutOf != nil {
		if d := c.deps.historyTimeoutOf(); d > 0 {
			return d
		}
	}
	return defaultHistoryTimeout
}

func (c *Component) nodeAnnounced(machine, capability string) bool {
	if c == nil || c.deps.nodesOf == nil {
		return false
	}
	nodes := c.deps.nodesOf()
	return nodes != nil && nodes.NodeAnnounced(machine, capability)
}

func (c *Component) requestCtxLang(ctx context.Context) i18n.Lang {
	if m := c.modelsComp(); m != nil {
		return m.RequestCtxLang(ctx)
	}
	if c != nil && c.host != nil {
		return i18n.From(ctx).Or(c.host.Lang(ctx))
	}
	return i18n.From(ctx).Or(i18n.En)
}

// mainLauncherNow resolves the main-only model binding's launcher without changing new-chat defaults.
// An unreadable binding or unwired models collaborator fails closed with "".
func (c *Component) mainLauncherNow(ctx context.Context) string {
	m := c.modelsComp()
	if m == nil {
		return ""
	}
	binding, err := m.ResolveModel(ctx, models.PurposeMain)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(binding.Provider, "launcher.")
}

func (c *Component) invalidateLauncherListCache(machine string) {
	if m := c.modelsComp(); m != nil {
		m.InvalidateLauncherListCache(machine)
	}
}

func (c *Component) launcherScopeErr(ctx context.Context, machine, launcher string) error {
	m := c.modelsComp()
	if m == nil {
		return nil
	}
	return m.LauncherScopeErr(ctx, machine, launcher)
}

func (c *Component) launcherHealth(ctx context.Context, machine, launcher string) (models.LauncherHealth, bool) {
	m := c.modelsComp()
	if m == nil {
		return models.LauncherHealth{}, false
	}
	return m.LauncherHealth(ctx, machine, launcher)
}

func (c *Component) launcherUnusable(ctx context.Context, machine, launcher string) (models.LauncherHealth, bool) {
	m := c.modelsComp()
	if m == nil {
		return models.LauncherHealth{}, false
	}
	return m.LauncherUnusable(ctx, machine, launcher)
}

func (c *Component) modelQuotaUnavailable(ctx context.Context, machine, launcher, model string) (models.LauncherHealth, bool) {
	m := c.modelsComp()
	if m == nil {
		return models.LauncherHealth{}, false
	}
	return m.ModelQuotaUnavailable(ctx, machine, launcher, model)
}

func (c *Component) agyDefaultModelExhausted(ctx context.Context, machine, launcher, agent string) bool {
	m := c.modelsComp()
	if m == nil {
		return false
	}
	return m.AgyDefaultModelExhausted(ctx, machine, launcher, agent)
}

func (c *Component) modelPickOf(ctx context.Context, machine, conversation string) (models.ModelPick, bool) {
	m := c.modelsComp()
	if m == nil {
		return models.ModelPick{}, false
	}
	return m.ModelPickOf(ctx, machine, conversation)
}

func (c *Component) resolveModel(ctx context.Context, purpose string) (assistantwire.ModelBinding, error) {
	m := c.modelsComp()
	if m == nil {
		return assistantwire.ModelBinding{}, errModelsUnavailable
	}
	return m.ResolveModel(ctx, purpose)
}

func (c *Component) recordTestPassed(ctx context.Context, machine, launcher string, res proto.LauncherCheck, observed models.LauncherHealth) {
	if m := c.modelsComp(); m != nil {
		m.RecordTestPassed(ctx, machine, launcher, res, observed)
	}
}

func (c *Component) recordHealth(ctx context.Context, machine, launcher string, res models.HealthResult) {
	if m := c.modelsComp(); m != nil {
		m.RecordHealth(ctx, machine, launcher, res)
	}
}
