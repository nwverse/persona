package models

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

// WithRequestDeviceMemo shares the first inventory read and memoizes settings for this request (#22794).
func WithRequestDeviceMemo(ctx context.Context) context.Context {
	return devicelist.WithInventoryMemo(WithSettingsMemo(ctx))
}

// WithoutRequestDeviceMemo clears request-scoped device and settings memos while keeping caller metadata.
func WithoutRequestDeviceMemo(ctx context.Context) context.Context {
	if !devicelist.HasInventoryMemo(ctx) {
		return ctx
	}
	return context.WithValue(devicelist.WithoutInventoryMemo(ctx), SettingsMemoKey{}, nil)
}

func (c *Component) fleetOn() bool { return c.host != nil && c.host.DeviceLayer() != nil }

func (c *Component) canonicalMachine(machine string) string {
	if c.host != nil {
		if devs := c.host.DeviceLayer(); devs != nil {
			return devs.Canonical(machine)
		}
	}
	return machine
}

func (c *Component) samePhysicalMachine(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if c.host != nil && c.host.DeviceLayer() != nil {
		if phys := c.host.PhysicalDeviceLayer(); phys != nil {
			return phys.Canonical(a) == phys.Canonical(b)
		}
		return c.host.DeviceLayer().Canonical(a) == c.host.DeviceLayer().Canonical(b)
	}
	return a == b
}

func (c *Component) machineByName(ctx context.Context, id string) (assistantwire.Device, bool) {
	return assistantwire.FindMachine(c.host.DeviceList(ctx), id)
}

func (c *Component) settleDelay(ctx context.Context) time.Duration {
	return time.Duration(c.host.Hello(ctx).DoneDelayMS) * time.Millisecond
}

const (
	defaultHistoryTimeout        = 5 * time.Second
	defaultTaskStartTimeout      = nodeproto.SessionStartSeconds * time.Second
	defaultAgentStartListTimeout = 15 * time.Second
)

func (c *Component) assistantID() string {
	if c.assistantIDFn != nil {
		return c.assistantIDFn()
	}
	return ""
}

func (c *Component) standalone() bool {
	if c.standaloneFn != nil {
		return c.standaloneFn()
	}
	return false
}

func (c *Component) storeInstalled() bool {
	if c.storeFn != nil {
		return c.storeFn.Load() != nil
	}
	return c.host != nil && c.host.Store() != nil
}

func (c *Component) historyTimeout() time.Duration {
	if c.timeoutsFn != nil {
		if d, _, _ := c.timeoutsFn(); d > 0 {
			return d
		}
	}
	return defaultHistoryTimeout
}

func (c *Component) taskStartTimeout() time.Duration {
	if c.timeoutsFn != nil {
		if _, d, _ := c.timeoutsFn(); d > 0 {
			return d
		}
	}
	return defaultTaskStartTimeout
}

func (c *Component) agentStartListTimeout() time.Duration {
	if c.timeoutsFn != nil {
		if _, _, d := c.timeoutsFn(); d > 0 {
			return d
		}
	}
	return defaultAgentStartListTimeout
}

func (c *Component) secretRefs() LauncherSecrets {
	if c.secretRefsFn != nil {
		return c.secretRefsFn()
	}
	return nil
}

func (c *Component) orcaChatStarts(ctx context.Context, machine string) bool {
	if c.orcaChatStartsFn != nil {
		return c.orcaChatStartsFn(ctx, machine)
	}
	return false
}

func (c *Component) savedLauncher(ctx context.Context) (string, bool) {
	if c.savedLauncherFn != nil {
		return c.savedLauncherFn(ctx)
	}
	return "", true
}

func (c *Component) assistantDefaultLauncher(ctx context.Context) string {
	if c.defaultLauncherFn != nil {
		return c.defaultLauncherFn(ctx)
	}
	return c.host.Settings(ctx).launcher
}

// GatewayPool resolves launcher's explicit gateway quota pool: an admission group's own valid pool wins over the
// launcher's channel pool; disabled admission returns false.
func (c *Component) GatewayPool(ctx context.Context, launcher string) (GatewayQuotaPool, bool) {
	if c.host == nil {
		return GatewayQuotaPool{}, false
	}
	groups, on := c.host.AdmissionLauncherGroups(ctx)
	if !on {
		return GatewayQuotaPool{}, false
	}
	if group, ok := LauncherGroupOf(groups, launcher); ok && group.QuotaPool != nil && group.QuotaPool.Valid() {
		return *group.QuotaPool, true // an admission group's own pool wins over its channel's
	}
	return c.ChannelQuotaOf(ctx, launcher)
}

func placementRecorderOf(ctx context.Context) PlacementRecorder {
	if ctx == nil {
		return nil
	}
	r, _ := ctx.Value(placementRecorderKey{}).(PlacementRecorder)
	return r
}

func (c *Component) placementCandidate(ctx context.Context, machine string, rank *int) {
	if r := placementRecorderOf(ctx); r != nil {
		r.PlacementCandidate(machine, rank)
	}
}

func (c *Component) placementHit(ctx context.Context, machine, key string, args i18n.Args) {
	if r := placementRecorderOf(ctx); r != nil {
		r.PlacementHit(machine, key, args)
	}
}

func (c *Component) placementReason(ctx context.Context, key string) {
	if r := placementRecorderOf(ctx); r != nil {
		r.PlacementReason(key)
	}
}

func (c *Component) savedEffectiveLauncher(ctx context.Context) (string, bool) {
	launcher, ok := c.savedLauncher(ctx)
	if !ok {
		return "", false
	}
	_, eff := settings.Placement("", launcher, c.host.Hello(ctx).Assistant)
	return eff, true
}

// LauncherNow is the launcher new conversations start with: Model configuration › Main chat's, else the assistant's own.
func (c *Component) LauncherNow(ctx context.Context) string {
	if rec, err := c.ModelRecord(ctx, "assistant"); err == nil && rec.Binding.Provider != "" {
		return strings.TrimPrefix(rec.Binding.Provider, "launcher.")
	}
	return c.host.Settings(ctx).launcher
}
