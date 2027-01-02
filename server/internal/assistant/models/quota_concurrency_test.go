package models

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestQuotaConcurrencyRequiresOneBoundPool(t *testing.T) {
	c, d, _ := quotaRoutingService(t)
	now := time.Now()
	const pool = `{"id":"shared","provider":"codex","pool_kind":"metered","launchers":["codex","flat"],"max_concurrency":3}`
	other := strings.Replace(pool, "shared", "second", 1)
	only := func(name string) string { return strings.Replace(pool, `"codex","flat"`, `"`+name+`"`, 1) }
	doc := func(pools string) devices.UsageQuotaDocument { return quotaDoc("source", "codex", pools) }
	fresh := doc(pool)
	binding := &GatewayQuotaPool{Source: "source", Provider: "codex"}
	group := LauncherGroup{Name: "team", Launchers: []string{"codex", " flat "}, Cap: 2, QuotaPool: binding}
	view := assistantwire.AdmissionView{Machines: []assistantwire.AdmissionMachineView{{ID: "server"}}}
	view.Settings.LauncherGroups = []LauncherGroup{group}
	for _, tc := range []struct {
		name string
		docs []devices.UsageQuotaDocument
	}{
		{"missing", nil},
		{"wrong schema", []devices.UsageQuotaDocument{devices.NewUsageQuotaDocument("source", "codex", json.RawMessage(`{"schema":"quota/2","pools":[`+pool+`]}`), now, false)}},
		{"stale", []devices.UsageQuotaDocument{devices.NewUsageQuotaDocument("source", "codex", fresh.Document(), now.Add(-time.Hour), false)}},
		{"failed refresh", []devices.UsageQuotaDocument{devices.NewUsageQuotaDocument("source", "codex", fresh.Document(), now, true)}},
		{"unhealthy", []devices.UsageQuotaDocument{doc(strings.Replace(pool, "3}", `3,"healthy":false}`, 1))}},
		{"no limit", []devices.UsageQuotaDocument{doc(strings.Replace(pool, `,"max_concurrency":3`, "", 1))}},
		{"out of range", []devices.UsageQuotaDocument{doc(strings.Replace(pool, "3}", "1048577}", 1))}},
		{"wrong provider", []devices.UsageQuotaDocument{doc(strings.Replace(pool, `"provider":"codex"`, `"provider":"claude"`, 1))}},
		{"same name wrong source", []devices.UsageQuotaDocument{quotaDoc("other", "codex", pool)}},
		{"same id across sources", []devices.UsageQuotaDocument{fresh, quotaDoc("other", "flat", pool)}},
		{"unbound member", []devices.UsageQuotaDocument{doc(only("codex"))}},
		{"split group", []devices.UsageQuotaDocument{doc(only("codex") + "," + strings.Replace(only("flat"), "shared", "second", 1))}},
		{"two pools", []devices.UsageQuotaDocument{doc(pool + "," + other)}},
		{"second pool without limit", []devices.UsageQuotaDocument{doc(pool + "," + strings.Replace(other, `,"max_concurrency":3`, "", 1))}},
		{"model subset", []devices.UsageQuotaDocument{doc(strings.Replace(pool, "3}", `3,"models":["m-*"]}`, 1))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d.docs = tc.docs
			if got := c.QuotaConcurrency(t.Context(), view, now, func(LauncherGroup) int {
				t.Fatal("ambiguous quota must not sample claims")
				return 0
			}); len(got) != 0 {
				t.Fatalf("unexpected suggestion: %+v", got)
			}
		})
	}
	d.docs = []devices.UsageQuotaDocument{fresh}
	check := func(want bool) {
		t.Helper()
		d.reads = 0
		got := c.QuotaConcurrency(t.Context(), view, now, func(g LauncherGroup) int { return 2 })
		expected := assistantwire.QuotaConcurrency{Group: "team", Cap: 2, MaxConcurrency: 3, SuggestedCap: 2, InFlight: 2}
		if d.reads != 1 || (!want && len(got) != 0) || (want && (len(got) != 1 || got[0] != expected)) {
			t.Fatalf("want suggestion=%v, got %+v in %d reads", want, got, d.reads)
		}
	}
	check(true)
	view.Settings.LauncherGroups[0].QuotaPool = nil
	check(false) // A direct source for codex cannot vouch for flat.
	view.Settings.LauncherGroups[0].Launchers = []string{"codex"}
	check(true)
	// Unbound groups must fail closed when machine inventory is empty, while explicit group bindings still resolve.
	view.Machines = nil
	check(false)
	view.Settings.LauncherGroups[0].QuotaPool = binding
	check(true)
	view.Machines = []assistantwire.AdmissionMachineView{{ID: "server"}}
	view.Settings.Enabled = new(false)
	if got := c.QuotaConcurrency(t.Context(), view, now, nil); len(got) != 0 {
		t.Fatalf("disabled admission: %+v", got)
	}
}

func TestQuotaConcurrencyOmitsConflictingGatewayBindings(t *testing.T) {
	const pool = `{"id":"shared","provider":"codex","pool_kind":"metered","launchers":["codex"],"max_concurrency":1}`
	orders := [][]assistantwire.AdmissionMachineView{
		{{ID: "m1"}, {ID: "m2"}},
		{{ID: "m2"}, {ID: "m1"}},
	}
	for _, mode := range []string{"two_gateway_URLs", "two_sibling_groups", "two_channels"} {
		for _, order := range orders {
			name := mode + "/" + string(order[0].ID) + "_" + string(order[1].ID)
			t.Run(name, func(t *testing.T) {
				c, d, f := quotaRoutingService(t, quotaDoc("source", "codex", pool))
				f.devices = []assistantwire.Device{
					{ID: "m1", Name: "m1", Online: true, Reachable: true},
					{ID: "m2", Name: "m2", Online: true, Reachable: true},
				}
				f.zshrc = map[string][]proto.Launcher{
					"m1": {{Name: "codex", Source: "path"}},
					"m2": {
						{Name: "codex", BaseURL: "https://gw.example.com/v1", Source: "zshrc"},
						{Name: "sib-a", BaseURL: "https://gw.example.com/v1", Source: "zshrc"},
						{Name: "sib-b", BaseURL: "https://gw.example.com/v1", Source: "zshrc"},
					},
				}
				if err := c.PutSetting(t.Context(), LaunchersZshrcKey, f.zshrc); err != nil {
					t.Fatal(err)
				}
				team := LauncherGroup{Name: "team", Launchers: []string{"codex"}, Cap: 3}
				groups := []LauncherGroup{team}
				switch mode {
				case "two_gateway_URLs":
					d.gatewayURLs = map[string]string{
						"gw-a": "https://gw.example.com",
						"gw-b": "https://gw.example.com/v1/responses",
					}
				case "two_sibling_groups":
					groups = append(groups,
						LauncherGroup{Name: "g1", Launchers: []string{"sib-a"}, Cap: 2, QuotaPool: &GatewayQuotaPool{Source: "gw-a", Provider: "auto"}},
						LauncherGroup{Name: "g2", Launchers: []string{"sib-b"}, Cap: 2, QuotaPool: &GatewayQuotaPool{Source: "gw-b", Provider: "auto"}},
					)
				case "two_channels":
					if err := c.PutSetting(t.Context(), ExecChannelsKey, []StoredChannel{
						{Name: "ch-a", BaseURL: "https://gw.example.com/v1", Quota: &proto.ChannelQuota{Source: "gw-a", Provider: "codex"}},
						{Name: "ch-b", BaseURL: "https://gw.example.com", Quota: &proto.ChannelQuota{Source: "gw-b", Provider: "codex"}},
					}); err != nil {
						t.Fatal(err)
					}
				}
				if err := c.PutSetting(t.Context(), "assistant.admission", assistantwire.AdmissionSettings{LauncherGroups: groups}); err != nil {
					t.Fatal(err)
				}
				view := assistantwire.AdmissionView{
					Settings: assistantwire.AdmissionSettings{LauncherGroups: groups},
					Machines: order,
				}
				if got := c.QuotaConcurrency(t.Context(), view, time.Now(), func(LauncherGroup) int {
					t.Fatal("conflicting gateway bindings must not sample claims")
					return 0
				}); len(got) != 0 {
					t.Fatalf("unexpected diagnostic on %s: %+v", mode, got)
				}
				// Positive control: direct-only fleet produces the advisory suggestion.
				view.Machines = []assistantwire.AdmissionMachineView{{ID: "m1"}}
				if got := c.QuotaConcurrency(t.Context(), view, time.Now(), func(LauncherGroup) int { return 0 }); len(got) != 1 || got[0].SuggestedCap != 1 {
					t.Fatalf("direct-only control on %s = %+v, want SuggestedCap 1", mode, got)
				}
			})
		}
	}
}

func TestQuotaConcurrencyProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		capVal := rapid.IntRange(1, 64).Draw(rt, "cap")
		inFlight := rapid.IntRange(0, 64).Draw(rt, "in_flight")
		maxConc := rapid.IntRange(1, 64).Draw(rt, "max_concurrency")
		failing := rapid.Bool().Draw(rt, "doc_failing")
		conflictMode := rapid.IntRange(0, 3).Draw(rt, "conflict_mode") // 0=explicit bound, 1=direct unbound, 2=two gateway URLs conflict, 3=two channels conflict

		poolJSON, err := json.Marshal(map[string]any{
			"id":              "shared",
			"provider":        "codex",
			"pool_kind":       "metered",
			"launchers":       []string{"codex"},
			"max_concurrency": maxConc,
		})
		if err != nil {
			rt.Fatal(err)
		}
		doc := quotaDoc("source", "codex", string(poolJSON))
		if failing {
			doc = devices.NewUsageQuotaDocument(doc.Source(), doc.Launcher(), doc.Document(), doc.ReadAt(), true)
		}
		c, d, f := quotaRoutingService(t, doc)
		f.devices = []assistantwire.Device{{ID: "m1", Name: "m1", Online: true, Reachable: true}}
		team := LauncherGroup{Name: "team", Launchers: []string{"codex"}, Cap: capVal}
		switch conflictMode {
		case 0:
			team.QuotaPool = &GatewayQuotaPool{Source: "source", Provider: "codex"}
		case 1:
			f.zshrc = map[string][]proto.Launcher{"m1": {{Name: "codex", Source: "path"}}}
			if err := c.PutSetting(t.Context(), LaunchersZshrcKey, f.zshrc); err != nil {
				rt.Fatal(err)
			}
		case 2:
			f.zshrc = map[string][]proto.Launcher{"m1": {{Name: "codex", BaseURL: "https://gw.example.com/v1", Source: "zshrc"}}}
			if err := c.PutSetting(t.Context(), LaunchersZshrcKey, f.zshrc); err != nil {
				rt.Fatal(err)
			}
			d.gatewayURLs = map[string]string{
				"source": "https://gw.example.com",
				"other":  "https://gw.example.com/v1/responses",
			}
		case 3:
			f.zshrc = map[string][]proto.Launcher{"m1": {{Name: "codex", BaseURL: "https://gw.example.com/v1", Source: "zshrc"}}}
			if err := c.PutSetting(t.Context(), LaunchersZshrcKey, f.zshrc); err != nil {
				rt.Fatal(err)
			}
			if err := c.PutSetting(t.Context(), ExecChannelsKey, []StoredChannel{
				{Name: "ch-a", BaseURL: "https://gw.example.com/v1", Quota: &proto.ChannelQuota{Source: "source", Provider: "codex"}},
				{Name: "ch-b", BaseURL: "https://gw.example.com", Quota: &proto.ChannelQuota{Source: "other", Provider: "codex"}},
			}); err != nil {
				rt.Fatal(err)
			}
		}
		groups := []LauncherGroup{team}
		if err := c.PutSetting(t.Context(), "assistant.admission", assistantwire.AdmissionSettings{LauncherGroups: groups}); err != nil {
			rt.Fatal(err)
		}
		view := assistantwire.AdmissionView{
			Settings: assistantwire.AdmissionSettings{LauncherGroups: groups},
			Machines: []assistantwire.AdmissionMachineView{{ID: "m1"}},
		}

		claimCalls := 0
		got := c.QuotaConcurrency(t.Context(), view, time.Now(), func(LauncherGroup) int {
			claimCalls++
			return inFlight
		})

		if failing || conflictMode >= 2 {
			if len(got) != 0 {
				rt.Fatalf("failing=%v conflictMode=%d got %+v, want omitted", failing, conflictMode, got)
			}
			if claimCalls != 0 {
				rt.Fatalf("omitted diagnostic sampled claims %d times, want 0", claimCalls)
			}
			return
		}
		if len(got) != 1 {
			rt.Fatalf("conflictMode=%d got %+v, want 1 diagnostic", conflictMode, got)
		}
		wantSuggested := min(capVal, maxConc)
		wantOver := inFlight > wantSuggested
		g := got[0]
		if g.Group != "team" || g.Cap != capVal || g.InFlight != inFlight || g.MaxConcurrency != maxConc || g.SuggestedCap != wantSuggested || g.OverLimit != wantOver {
			rt.Fatalf("diagnostic = %+v, want cap=%d inFlight=%d maxConc=%d suggested=%d over=%v",
				g, capVal, inFlight, maxConc, wantSuggested, wantOver)
		}
	})
}

func TestQuotaConcurrencyMatchesCanonicalProviderAliases(t *testing.T) {
	const pool = `{"id":"shared","provider":"agy","pool_kind":"metered","launchers":["agy"],"max_concurrency":2}`
	c, _, _ := quotaRoutingService(t, quotaDoc("source", "antigravity", pool))
	group := LauncherGroup{
		Name:      "agy-pool",
		Launchers: []string{"agy"},
		Cap:       5,
		QuotaPool: &GatewayQuotaPool{Source: "source", Provider: "antigravity"},
	}
	view := assistantwire.AdmissionView{
		Settings: assistantwire.AdmissionSettings{LauncherGroups: []LauncherGroup{group}},
		Machines: []assistantwire.AdmissionMachineView{{ID: "server"}},
	}
	got := c.QuotaConcurrency(t.Context(), view, time.Now(), func(LauncherGroup) int { return 3 })
	if len(got) != 1 || got[0].SuggestedCap != 2 || !got[0].OverLimit {
		t.Fatalf("canonical provider alias match = %+v, want SuggestedCap 2 OverLimit true", got)
	}
}

func TestQuotaConcurrencySkipsComputersKnownToLackLauncher(t *testing.T) {
	const pool = `{"id":"shared","provider":"codex","pool_kind":"metered","launchers":["gw-codex"],"max_concurrency":2}`
	c, d, f := quotaRoutingService(t, quotaDoc("gw-src", "", pool))
	d.gatewayURLs = map[string]string{"gw-src": "https://gw.example.com/v1"}
	f.devices = []assistantwire.Device{
		{ID: "m1", Name: "m1", Online: true, Reachable: true},
		{ID: "m2", Name: "m2", Online: true, Reachable: true},
	}
	f.zshrc = map[string][]proto.Launcher{
		"m1": {{Name: "gw-codex", BaseURL: "https://gw.example.com/v1", Source: "zshrc"}},
		"m2": {{Name: "claude", Source: "path"}},
	}
	if err := c.PutSetting(t.Context(), LaunchersZshrcKey, f.zshrc); err != nil {
		t.Fatal(err)
	}
	group := LauncherGroup{Name: "gw-team", Launchers: []string{"gw-codex"}, Cap: 4}
	view := assistantwire.AdmissionView{
		Settings: assistantwire.AdmissionSettings{LauncherGroups: []LauncherGroup{group}},
		Machines: []assistantwire.AdmissionMachineView{{ID: "m1"}, {ID: "m2"}},
	}
	// m2 has a complete stored launcher inventory without gw-codex, so m1's gateway binding stands.
	got := c.QuotaConcurrency(t.Context(), view, time.Now(), func(LauncherGroup) int { return 1 })
	if len(got) != 1 || got[0].SuggestedCap != 2 || got[0].OverLimit {
		t.Fatalf("fleet with absent launcher on m2 = %+v, want SuggestedCap 2 OverLimit false", got)
	}

	// Fail-closed: if m2 lacks a stored inventory at all, do not assume gw-codex is absent there.
	view.Machines = append(view.Machines, assistantwire.AdmissionMachineView{ID: "m3"})
	if got := c.QuotaConcurrency(t.Context(), view, time.Now(), func(LauncherGroup) int { return 1 }); len(got) != 0 {
		t.Fatalf("fleet with unknown m3 inventory = %+v, want omitted", got)
	}

	// Fail-closed: if no computer in the view has gw-codex at all, omit the diagnostic.
	view.Machines = []assistantwire.AdmissionMachineView{{ID: "m2"}}
	if got := c.QuotaConcurrency(t.Context(), view, time.Now(), func(LauncherGroup) int { return 1 }); len(got) != 0 {
		t.Fatalf("fleet with launcher absent everywhere = %+v, want omitted", got)
	}
}
