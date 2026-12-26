package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// lateModels is a computer that takes nearly all the time which a card waits for its models and the usage to name them.
type lateModels struct {
	*slowRepoHub
	lock  sync.Mutex
	first time.Time // when it was asked for them
}

const (
	cardExtra = 2 * time.Second // permconfirm's extraTime: for the models and the usage together
	leftOver  = 50 * time.Millisecond
)

func (h *lateModels) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Device == "low-disk" && call.Method == assistantwire.DeviceLaunchersModels {
		h.lock.Lock()
		if h.first.IsZero() {
			h.first = time.Now()
		}
		late := time.After(time.Until(h.first.Add(cardExtra - leftOver)))
		h.lock.Unlock()
		select {
		case <-late:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return h.slowRepoHub.DeviceCall(ctx, call)
}

// silentUsage has a computer that never says how much of an account is used: a read of the usage lasts as long as its caller lets it.
type silentUsage struct {
	*intTestDevices
	hub   *lateModels
	mu    sync.Mutex
	ended []time.Duration // of each read: how long after the first question for the models
	waits []time.Duration
	asked []string // directly, past the hub
}

func (d *silentUsage) wait(ctx context.Context) {
	began := time.Now()
	select {
	case <-ctx.Done():
	case <-time.After(8 * time.Second):
	}
	d.hub.lock.Lock()
	since := time.Since(d.hub.first)
	d.hub.lock.Unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ended, d.waits = append(d.ended, since), append(d.waits, time.Since(began))
}

func (d *silentUsage) UsageAccounts(ctx context.Context) []proto.UsageAccount {
	d.wait(ctx)
	return nil
}

func (d *silentUsage) CapacitySnapshot(ctx context.Context) proto.CapacitySnapshot {
	d.wait(ctx)
	return proto.CapacitySnapshot{}
}

// CallNode asks a computer directly. The one here does not answer.
func (d *silentUsage) CallNode(ctx context.Context, machine, method string, params json.RawMessage) (json.RawMessage, error) {
	if machine != "low-disk" {
		return d.intTestDevices.CallNode(ctx, machine, method, params)
	}
	d.mu.Lock()
	d.asked = append(d.asked, method)
	d.mu.Unlock()
	<-ctx.Done()
	return nil, ctx.Err()
}

// A task that names one of several accounts of Antigravity may start on the one with the most left. The computer does not
// say which accounts there are, nor how much is used. The card waits for that no longer than for its models, and says that
// it is not settled.
func TestACardGoesOnWithoutTheAccounts(t *testing.T) {
	t.Parallel()
	c := newSlowCard(t, "", folders{repos: true, link: "/data/real"}, 0, map[string]any{"launcher": "agy@two", "permission": proto.ModeDefault})
	c.hub.mu.Lock()
	c.hub.launchers["low-disk"] = []proto.Launcher{{Name: "agy@two", Agent: "agy", Source: "zshrc", PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault)}}
	c.hub.mu.Unlock()
	hub := &lateModels{slowRepoHub: c.hub}
	usage := &silentUsage{intTestDevices: newIntTestDevices(c.hub.intTestHub), hub: hub}
	c.serve(hub, usage, nil)
	began := time.Now()
	code, _, _ := c.post("preview", map[string]any{})
	if took := time.Since(began); code != 200 || took > cardExtra+time.Second || !strings.Contains(c.said, `"unsettled":true`) {
		t.Errorf("the card: %d after %s: %s", code, took, c.said)
	}
	usage.mu.Lock()
	defer usage.mu.Unlock()
	if len(usage.asked) == 0 {
		t.Error("nobody asked for the accounts")
	}
	t.Logf("asked %v, the usage was read for %v", usage.asked, usage.waits)
}

// A card waits two seconds for a computer's models and for the usage, together. When the models have taken all but 50 ms
// of them, the usage gets those 50 ms, and the card comes all the same.
func TestTheUsageGetsWhatTheModelsLeft(t *testing.T) {
	t.Parallel()
	c := newSlowCard(t, "", folders{repos: true, link: "/data/real"}, 0, map[string]any{"launcher": nil, "tier": "dev", "role": "worker"})
	hub := &lateModels{slowRepoHub: c.hub}
	usage := &silentUsage{intTestDevices: newIntTestDevices(c.hub.intTestHub), hub: hub}
	c.serve(hub, usage, map[string]any{
		models.ModelProfilesKey: models.ModelProfiles{Profiles: []models.ModelProfile{{ID: "work", Name: "Work", DefaultRole: "dev", Tiers: map[string]models.ModelTier{
			"dev": {Candidates: []models.TierCandidate{{Launcher: "codex", Model: "gpt-6"}, {Launcher: "claude", Model: "opus"}}},
		}}}},
		models.ModelProfileStateKey: models.ModelProfileState{Active: "work"},
	})
	began := time.Now()
	code, _, ready := c.post("preview", map[string]any{})
	if took := time.Since(began); code != 200 || ready != 1 || took > cardExtra+time.Second {
		t.Errorf("the card: %d, %d ready after %s: %s", code, ready, took, c.said)
	}
	usage.mu.Lock()
	defer usage.mu.Unlock()
	t.Logf("the usage was read for %v, until %v after the first question for the models", usage.waits, usage.ended)
	if len(usage.waits) == 0 || hub.first.IsZero() {
		t.Fatal("the card read no usage, or asked for no models")
	}
	for i, end := range usage.ended {
		if end > cardExtra+300*time.Millisecond {
			t.Errorf("read %d of the usage ended %s after the models were asked for, not within %s", i, end, cardExtra)
		}
	}
}
