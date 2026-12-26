package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/launcherlist"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// The probe of a failing launcher is a real request to a model and may take minutes. A check of a Start card waits for it
// only in its own time and names the computer. The probe goes on: whoever joined it gets its result, and so does the next check.
func TestACheckLeavesALauncherProbeRunning(t *testing.T) {
	s, f := launcherHealthHubL2(t)
	s.RecordHealth(t.Context(), "l4", "work", HealthResult{Err: "broken", Source: "check"})
	delete(f.checks, "l4/work") // it works again
	release, entered := make(chan struct{}), make(chan struct{})
	checkHooksOnL2(f).onCheck = func(*serviceHost) {
		close(entered)
		<-release
	}
	var q platform.Questions
	check := platform.WithQuestions(t.Context(), &q, 0, 0)
	if _, got, checked := s.RecheckLauncherNow(check, "l4", "work"); got || checked {
		t.Fatalf("got %t, checked %t without waiting", got, checked)
	}
	if silent := platform.Unanswered(check); len(silent) != 1 || silent[0] != "l4" {
		t.Errorf("unanswered: %v", silent)
	}
	<-entered
	joined := make(chan bool, 1)
	go func() {
		res, got, checked := s.RecheckLauncherNow(t.Context(), "l4", "work")
		joined <- res.Ok && got && checked
	}()
	waitForT5(t, "a start to join the probe", func() bool {
		s.health.Mu.Lock()
		defer s.health.Mu.Unlock()
		rc := s.health.Recheck[HealthKey("l4", "work")]
		return rc != nil && rc.Waiters >= 1
	})
	close(release)
	if !<-joined {
		t.Error("the start that joined the probe did not get its result")
	}
	if h, ok := s.LauncherHealth(t.Context(), "l4", "work"); !ok || h.State != HealthOK {
		t.Errorf("the launcher is still %+v", h)
	}
}

// What a Start card is checked by has another name after each change of the profiles, the provider in use or a computer's
// launchers, and the same one while nothing changes.
func TestCardRevisionFollowsEveryChange(t *testing.T) {
	c, h := newRoleLaunchComponent(t)
	put := func(key string, value any) {
		if err := h.MemStore().PutSetting(t.Context(), key, value); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]string{}
	for _, step := range []struct {
		name   string
		change func()
	}{
		{"at first", func() {}},
		{"another candidate", func() {
			put(ModelProfilesKey, ModelProfiles{Profiles: []ModelProfile{{ID: "work", Tiers: map[string]ModelTier{"dev": {Launcher: "codex"}}}}})
		}},
		{"another profile in use", func() { put(ModelProfileStateKey, ModelProfileState{Active: "work"}) }},
		{"a provider", func() {
			put(LaunchersManagedKey, []StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{Name: "gate", BaseURL: "https://gateway.example", Model: "default"}}})
			c.onSettingWritten(LaunchersManagedKey)
		}},
		{"a computer's launchers", func() { c.InvalidateLauncherListCache("box") }},
		{"a provider's models", func() { <-time.After(time.Millisecond); c.invalidateGatewayModelRows("gate") }},
	} {
		step.change()
		revision := fmt.Sprint(c.CardRevision(t.Context(), []string{"box"}))
		if before, ok := seen[revision]; ok {
			t.Errorf("%s: the same as %s", step.name, before)
		}
		seen[revision] = step.name
		if again := fmt.Sprint(c.CardRevision(t.Context(), []string{"box"})); again != revision {
			t.Errorf("%s: it changes by itself", step.name)
		}
	}
}

// inACheck is a host whose questions go through the check they belong to, as the assistant's own do (Service.call).
type inACheck struct {
	*roleLaunchTestHost
	lists atomic.Int64
}

func (h *inACheck) Call(ctx context.Context, device, method string, params, out any) error {
	send := func(ctx context.Context, device, method string, params, out any) error {
		if method == assistantwire.DeviceLaunchersList {
			h.lists.Add(1)
		}
		return h.roleLaunchTestHost.Call(ctx, device, method, params, out)
	}
	if asked, err := platform.Ask(ctx, device, method, params, out, send); asked {
		return err
	}
	return send(ctx, device, method, params, out)
}

// A computer's launcher list that was dropped is asked for again, also by the check that had read it before.
func TestADroppedLauncherListIsAskedForAgain(t *testing.T) {
	_, inner := newRoleLaunchComponent(t)
	h := &inACheck{roleLaunchTestHost: inner}
	c := New(h)
	var q platform.Questions
	check := platform.WithQuestions(t.Context(), &q, time.Minute, time.Minute)
	read := func(want int) {
		t.Helper()
		var list MachineLauncherListing
		if err := c.CachedLauncherList(check, "box", launcherlist.ReadIn(""), &list); err != nil || len(list.Launchers) == 0 || int(h.lists.Load()) != want {
			t.Errorf("%d launchers after %d questions, want %d: %v", len(list.Launchers), h.lists.Load(), want, err)
		}
	}
	read(1)
	read(1)
	c.InvalidateLauncherListCache("box")
	read(2)
}

// Whether a computer has a service of its own is remembered for everyone, also that it did not say so in the time that
// this question has. A check that ends before that, or whose page went away, leaves what is known as it is.
func TestACheckDoesNotForgetAnOwnService(t *testing.T) {
	_, h := newRoleLaunchComponent(t)
	known := OwnSeen{St: proto.OwnServiceState{Agent: "claude", Known: true, Own: true}, At: time.Now().Add(-time.Hour)}
	h.HandleCalls(func(ctx context.Context, _, _ string, _ any) (any, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	host := New(&inACheck{roleLaunchTestHost: h})
	host.models.Own = map[string]OwnSeen{"box/claude": known}
	var q platform.Questions
	check := platform.WithQuestions(t.Context(), &q, 0, 0)
	if st := host.OwnService(check, "box", "claude"); !st.Own || host.models.Own["box/claude"].At != known.At {
		t.Errorf("the check's time was over: %+v, kept %+v", st, host.models.Own["box/claude"])
	}
	page, leave := context.WithCancel(platform.WithQuestions(t.Context(), &q, time.Minute, 0))
	leave()
	if st := host.OwnService(page, "box", "claude"); !st.Own || host.models.Own["box/claude"].At != known.At {
		t.Errorf("the page went away: %+v, kept %+v", st, host.models.Own["box/claude"])
	}
	h.HandleCalls(func(context.Context, string, string, any) (any, error) { return nil, errors.New("unknown method") })
	if st := host.OwnService(platform.WithQuestions(t.Context(), &q, time.Minute, 0), "box", "claude"); st.Own || host.models.Own["box/claude"].At == known.At {
		t.Errorf("an older node said that it cannot tell: %+v", st)
	}
}

// silentUsage is a device layer whose reads of the usage, and questions to a computer, end only with their caller's time.
type silentUsage struct {
	DeviceLayer
	accounts *int // how often it was asked for the accounts of Antigravity, which it knows; nil: it does not say
}

type silentUsageHost struct {
	*roleLaunchTestHost
	computer silentUsage
}

func (h silentUsageHost) DeviceLayer() DeviceLayer { return h.computer }

func (silentUsage) Canonical(id string) string                     { return id }
func (silentUsage) Has(string) bool                                { return true }
func (silentUsage) Summary(string) (devices.Summary, bool)         { return devices.Summary{}, false }
func (silentUsage) ConnectedAt(string) time.Time                   { return time.Time{} }
func (silentUsage) UsageGatewayAccounts() proto.GatewayAccounts    { return proto.GatewayAccounts{} }
func (silentUsage) UsageGatewaySourceForURL(string) (string, bool) { return "", false }

func (silentUsage) UsageAccounts(ctx context.Context) []proto.UsageAccount {
	<-ctx.Done()
	return nil
}

func (s silentUsage) CallNode(ctx context.Context, _, _ string, _ json.RawMessage) (json.RawMessage, error) {
	if s.accounts != nil {
		*s.accounts++
		return json.Marshal(assistantwire.AgyProfiles{PoolMode: assistantwire.AgyPoolPooled, Profiles: []assistantwire.AgyProfileView{{Launcher: "agy@one"}, {Launcher: "agy@two"}}})
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func (silentUsage) CapacitySnapshot(ctx context.Context) proto.CapacitySnapshot {
	<-ctx.Done()
	return proto.CapacitySnapshot{}
}

// Everything that a check can do without shares one time for it, however it is asked for. What the questions before have
// left is all that the first one waits for, and the next ones wait no more.
func TestTheUsageGetsWhatIsLeftOfACheck(t *testing.T) {
	const extra, left = 2 * time.Second, 50 * time.Millisecond
	for name, read := range map[string]func(c *Component, ctx context.Context){
		"the accounts": func(c *Component, ctx context.Context) { c.UsageAccounts(ctx) },
		"the capacity": func(c *Component, ctx context.Context) { c.CapacitySnapshot(ctx) },
		"a full pool":  func(c *Component, ctx context.Context) { c.CapacityNote(ctx, "claude") },
		"a launcher with backups": func(c *Component, ctx context.Context) {
			_, _, _ = c.resolveFallbackLauncherBinding(ctx, PurposeAgent, "", assistantwire.ModelBinding{Provider: "launcher.auto"})
		},
		"which accounts of Antigravity there are": func(c *Component, ctx context.Context) { c.AgyProfiles(ctx, "box") },
		"the best account of Antigravity": func(c *Component, ctx context.Context) {
			c.RankAgyAccounts(ctx, "box", "", assistantwire.AgyProfiles{}, []string{"agy"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, inner := newRoleLaunchComponent(t)
			if err := inner.MemStore().PutSetting(t.Context(), LaunchersManagedKey, []StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{Name: "auto", Kind: proto.KindFallback}}}); err != nil {
				t.Fatal(err)
			}
			c := New(silentUsageHost{roleLaunchTestHost: inner})
			synctest.Test(t, func(t *testing.T) {
				var q platform.Questions
				check := platform.WithQuestions(t.Context(), &q, time.Minute, extra)
				if spent, checking := platform.ExtraLeft(check); !checking || spent != extra {
					t.Fatal(spent, checking)
				}
				<-time.After(extra - left) // the questions before
				for _, want := range []time.Duration{left, 0} {
					start := time.Now()
					if read(c, check); time.Since(start) != want {
						t.Errorf("it took %s with %s left", time.Since(start), want)
					}
				}
				if name == "which accounts of Antigravity there are" && (!platform.Owed(check) || len(platform.Unanswered(check)) > 0) {
					t.Errorf("owed %t, unanswered %v", platform.Owed(check), platform.Unanswered(check))
				}
				<-time.After(time.Minute) // the question ends behind
			})
		})
	}
}

// A check looks at a task several times, and a silent computer's usage may take all the time after the first look. The later
// looks, and what follows the check, go by the same accounts of Antigravity as the first, so that what the card shows is
// what is confirmed.
func TestACheckKeepsTheAccounts(t *testing.T) {
	_, inner := newRoleLaunchComponent(t)
	asked := 0
	c := New(silentUsageHost{inner, silentUsage{accounts: &asked}})
	synctest.Test(t, func(t *testing.T) {
		var q platform.Questions
		check := platform.WithQuestions(t.Context(), &q, 10*time.Second, 2*time.Second)
		look := func(ctx context.Context, want int) {
			t.Helper()
			if got := c.AgyProfiles(ctx, "box"); got.PoolMode != assistantwire.AgyPoolPooled || asked != want {
				t.Errorf("%+v after %d questions, want %d", got, asked, want)
			}
		}
		look(check, 1)
		c.UsageAccounts(check)
		look(check, 1)
		platform.Owe(check)
		look(platform.NextStep(check, 10*time.Second, 6*time.Second), 1)
		look(platform.WithQuestions(t.Context(), &q, 10*time.Second, 2*time.Second), 2)
		look(t.Context(), 3)
	})
}

// late is a host with a computer that does not answer some questions, and with extensions that hang.
type late struct {
	*inACheck
	computer silentUsage
	hangs    bool
}

func (h *late) DeviceLayer() DeviceLayer { return h.computer }

func (h *late) AppCall(ctx context.Context, _, _ string, _, _ any) error {
	if !h.hangs {
		return nil
	}
	<-ctx.Done()
	return ctx.Err()
}

// What a check of a Start card can do without never holds it for longer than the time that is left for all of that, names
// no computer as silent, and leaves nothing half read for others.
func TestACheckGoesOnWithout(t *testing.T) {
	const extra, left = 2 * time.Second, 50 * time.Millisecond
	gateway := StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gate", BaseURL: "https://gateway.example", Model: "old"},
		GatewayCatalog: &gatewayModelCatalog{SyncedAt: time.Unix(1, 0), Models: []proto.ProviderModel{{ID: "old"}}}}
	for name, tc := range map[string]struct {
		silent func(device, method string) bool
		hangs  bool
		before func(c *Component)
		read   func(t *testing.T, c *Component, ctx context.Context)
		settle bool // the card says that it is not settled
		after  func(t *testing.T, c *Component)
	}{
		"the default model of an Antigravity account": {
			silent: func(_, method string) bool { return method == assistantwire.DeviceLaunchersModels },
			read:   func(_ *testing.T, c *Component, ctx context.Context) { c.pooledAgyLauncher(ctx, "box", "agy@one", "") },
			settle: true,
		},
		"the models that a quota record is about": {
			silent: func(_, method string) bool { return method == assistantwire.DeviceLaunchersModels },
			read:   func(_ *testing.T, c *Component, ctx context.Context) { _, _ = c.quotaModels(ctx, "box", "agy") },
			settle: true,
		},
		"a launcher's models, with an extension that hangs": {
			hangs: true,
			before: func(c *Component) {
				c.CacheLauncherModelRows(context.Background(), "box", "claude", []proto.AgentModel{{ID: "opus"}, {ID: "added"}})
			},
			read: func(t *testing.T, c *Component, ctx context.Context) {
				if set := c.LauncherModelSet(ctx, "box", "claude"); set != nil {
					t.Errorf("a list that may lack models: %v", set)
				}
				if rows := c.cachedLauncherModelRows(ctx, "box", "claude"); len(rows) != 2 {
					t.Errorf("what was kept before: %+v", rows)
				}
			},
			settle: true,
			after: func(t *testing.T, c *Component) {
				if set := c.LauncherModelSet(t.Context(), "box", "claude"); !set["opus"] {
					t.Errorf("the next reader: %v", set)
				}
			},
		},
		"a gateway's list that is out of date": {
			before: func(c *Component) {
				c.gatewayModels.byName = map[string]*gatewayModelRefresh{"gate": {done: make(chan struct{}), state: gatewaySyncing}}
			},
			read: func(t *testing.T, c *Component, ctx context.Context) {
				if l := c.refreshExpiredGatewayCatalog(ctx, gateway); l.GatewayCatalog != gateway.GatewayCatalog {
					t.Error("another list")
				}
			},
			settle: true,
		},
		"every computer's launchers, after a restart": {
			silent: func(device, _ string) bool { return device == "slow" },
			before: func(c *Component) { c.models.Zshrc = nil },
			read: func(t *testing.T, c *Component, ctx context.Context) {
				rows := c.ZshrcLaunchers(ctx, false)
				if len(rows) != 2 || c.launchersWarm() {
					t.Errorf("%+v, kept for others: %t", rows, c.launchersWarm())
				}
			},
			settle: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, inner := newRoleLaunchComponent(t, proto.Launcher{Name: "agy@one", Agent: "agy", Source: "zshrc"})
			inner.SetDevices(assistantwire.Device{ID: "box", Name: "box", Online: true, Reachable: true}, assistantwire.Device{ID: "slow", Name: "slow", Online: true, Reachable: true})
			inner.HandleCalls(func(ctx context.Context, device, method string, _ any) (any, error) {
				if tc.silent != nil && tc.silent(device, method) {
					<-ctx.Done()
					return nil, ctx.Err()
				}
				if method == assistantwire.DeviceLaunchersModels {
					return proto.LauncherModels{Models: []proto.AgentModel{{ID: "opus", Default: true}}}, nil
				}
				return map[string]any{"launchers": []proto.Launcher{{Name: "claude", Agent: "claude", Source: "zshrc"}}}, nil
			})
			asked := 0
			h := &late{inACheck: &inACheck{roleLaunchTestHost: inner}, computer: silentUsage{accounts: &asked}, hangs: tc.hangs}
			c := New(h)
			c.discoveredAllowAll = true
			c.models.Zshrc = map[string][]proto.Launcher{"box": {{Name: "claude", Agent: "claude", Source: "zshrc"}, {Name: "codex", Agent: "codex", Source: "zshrc"}, {Name: "agy@one", Agent: "agy", Source: "zshrc"}}}
			synctest.Test(t, func(t *testing.T) {
				if tc.before != nil {
					tc.before(c)
				}
				var q platform.Questions
				check := platform.WithQuestions(t.Context(), &q, time.Minute, extra)
				platform.ExtraLeft(check)
				<-time.After(extra - left) // the questions before
				start := time.Now()
				tc.read(t, c, check)
				if took := time.Since(start); took > left {
					t.Errorf("it took %s with %s left", took, left)
				}
				if silent := platform.Unanswered(check); len(silent) > 0 || platform.Owed(check) != tc.settle {
					t.Errorf("unanswered %v, owed %t", silent, platform.Owed(check))
				}
				<-time.After(time.Minute) // what was asked ends behind
				if h.hangs = false; tc.after != nil {
					tc.after(t, c)
				}
			})
		})
	}
}
