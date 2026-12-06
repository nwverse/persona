package models

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type externalInventoryMemoKey struct{}

type externalInventoryHost struct {
	Host
	device assistantwire.Device
	cache  *devicelist.Cache[assistantwire.Device]
	reads  int
	calls  []bool
}

func newExternalInventoryHost() *externalInventoryHost {
	return &externalInventoryHost{
		device: assistantwire.Device{ID: "server", Online: true, ExternalInventory: true},
		cache:  devicelist.New[assistantwire.Device](time.Now),
	}
}

func (h *externalInventoryHost) WithRequestDeviceMemo(ctx context.Context) context.Context {
	return context.WithValue(ctx, externalInventoryMemoKey{}, new(devicelist.Memo[assistantwire.Device]))
}

func (h *externalInventoryHost) InRequestDeviceMemo(ctx context.Context) bool {
	return ctx.Value(externalInventoryMemoKey{}) != nil
}

func (h *externalInventoryHost) Store() platform.Store { return nil }

func (h *externalInventoryHost) Device(ctx context.Context, id string) (assistantwire.Device, bool) {
	fetch := func(context.Context) (assistantwire.Device, error) {
		h.reads++
		return h.device, nil
	}
	var d assistantwire.Device
	if memo, ok := ctx.Value(externalInventoryMemoKey{}).(*devicelist.Memo[assistantwire.Device]); ok {
		d, _ = memo.Read(ctx, h.cache, fetch)
	} else {
		d, _ = h.cache.Read(ctx, fetch)
	}
	return d, d.ID == id
}

func (h *externalInventoryHost) Devices(ctx context.Context) []assistantwire.Device {
	d, _ := h.Device(ctx, "server")
	return []assistantwire.Device{d}
}

func (h *externalInventoryHost) Call(_ context.Context, _ string, method string, params, out any) error {
	p, ok := params.(map[string]any)
	if !ok || method != assistantwire.DeviceLaunchersList || p["source"] != proto.ExternalLauncherSource {
		return errors.New("expected external launchers.list")
	}
	refresh := p["refresh"] == true
	h.calls = append(h.calls, refresh)
	list := out.(*LauncherListing)
	list.Source = proto.ExternalLauncherSource
	if refresh {
		e := &proto.ExternalLauncher{AdapterID: "adapter", ExternalTarget: proto.ExternalTarget{
			ID: "target", Revision: "r1", CredentialState: "configured", Engine: "claude-code",
			Capabilities: proto.ExternalCapabilities{Contexts: []string{"main-chat"}, Platforms: []string{"posix"}, Runtimes: []string{"cli"}},
		}}
		list.Launchers = []proto.Launcher{{Name: proto.ExternalLauncherName(e.AdapterID, e.ID), Source: proto.ExternalLauncherSource, External: e}}
	}
	return nil
}

func TestExternalDirectorySyncReadsInventoryOnce(t *testing.T) {
	h := newExternalInventoryHost()
	c := New(h)
	ctx := devicelist.WithCachedDevices(t.Context())
	first := h.WithRequestDeviceMemo(ctx)
	d, _ := h.Device(first, "server")
	if err := c.SyncExternalDirectory(first, d, true); err != nil || h.reads != 1 || !slices.Equal(h.calls, []bool{true}) {
		t.Fatalf("cold directory sync: %v after %d inventory reads, external calls %v", err, h.reads, h.calls)
	}

	warm := h.WithRequestDeviceMemo(ctx)
	d, _ = h.Device(warm, "server")
	h.device.ExternalInventory = false
	var failure *rpc.Error
	if err := c.SyncExternalDirectory(warm, d, false); !errors.As(err, &failure) || failure.Code != "adapter_disabled" ||
		h.reads != 2 || len(h.calls) != 1 {
		t.Fatalf("disabled adapter sync: %v after %d inventory reads, external calls %v", err, h.reads, h.calls)
	}
	saved := c.models.Zshrc["server"]
	if len(saved) != 1 || saved[0].External == nil || !saved[0].External.Stale || saved[0].External.UnavailableCode != "adapter_disabled" {
		t.Fatalf("saved directory = %+v; want the last known target marked adapter_disabled", saved)
	}
}

func TestExternalTargetColdRetryReusesLiveInventory(t *testing.T) {
	h := newExternalInventoryHost()
	c := New(h)
	ctx := devicelist.WithCachedDevices(t.Context())
	// Simulate an enabled adapter that has become reachable since the display cache was filled.
	h.device.Online = false
	_, _ = h.Device(ctx, "server")
	h.device.Online = true
	ctx = h.WithRequestDeviceMemo(ctx)
	_, _ = h.Device(ctx, "server")
	name := proto.ExternalLauncherName("adapter", "target")
	if agent, err := c.externalLauncherAgent(ctx, "server", name); err != nil || agent != "claude" {
		t.Fatalf("external launcher agent = %q, %v", agent, err)
	}
	if h.reads != 2 || !slices.Equal(h.calls, []bool{false, true}) {
		t.Fatalf("target lookup made %d inventory reads and external calls %v; want one recheck and one retry", h.reads, h.calls)
	}
	if _, err := c.ExternalTarget(ctx, "server", name); err != nil || h.reads != 2 {
		t.Fatalf("second target lookup: %v after %d inventory reads; want the same live inventory", err, h.reads)
	}
}
