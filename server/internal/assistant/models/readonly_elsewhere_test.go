package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func readonlyStageRequest(d assistantwire.LaunchDraftInput) LaunchResolveReq {
	d.Machine, d.ReadonlyWork, d.Capability, d.LegacyPermissionMode, d.ReadonlyElsewhere = "box", true, "readonly", "plan", true
	return LaunchResolveReq{Lang: i18n.En, Draft: d, DraftFn: launchadapt.DraftFromTaskPlan, TaskDispatch: true, FailClosedReadonly: true,
		Caller: assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"}}
}

func launchersOnly(launchers []proto.Launcher) func(context.Context, string, string, any) (any, error) {
	return func(_ context.Context, _, method string, _ any) (any, error) {
		if method == assistantwire.DeviceLaunchersList {
			return map[string]any{"launchers": launchers}, nil
		}
		return nil, assistantwire.ErrNoDevice
	}
}

func refusedReadonly(err error) bool {
	var refusal *rpc.Error
	return errors.As(err, &refusal) && refusal.Code == "readonly_unsupported"
}

// A review whose role has no Agent that can be held to read-only runs on another one of the same computer, and says so.
func TestReadonlyWorkMovesToAnotherAgentOfTheComputer(t *testing.T) {
	c, h := newRoleLaunchComponent(t, proto.Launcher{Name: "agy-first", Agent: "agy", Source: "zshrc"},
		proto.Launcher{Name: "codex-open", Agent: "codex", Source: "zshrc", ReadonlyUnsupported: true})
	for _, tc := range []struct {
		name  string
		role  []string
		draft assistantwire.LaunchDraftInput
		asked bool // without ReadonlyElsewhere
		moved bool
	}{
		{name: "the role's only Agent", role: []string{"agy-first"}, moved: true},
		{name: "every Agent of the role", role: []string{"agy-first", "codex-open"}, moved: true},
		{name: "one of the role's own can", role: []string{"agy-first", "codex"}},
		{name: "an entry that does not ask for it", role: []string{"agy-first"}, asked: true},
		{name: "a launcher the caller chose", role: []string{"claude"}, draft: assistantwire.LaunchDraftInput{Launcher: "agy-first"}},
		{name: "a model the caller chose", role: []string{"agy-first"}, draft: assistantwire.LaunchDraftInput{Model: "their-model"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tier := ModelTier{CandidatePolicy: CandidatePolicyOrdered}
			for _, name := range tc.role {
				tier.Candidates = append(tier.Candidates, TierCandidate{Launcher: name, Model: "the-role-s-model"})
			}
			tier.Normalize()
			putRoleLaunchProfile(t, h, map[string]ModelTier{"core": tier})
			tc.draft.Preset = "@core"
			req := readonlyStageRequest(tc.draft)
			req.Draft.ReadonlyElsewhere = !tc.asked
			wire, _, err := c.ResolveTaskPlacement(t.Context(), req)
			switch {
			case tc.moved:
				other := wire.ReadonlyFallback
				if err != nil || wire.Capability != "readonly" || wire.Machine != "box" || !slices.Contains([]string{"claude", "codex"}, wire.LegacyLauncher) || wire.EffectiveModel() == "the-role-s-model" || strings.TrimPrefix(wire.RequestedPreset, "@") != "core" {
					t.Fatalf("launch = %+v, %v", wire, err)
				}
				if other == nil || other.Preferred != "Antigravity" || other.Actual != KindName(wire.Runtime) {
					t.Fatalf("the change is not on record: %+v", other)
				}
			case tc.asked || tc.draft != assistantwire.LaunchDraftInput{Preset: "@core"}:
				if !refusedReadonly(err) {
					t.Fatalf("launch = %+v, %v; want the refusal", wire, err)
				}
			default:
				if err != nil || wire.LegacyLauncher != "codex" || wire.EffectiveModel() != "the-role-s-model" {
					t.Fatalf("launch = %+v, %v; want the role's own", wire, err)
				}
			}
		})
	}
}

// The Agent that is replaced is the one that was refused, whichever place it has in the role.
func TestWhatAStandInReplaces(t *testing.T) {
	c, _ := newRoleLaunchComponent(t, proto.Launcher{Name: "agy-first", Agent: "agy", Source: "zshrc"})
	role := []TierCandidate{{Launcher: "elsewhere-only"}, {Launcher: "claude"}, {Launcher: "agy-first"}, {Launcher: "codex"}}
	for _, tc := range []struct{ data, want string }{{`{"launcher":"codex"}`, "codex"}, {`{}`, "agy-first"}, {"", "agy-first"}} {
		if got := c.refusedReadonly(t.Context(), "box", &rpc.Error{Code: "readonly_unsupported", Data: []byte(tc.data)}, role); got != tc.want {
			t.Errorf("a refusal with %q is about %q, want %q", tc.data, got, tc.want)
		}
	}
}

// Whatever a computer has and whatever the role lists: read-only work starts read-only, there, on an Agent that can be
// held to it, whenever there is one; otherwise nothing starts.
func TestReadonlyWorkNeverStartsWritable(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		enforces, launchers := map[string]bool{}, []proto.Launcher{}
		for i, n := 0, rapid.IntRange(1, 5).Draw(rt, "launchers"); i < n; i++ {
			l := proto.Launcher{Name: fmt.Sprintf("l%d", i), Agent: rapid.SampledFrom([]string{"agy", "claude", "codex"}).Draw(rt, "agent"), Source: "zshrc"}
			l.ReadonlyUnsupported = l.Agent != "agy" && rapid.Bool().Draw(rt, "options against read-only")
			enforces[l.Name], launchers = l.Agent != "agy" && !l.ReadonlyUnsupported, append(launchers, l)
		}
		c, h := newRoleLaunchComponent(t)
		h.HandleCalls(launchersOnly(launchers))
		c.models.Zshrc = map[string][]proto.Launcher{"box": launchers}
		has := func() (out []string) {
			for _, l := range launchers {
				out = append(out, fmt.Sprintf("%s:%s:%v", l.Name, l.Agent, enforces[l.Name]))
			}
			return out
		}
		tier, own, ownCan := ModelTier{CandidatePolicy: CandidatePolicyOrdered}, []string{}, false
		for _, l := range rapid.SliceOfNDistinct(rapid.SampledFrom(launchers), 1, len(launchers), func(l proto.Launcher) string { return l.Name }).Draw(rt, "role") {
			tier.Candidates = append(tier.Candidates, TierCandidate{Launcher: l.Name})
			own, ownCan = append(own, l.Name), ownCan || enforces[l.Name]
		}
		tier.Normalize()
		putRoleLaunchProfile(t, h, map[string]ModelTier{"core": tier})
		wire, _, err := c.ResolveTaskPlacement(t.Context(), readonlyStageRequest(assistantwire.LaunchDraftInput{Preset: "@core"}))
		if err != nil {
			if ownCan || !refusedReadonly(err) {
				rt.Fatalf("role %v of %v: %v", own, has(), err)
			}
			for name, can := range enforces {
				if can {
					rt.Fatalf("role %v of %v: refused, though %s can: %v", own, has(), name, err)
				}
			}
			return
		}
		if wire.Capability != "readonly" || wire.Machine != "box" || !enforces[wire.LegacyLauncher] {
			rt.Fatalf("role %v of %v started %+v", own, has(), wire)
		}
		if ownCan != slices.Contains(own, wire.LegacyLauncher) {
			rt.Fatalf("role %v of %v: ran on %s", own, has(), wire.LegacyLauncher)
		}
		if !ownCan && (wire.ReadonlyFallback == nil || strings.TrimSpace(wire.ReadonlyFallback.Preferred) == "") {
			rt.Fatal("the change is not on record")
		}
	})
}

// Which Agent stands in, and when none does: what the owner hid, what cannot start now and what is no Agent to start
// unasked are left alone, and a role picked in a swap is not an Agent picked.
func TestWhoStandsInForReadonlyWork(t *testing.T) {
	// The web's swap names a role with the runtime filled in, which the stored role leaves out.
	own := assistantwire.LaunchDraftInput{Launcher: "agy-first", Runtime: "agy", Model: "the-role-s-model"}
	for _, tc := range []struct {
		name      string
		role      []string
		launchers []proto.Launcher
		draft     assistantwire.LaunchDraftInput
		hidden    []string
		signedOut []string
		limited   []string
		want      string // the launcher; "" for the refusal
		outside   bool   // it is not one of the role's
		chosen    bool   // the refusal is about the Agent somebody chose, not about the computer
	}{
		{name: "in the order launchers replace each other", want: "claude", outside: true},
		{name: "a hidden one is left alone", hidden: []string{"claude"}, want: "codex", outside: true},
		{name: "all of them hidden", hidden: []string{"claude", "codex"}},
		{name: "one that is signed out", signedOut: []string{"claude"}, want: "codex", outside: true},
		{name: "one that is over its limit", limited: []string{"claude"}, want: "codex", outside: true},
		{name: "all of them over their limits", limited: []string{"claude", "codex"}},
		{name: "all of them signed out", signedOut: []string{"claude", "codex"}},
		{name: "a desktop app", hidden: []string{"claude", "codex"}, launchers: []proto.Launcher{{Name: "codex-app", Agent: "codex", Source: "codex_app"}}},
		{name: "the role's own that could is over its limit", role: []string{"claude", "agy-first"}, limited: []string{"claude"}, want: "codex", outside: true},
		{name: "the role's first one is not on this computer", role: []string{"elsewhere-only", "agy-first"}, want: "claude", outside: true},
		{name: "a swap to the role", draft: own, want: "claude", outside: true},
		{name: "a swap to the role as it is stored", draft: assistantwire.LaunchDraftInput{Launcher: "agy-first", Model: "the-role-s-model"}, want: "claude", outside: true},
		{name: "a swap to the role on another Agent", draft: assistantwire.LaunchDraftInput{Launcher: "agy-first", Runtime: "codex"}, chosen: true},
		{name: "a swap to a role with another candidate", role: []string{"agy-first", "codex"}, draft: own, want: "codex"},
		{name: "a swap to the role with another model", draft: assistantwire.LaunchDraftInput{Launcher: "agy-first", Model: "their-model"}, chosen: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			launchers := append([]proto.Launcher{{Name: "agy-first", Agent: "agy", Source: "zshrc"}, {Name: "codex", Agent: "codex", Source: "zshrc"},
				{Name: "claude", Agent: "claude", Source: "zshrc"}}, tc.launchers...)
			c, h := newRoleLaunchComponent(t)
			h.HandleCalls(launchersOnly(launchers))
			c.models.Zshrc = map[string][]proto.Launcher{"box": launchers}
			tier := ModelTier{CandidatePolicy: CandidatePolicyOrdered}
			for _, name := range append(tc.role, "agy-first")[:max(1, len(tc.role))] {
				tier.Candidates = append(tier.Candidates, TierCandidate{Launcher: name, Model: "the-role-s-model"})
			}
			tier.Normalize()
			putRoleLaunchProfile(t, h, map[string]ModelTier{"core": tier})
			var health HealthStore
			for _, name := range tc.signedOut {
				health.Records = append(health.Records, LauncherHealth{Machine: "box", Launcher: name, Agent: name, Channel: proto.NativeChannel(name),
					ChannelKind: proto.ChannelNative, State: HealthNotLoggedIn, Kind: ErrKindNotLoggedIn, Source: HealthSourceCheck, CheckedAt: time.Now()})
			}
			for key, value := range map[string]any{LaunchersHiddenKey: tc.hidden, LaunchersHealthKey: health} {
				if err := h.MemStore().PutSetting(t.Context(), key, value); err != nil {
					t.Fatal(err)
				}
			}
			reset := time.Now().Add(time.Hour)
			for _, name := range tc.limited {
				c.RecordHealth(t.Context(), "box", name, HealthResult{Err: "You've hit your usage limit", Source: HealthSourceCheck, Kind: ErrKindUsageLimit, ResetsAt: &reset})
			}
			tc.draft.Preset = "@core"
			wire, _, err := c.ResolveTaskPlacement(t.Context(), readonlyStageRequest(tc.draft))
			if tc.want == "" {
				var none *assistantwire.NoReadonlyAgentError
				if tc.chosen == errors.As(err, &none) || !tc.chosen && !refusedReadonly(err) || wire.LegacyLauncher != "" {
					t.Fatalf("launch = %s %+v, %v; want the refusal", wire.LegacyLauncher, wire.ReadonlyFallback, err)
				}
				return
			}
			other := wire.ReadonlyFallback
			if err != nil || wire.LegacyLauncher != tc.want || wire.Capability != "readonly" ||
				tc.outside != (other != nil && other.Reason == assistantwire.ReadonlyFallbackOutsideRole && other.Preferred == "Antigravity") {
				t.Fatalf("launch = %s %+v, %v", wire.LegacyLauncher, other, err)
			}
		})
	}
}

// slowInventory is a computer whose first look-up, which every launch begins with, takes as long as wait says.
type slowInventory struct {
	*roleLaunchTestHost
	wait func(context.Context)
}

func (h *slowInventory) MachineByName(ctx context.Context, name string) (assistantwire.Device, bool) {
	if wait := h.wait; wait != nil {
		h.wait = nil
		wait(ctx)
	}
	return h.roleLaunchTestHost.MachineByName(ctx, name)
}

// The search for a stand-in ends in time, and what it could not find out it neither says nor leaves behind: the refusal
// stays as it was, and the launchers' health, their list and the computer's own service read as before.
func TestSearchForAStandInEnds(t *testing.T) {
	after := func(d time.Duration) func(context.Context) {
		return func(ctx context.Context) {
			select {
			case <-ctx.Done():
			case <-time.After(d):
			}
		}
	}
	never := func(ctx context.Context) { <-ctx.Done() }
	for _, tc := range []struct {
		name       string
		inventory  func(context.Context)
		list       func(context.Context) // before the list is answered
		unread     bool                  // the list fails
		ownService bool                  // a provider that asks for the computer's own service, which does not answer
		signedOut  bool                  // Claude Code
		leaves     time.Duration         // the caller
		want       string
		took       time.Duration
	}{
		{name: "the list cannot be read", unread: true},
		{name: "the list never comes", list: never, took: readonlyElsewhereMost},
		{name: "the first one never answers", inventory: never, took: readonlyElsewhereMost},
		{name: "the first one is slow and cannot, the second can", inventory: after(3 * time.Second), signedOut: true, want: "codex", took: 3 * time.Second},
		{name: "found just in time", inventory: after(7850 * time.Millisecond), want: "claude", took: 7850 * time.Millisecond},
		{name: "found after the mark and before the end", inventory: after(7950 * time.Millisecond), took: 7950 * time.Millisecond},
		{name: "the own service is not answered", ownService: true, took: readonlyElsewhereMost - readonlyElsewhereSpare},
		{name: "the caller leaves", inventory: never, leaves: time.Second, took: time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				launchers := []proto.Launcher{{Name: "claude", Agent: "claude", Source: "zshrc"}, {Name: "codex", Agent: "codex", Source: "zshrc"}}
				c, h := newRoleLaunchComponent(t)
				answer := launchersOnly(launchers)
				h.HandleCalls(func(ctx context.Context, machine, method string, params any) (any, error) {
					switch {
					case method == DeviceLaunchersOwnService:
						never(ctx)
						return nil, ctx.Err()
					case method == assistantwire.DeviceLaunchersList && tc.unread:
						return nil, errors.New("the computer does not answer")
					case method == assistantwire.DeviceLaunchersList && tc.list != nil:
						tc.list(ctx)
						return nil, ctx.Err()
					}
					return answer(ctx, machine, method, params)
				})
				c.models.Zshrc = map[string][]proto.Launcher{"box": launchers}
				putRoleLaunchProfile(t, h, map[string]ModelTier{"core": {Launcher: "agy-first"}})
				health := HealthStore{Records: []LauncherHealth{}}
				if tc.signedOut {
					health.Records = append(health.Records, LauncherHealth{Machine: "box", Launcher: "claude", Agent: "claude", Channel: proto.NativeChannel("claude"),
						ChannelKind: proto.ChannelNative, State: HealthNotLoggedIn, Kind: ErrKindNotLoggedIn, Source: HealthSourceCheck, CheckedAt: time.Now()})
				}
				if err := h.MemStore().PutSetting(t.Context(), LaunchersHealthKey, health); err != nil {
					t.Fatal(err)
				}
				own := OwnSeen{St: proto.OwnServiceState{Agent: "claude", Known: true, Own: true, Via: "login"}, At: time.Now().Add(-2 * OwnServiceFresh)}
				if tc.ownService {
					putLaunchers(t, c, StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw", Agent: "claude", BaseURL: "https://gw.example.com",
						APIKey: "example-key", OwnService: proto.OwnServiceSkip}})
					c.models.Own = map[string]OwnSeen{"box/claude": own}
				}
				seen := func() string {
					records, limits := c.LauncherHealthSnapshot(t.Context())
					var stored HealthStore
					_, _ = h.MemStore().Setting(t.Context(), LaunchersHealthKey, &stored)
					raw, _ := json.Marshal([]any{records, limits, stored})
					return string(raw)
				}
				before := seen()
				c.host = &slowInventory{roleLaunchTestHost: h, wait: tc.inventory}
				ctx, leave := context.WithCancel(t.Context())
				defer leave()
				if tc.leaves > 0 {
					time.AfterFunc(tc.leaves, leave)
				}
				refusal, began := &rpc.Error{Code: "readonly_unsupported", Message: "Antigravity cannot enforce read-only access on box."}, time.Now()
				wire, _, err := c.readonlyElsewhere(ctx, readonlyStageRequest(assistantwire.LaunchDraftInput{Preset: "@core"}), refusal)
				if took := time.Since(began); took != tc.took {
					t.Errorf("it took %v, want %v", took, tc.took)
				}
				if wire.LegacyLauncher != tc.want || tc.want == "" && err != error(refusal) || tc.want != "" && err != nil {
					t.Errorf("launch = %q, %v; want %q or the refusal as it was", wire.LegacyLauncher, err, tc.want)
				}
				synctest.Wait()
				if now := seen(); now != before {
					t.Errorf("health was %s, is %s", before, now)
				}
				if tc.ownService && c.models.Own["box/claude"] != own {
					t.Errorf("the own service was %+v, is %+v", own, c.models.Own["box/claude"])
				}
				// The computer answers again: nothing kept from the search stands in the way.
				if !tc.unread {
					h.HandleCalls(answer)
					if list, known := c.LaunchersHere(t.Context(), "box"); !known || len(list) < len(launchers) {
						t.Errorf("launchers = %v, %v", list, known)
					}
				}
			})
		})
	}
}
