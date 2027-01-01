package models

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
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

func (c *Component) savedEffectiveLauncher(ctx context.Context) (string, bool) {
	launcher, ok := c.host.SavedLauncher(ctx)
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
