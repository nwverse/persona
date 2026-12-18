package assistant

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/devices"
)

type devicesListReply struct {
	Devices     []Device    `json:"devices"`
	PhoneOnline bool        `json:"phone_online"`
	Apps        []ClientApp `json:"apps"`
}

func withCachedDevices(ctx context.Context) context.Context { return devicelist.WithCachedDevices(ctx) }

type requestDeviceMemoKey struct{}

func requestDevicesMemo(ctx context.Context) *devicelist.Memo[devicesListReply] {
	memo, _ := ctx.Value(requestDeviceMemoKey{}).(*devicelist.Memo[devicesListReply])
	return memo
}

func withRequestDeviceMemo(ctx context.Context) context.Context {
	return context.WithValue(models.WithSettingsMemo(ctx), requestDeviceMemoKey{}, new(devicelist.Memo[devicesListReply]))
}

func withRequestDevices(ctx context.Context, devs ...Device) context.Context {
	return context.WithValue(ctx, requestDeviceMemoKey{}, devicelist.SeededMemo(devicesListReply{Devices: devs}))
}

func withTaskViewMemo(ctx context.Context) context.Context {
	return models.WithLauncherViewMemo(withRequestDeviceMemo(withCachedDevices(ctx)))
}

func withoutRequestDeviceMemo(ctx context.Context) context.Context {
	if requestDevicesMemo(ctx) == nil {
		return ctx
	}
	return context.WithValue(context.WithValue(ctx, requestDeviceMemoKey{}, nil), models.SettingsMemoKey{}, nil)
}

func (s *Service) invalidateDevicesList() {
	s.devicesList.Invalidate()
	s.todoListResponses.sessions.Invalidate("")
}

func (s *Service) fetchDevicesList(ctx context.Context) (devicesListReply, error) {
	var reply devicesListReply
	err := s.call(ctx, DeviceAll, DeviceDevicesList, map[string]any{}, &reply)
	if err != nil {
		s.logf("assistant: devices: %v", err)
	}
	return reply, err
}

func (s *Service) deviceInventoryWithErr(ctx context.Context) (devicesListReply, error) {
	if memo := requestDevicesMemo(ctx); memo != nil {
		return memo.Read(ctx, s.devicesList, s.fetchDevicesList)
	}
	return s.devicesList.Read(ctx, s.fetchDevicesList)
}

func (s *Service) deviceInventory(ctx context.Context) devicesListReply {
	reply, _ := s.deviceInventoryWithErr(ctx)
	return reply
}

func (s *Service) resolveDeviceForTarget(ctx context.Context, id string) (Device, bool, error) {
	var local func(string) (devices.Summary, bool)
	if s.devs != nil {
		local = s.devs.Summary
	}
	return devicelist.Lookup(ctx, id, local, func(ctx context.Context) ([]Device, error) {
		reply, err := s.deviceInventoryWithErr(ctx)
		return reply.Devices, err
	})
}

func (s *Service) devicesAndPhone(ctx context.Context) ([]Device, bool, []ClientApp) {
	reply := s.deviceInventory(ctx)
	return slices.Clone(reply.Devices), reply.PhoneOnline, slices.Clone(reply.Apps)
}
