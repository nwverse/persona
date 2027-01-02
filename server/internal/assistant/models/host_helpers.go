package models

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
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

// logicalConversationReader is the narrow store capability for single-conversation logical lookups.
type logicalConversationReader interface {
	LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error)
}

func (c *Component) indexedRootMachine(index map[[2]string]*db.LogicalConversation, machine, sid string) string {
	phys := c.host.PhysicalDeviceLayer()
	conv, _ := conversationhistory.IndexLookup(index, func(id string) []string {
		return conversationhistory.PhysicalAliases(phys, id)
	})(machine, sid)
	return conversationhistory.RootMachine(phys, conv, machine, sid)
}

// rootMachine returns the registered id conversation sid is stored under when machine names the same computer by
// another id, or machine itself when there is no unambiguous logical root or the index cannot be read.
func (c *Component) rootMachine(sid, machine string) string {
	if _, ok := c.host.Store().(logicalConversationReader); !ok {
		return machine
	}
	_, index, err := c.host.LogicalIndex(false)
	if err != nil {
		return machine
	}
	return c.indexedRootMachine(index, machine, sid)
}

// sameConversationMachine reports whether a and b name conversation sid's computer: one id, or two ids of the
// computer its logical root is registered on. While the index cannot be read, only equal ids match.
func (c *Component) sameConversationMachine(sid, a, b string) bool {
	if a == b || a == "" || b == "" {
		return a == b
	}
	if _, ok := c.host.Store().(logicalConversationReader); !ok {
		return false
	}
	_, index, err := c.host.LogicalIndex(false)
	return err == nil && c.indexedRootMachine(index, a, sid) == c.indexedRootMachine(index, b, sid)
}

// logicalExecutionMachine is the active segment's machine for a logical conversation, or its root machine when none.
func (c *Component) logicalExecutionMachine(ctx context.Context, machine, session string) string {
	st, ok := c.host.Store().(logicalConversationReader)
	if !ok {
		return machine
	}
	root := c.rootMachine(session, machine)
	conv, err := st.LogicalConversation(ctx, root, session)
	if err == nil && conv != nil {
		if a, active := conv.Active(); active {
			return a.MachineID
		}
	}
	return root
}

// logicalPickConversation returns a conversation whose model pick follows a non-root segment.
func (c *Component) logicalPickConversation(ctx context.Context, machine, session string) (*db.LogicalConversation, error) {
	st, ok := c.host.Store().(logicalConversationReader)
	if !ok {
		return nil, nil
	}
	conv, err := st.LogicalConversation(ctx, c.rootMachine(session, machine), session)
	if err != nil || conv == nil {
		return nil, err
	}
	a, active := conv.Active()
	if !active || conv.Deleted || a.Ordinal == 1 {
		return nil, nil
	}
	return conv, nil
}

// logicalLiveTarget returns the online physical target and its canonical id when a disconnected logical root has an
// active segment running on another online computer.
func (c *Component) logicalLiveTarget(machine string) (target, canonical string, ok bool) {
	phys := c.host.PhysicalDeviceLayer()
	if phys == nil {
		return "", "", false
	}
	if source, found := phys.Summary(machine); found && source.Online {
		return "", "", false
	}
	rows, _, err := c.host.LogicalIndex(false)
	if err != nil {
		return "", "", false
	}
	for i := range rows {
		conv := &rows[i]
		if conv.MachineID != machine {
			continue
		}
		if active, hasActive := conv.Active(); hasActive && active.MachineID != machine {
			if sum, found := phys.Summary(active.MachineID); found && sum.Online {
				return active.MachineID, phys.Canonical(active.MachineID), true
			}
		}
	}
	return "", "", false
}

// nodeSessionsWhere copies out those cached sessions on machine that keep accepts; nil without a device layer.
func (c *Component) nodeSessionsWhere(machine string, keep func(*proto.Session) bool) []proto.Session {
	if c.host == nil {
		return nil
	}
	devs := c.host.DeviceLayer()
	if devs == nil {
		return nil
	}
	kept, _ := devs.SessionsWhere(machine, keep)
	return kept
}
