package models

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyProfileQuotaSource(t *testing.T) {
	for _, row := range []struct {
		name, scope, want string
	}{
		{"agy", "", "runtime:agy"},
		{"agy@work", "agy-profile:work", "agy-profile:work"},
		{"agy@home", "agy-profile:home", "agy-profile:home"},
		{"agy@work", "agy-profile:home", ""},
		{"agy@work", "", ""},
		{"agy", "agy-profile:work", ""},
		{"agy-wrapper", "", proto.AgyLauncherUsageSource("agy-wrapper")},
	} {
		if got := localQuotaSource("antigravity", proto.Launcher{Name: row.name, QuotaScope: row.scope}); got != row.want {
			t.Errorf("%s %s got %q, want %q", row.name, row.scope, got, row.want)
		}
	}
}

func TestAgyProfileShownWithoutExternalLauncherOptIn(t *testing.T) {
	profile := proto.Launcher{Name: "agy@work", Agent: "agy", Source: proto.AgyProfileSource,
		ProfileID: "work", QuotaScope: proto.AgyProfileUsageSource("work")}
	if classifyDiscoveredEntry(profile) != entryClassCore || !StartableLauncher(profile) {
		t.Fatalf("registered native profile was treated as an external launcher")
	}
	profile.QuotaScope = proto.AgyProfileUsageSource("other")
	if classifyDiscoveredEntry(profile) == entryClassCore {
		t.Fatalf("inconsistent profile bypassed external opt-in")
	}
}

func TestAgyProfile429CoolsOnlyItsModel(t *testing.T) {
	session := proto.Session{Launcher: "agy@work", Model: "gemini-pro"}
	health := LauncherHealth{Launcher: session.Launcher, Kind: ErrKindUsageLimit, LimitModels: sessionLimitModels(session, "")}
	if !health.AgyQuota() {
		t.Fatal("profile quota classified as an account-wide limit")
	}
	if _, blocked := health.AgyModelQuota(session.Model); !blocked {
		t.Fatal("limited model is selectable")
	}
	if _, blocked := health.AgyModelQuota("gemini-flash"); blocked {
		t.Fatal("sibling model was blocked")
	}
}

func TestAgyScheduleUsesHeadroomThenConcurrencyThenPriority(t *testing.T) {
	full := candidateHeadroom{Known: true, H: 0.3}
	low := candidateHeadroom{Known: true, H: 0.1}
	accounts := []agyAccountRank{
		{launcher: "agy@unknown"},
		{launcher: "agy@busy", headroom: full, active: 3},
		{launcher: "agy@low", headroom: low},
		{launcher: "agy@later", headroom: full, active: 2, priority: 2},
		{launcher: "agy@first", headroom: full, active: 2, priority: 1},
	}
	slices.SortFunc(accounts, compareAgyAccounts)
	var names []string
	for _, account := range accounts {
		names = append(names, account.launcher)
	}
	if !slices.Equal(names, []string{"agy@first", "agy@later", "agy@busy", "agy@low", "agy@unknown"}) {
		t.Fatalf("dispatch order: %v", names)
	}
}
