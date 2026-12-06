package assistant

import (
	"context"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistant/models"
)

type devicesListReply struct {
	Devices     []Device    `json:"devices"`
	PhoneOnline bool        `json:"phone_online"`
	Apps        []ClientApp `json:"apps"`
}

func withCachedDevices(ctx context.Context) context.Context {
	return devicelist.WithCachedDevices(ctx)
}

type requestDeviceMemoKey struct{}

type requestDeviceMemo struct {
	once  sync.Once
	reply devicesListReply
}

// withRequestDeviceMemo shares the first inventory read and memoizes settings for this request (#22794).
func withRequestDeviceMemo(ctx context.Context) context.Context {
	return context.WithValue(models.WithSettingsMemo(ctx), requestDeviceMemoKey{}, &requestDeviceMemo{})
}

// withRequestDevices is ctx with a request's device memo that already holds devs: what reads the inventory under it
// asks the hub for no list.
func withRequestDevices(ctx context.Context, devs ...Device) context.Context {
	memo := &requestDeviceMemo{reply: devicesListReply{Devices: devs}}
	memo.once.Do(func() {})
	return context.WithValue(ctx, requestDeviceMemoKey{}, memo)
}

// withTaskViewMemo lets a task view share its reads across rows: the hub's inventory, the settings and the
// launchers' (#22219).
func withTaskViewMemo(ctx context.Context) context.Context {
	return models.WithLauncherViewMemo(withRequestDeviceMemo(withCachedDevices(ctx)))
}

// withoutRequestDeviceMemo keeps caller metadata for a launcher refresh but hides its read-only snapshots.
// context.WithoutCancel alone preserves context values.
func withoutRequestDeviceMemo(ctx context.Context) context.Context {
	if _, ok := ctx.Value(requestDeviceMemoKey{}).(*requestDeviceMemo); !ok {
		return ctx
	}
	ctx = context.WithValue(ctx, requestDeviceMemoKey{}, nil)
	return context.WithValue(ctx, models.SettingsMemoKey{}, nil)
}

func (s *Service) invalidateDevicesList() { s.devicesList.Invalidate() }

func (s *Service) fetchDevicesList(ctx context.Context) (devicesListReply, error) {
	var reply devicesListReply
	err := s.call(ctx, DeviceAll, DeviceDevicesList, map[string]any{}, &reply)
	return reply, err
}

func (s *Service) deviceInventory(ctx context.Context) devicesListReply {
	read := func() devicesListReply {
		reply, err := s.devicesList.Read(ctx, s.fetchDevicesList)
		if err != nil {
			s.logf("assistant: devices: %v", err)
		}
		return reply
	}
	if memo, _ := ctx.Value(requestDeviceMemoKey{}).(*requestDeviceMemo); memo != nil {
		memo.once.Do(func() { memo.reply = read() })
		return memo.reply
	}
	return read()
}

// devicesAndPhone is the hub's machine inventory, phone connection, and app versions.
func (s *Service) devicesAndPhone(ctx context.Context) ([]Device, bool, []ClientApp) {
	reply := s.deviceInventory(ctx)
	return slices.Clone(reply.Devices), reply.PhoneOnline, slices.Clone(reply.Apps)
}
