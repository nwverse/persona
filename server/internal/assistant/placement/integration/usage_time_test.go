package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/models/headroom"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// lateModels is a computer that takes nearly all the time which a card waits for its models and the usage to name them.
type lateModels struct {
	*slowRepoHub
	lock  sync.Mutex
	first time.Time // when it was asked for them
	began []string  // the launchers of the sessions that it started, each with its permission mode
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
	if call.Method == assistant.DeviceSessionStart || call.Method == "session.create" {
		var in struct {
			Launcher string `json:"launcher"`
			Mode     string `json:"permission_mode"`
		}
		_ = json.Unmarshal(call.Params, &in)
		h.lock.Lock()
		h.began = append(h.began, in.Launcher+" "+in.Mode)
		h.lock.Unlock()
	}
	return h.slowRepoHub.DeviceCall(ctx, call)
}

func (h *lateModels) started() []string {
	h.lock.Lock()
	defer h.lock.Unlock()
	return slices.Clone(h.began)
}

// silentUsage has a computer that never says how much of an account is used, or only after a while: until then a read of
// the usage lasts as long as its caller lets it.
type silentUsage struct {
	*intTestDevices
	accounts []proto.UsageAccount
	after    time.Duration // since the first question; 0: never
	hub      *lateModels
	mu       sync.Mutex
	ended    []time.Duration // of each read: how long after the first question for the models
	waits    []time.Duration
	asked    []string // directly, past the hub
}

func (d *silentUsage) wait(ctx context.Context) (said []proto.UsageAccount) {
	began := time.Now()
	answer := time.After(20 * time.Second)
	if d.after > 0 {
		d.hub.lock.Lock()
		if d.hub.first.IsZero() {
			d.hub.first = began
		}
		answer = time.After(time.Until(d.hub.first.Add(d.after)))
		d.hub.lock.Unlock()
	}
	select {
	case <-ctx.Done():
	case <-answer:
		said = d.accounts
	}
	d.hub.lock.Lock()
	since := time.Since(d.hub.first)
	d.hub.lock.Unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ended, d.waits = append(d.ended, since), append(d.waits, time.Since(began))
	return said
}

func (d *silentUsage) UsageAccounts(ctx context.Context) []proto.UsageAccount {
	return d.wait(ctx)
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

// used is the account that l starts with on its computer, and how much of it is used for the next two days.
func used(l proto.Launcher, percent float64) proto.UsageAccount {
	now, reset := time.Now(), time.Now().Add(48*time.Hour)
	return proto.UsageAccount{Provider: l.Agent, Name: l.Name, Local: true, Origin: "low-disk/source/" + headroom.LocalQuotaSource(l.Agent, l), SampledAt: now,
		Windows: []proto.UsageWindow{{Label: "7d", WindowMinutes: 10080, UsedPercent: percent, ResetsAt: &reset}}}
}

// What a card goes on without, a start does not. The card shows Codex, because it does not know yet that its account has
// nothing left. When that comes while Start checks once more, Start is refused and the card shows Claude. When it comes
// later, the task waits for it before anything starts. It never starts with the account that is used up, and not with
// another launcher than the one that was confirmed either: nothing starts, and the task says why.
func TestAStartKnowsTheUsage(t *testing.T) {
	both := []models.TierCandidate{{Launcher: "codex", Model: "gpt-6"}, {Launcher: "claude", Model: "opus"}}
	for name, tc := range map[string]struct {
		after      time.Duration
		candidates []models.TierCandidate
		refused    bool
		want       []string
		says       string // the task, when nothing starts
	}{
		"it comes while Start checks": {4 * time.Second, both, true, []string{"claude bypassPermissions"}, ""},
		"it comes later":              {12 * time.Second, both, false, nil, "Review the task before confirming again"},
		"and nothing else is there":   {12 * time.Second, both[:1], false, nil, "No configured account is available"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newSlowCard(t, "", folders{repos: true, link: "/data/real"}, 0, map[string]any{"launcher": nil, "tier": "dev", "role": "worker"})
			modes := proto.PermissionModeSetOf(proto.ModeDefault, proto.ModeBypass)
			c.hub.mu.Lock()
			codex := proto.Launcher{Name: "codex", Agent: "codex", Source: "zshrc", PermissionModes: modes, QuotaScope: "codex:one"}
			claude := proto.Launcher{Name: "claude", Agent: "claude", Source: "zshrc", PermissionModes: modes, QuotaScope: "claude:two"}
			c.hub.launchers["low-disk"] = []proto.Launcher{codex, claude}
			c.hub.mu.Unlock()
			hub := &lateModels{slowRepoHub: c.hub}
			usage := &silentUsage{intTestDevices: newIntTestDevices(c.hub.intTestHub), hub: hub, after: tc.after, accounts: []proto.UsageAccount{used(codex, 100), used(claude, 5)}}
			c.serve(hub, usage, map[string]any{
				models.ModelProfilesKey: models.ModelProfiles{Profiles: []models.ModelProfile{{ID: "work", Name: "Work", DefaultRole: "dev", Tiers: map[string]models.ModelTier{
					"dev": {Candidates: tc.candidates, CandidatePolicy: models.CandidatePolicyOrdered},
				}}}},
				models.ModelProfileStateKey: models.ModelProfileState{Active: "work"},
			})
			if c.look(); !strings.Contains(string(c.permissions), `"launcher":"codex"`) {
				t.Fatalf("the card: %s", c.said)
			}
			if tc.refused {
				c.start(http.StatusConflict)
				if c.look(); !strings.Contains(string(c.permissions), `"launcher":"claude"`) {
					t.Errorf("the new card: %s", c.said)
				}
			}
			c.start(http.StatusOK)
			said := func() string {
				row, err := c.store.TaskPlan(t.Context(), "plan_slow")
				var tasks []struct {
					Error string `json:"error"`
				}
				if err != nil || json.Unmarshal(row.Tasks, &tasks) != nil || len(tasks) != 1 {
					t.Fatalf("the plan: %+v, %v", row, err)
				}
				return tasks[0].Error
			}
			for deadline := time.Now().Add(20 * time.Second); len(hub.started()) == 0 && said() == "" && time.Now().Before(deadline); {
				<-time.After(50 * time.Millisecond)
			}
			if got := hub.started(); fmt.Sprint(got) != fmt.Sprint(tc.want) || !strings.Contains(said(), tc.says) {
				t.Errorf("started %v, want %v; the task says %q", got, tc.want, said())
			}
			usage.mu.Lock()
			defer usage.mu.Unlock()
			t.Logf("started %v; the task says %q; the usage was read for %v", hub.started(), said(), usage.waits)
		})
	}
}
