package moduleslot_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/moduleslot"
	"github.com/nwverse/persona/server/internal/modapi"
)

func TestClaimedProviderMatrix(t *testing.T) {
	installedAt := time.UnixMicro(1766476800123456).UTC()
	available := assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateAvailable}
	disabled := assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateDisabled}
	notConnected := assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateUnavailable, Reason: assistantwire.IntegrationReasonNotConnected}
	runtimeErr := assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateUnavailable, Reason: assistantwire.IntegrationReasonRuntimeError}
	moduleOff := assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateModuleOff}

	matchedProvider := &modapi.InstallationProvider{
		Extension:              "health",
		StorageKey:             "health",
		SpaceID:                "space-1",
		InstallationGeneration: installedAt.UnixMicro(),
	}

	for _, tc := range []struct {
		name          string
		recordEnabled bool
		moduleOn      bool
		status        modapi.InstallationProviderStatus
		inAvail       assistantwire.IntegrationAvailability
		wantOK        bool
		wantLoaded    bool
		wantAvail     assistantwire.IntegrationAvailability
	}{
		{
			name:          "claimed running and active",
			recordEnabled: true,
			moduleOn:      true,
			status:        modapi.InstallationProviderStatus{Authority: string(modapi.ModuleOwnershipClaimed), Matched: true, Enabled: true, Active: true, Provider: matchedProvider},
			inAvail:       available,
			wantOK:        true,
			wantLoaded:    true,
			wantAvail:     available,
		},
		{
			name:          "claimed stopped not active",
			recordEnabled: true,
			moduleOn:      true,
			status:        modapi.InstallationProviderStatus{Authority: string(modapi.ModuleOwnershipClaimed), Matched: true, Enabled: true, Active: false, Provider: matchedProvider},
			inAvail:       available,
			wantOK:        true,
			wantLoaded:    false,
			wantAvail:     notConnected,
		},
		{
			name:          "claimed runtime error preserved",
			recordEnabled: true,
			moduleOn:      true,
			status:        modapi.InstallationProviderStatus{Authority: string(modapi.ModuleOwnershipClaimed), Matched: true, Enabled: true, Active: false, Provider: matchedProvider},
			inAvail:       runtimeErr,
			wantOK:        true,
			wantLoaded:    false,
			wantAvail:     runtimeErr,
		},
		{
			name:          "claimed extension disabled",
			recordEnabled: false,
			moduleOn:      true,
			status:        modapi.InstallationProviderStatus{Authority: string(modapi.ModuleOwnershipClaimed), Matched: true, Enabled: false, Active: false, Provider: matchedProvider},
			inAvail:       disabled,
			wantOK:        true,
			wantLoaded:    false,
			wantAvail:     disabled,
		},
		{
			name:          "claimed required contribution disabled",
			recordEnabled: true,
			moduleOn:      true,
			status:        modapi.InstallationProviderStatus{Authority: string(modapi.ModuleOwnershipClaimed), Matched: true, Enabled: false, Active: false, Provider: matchedProvider},
			inAvail:       available,
			wantOK:        true,
			wantLoaded:    false,
			wantAvail:     disabled,
		},
		{
			name:          "claimed module switch off with stale active status",
			recordEnabled: true,
			moduleOn:      false,
			status:        modapi.InstallationProviderStatus{Authority: string(modapi.ModuleOwnershipClaimed), Matched: true, Enabled: true, Active: true, Provider: matchedProvider},
			inAvail:       available,
			wantOK:        true,
			wantLoaded:    false,
			wantAvail:     moduleOff,
		},
		{
			name:          "claimed extension disabled with stale active status",
			recordEnabled: false,
			moduleOn:      true,
			status:        modapi.InstallationProviderStatus{Authority: string(modapi.ModuleOwnershipClaimed), Matched: true, Enabled: true, Active: true, Provider: matchedProvider},
			inAvail:       available,
			wantOK:        true,
			wantLoaded:    false,
			wantAvail:     disabled,
		},
		{
			name:          "claimed module switch off",
			recordEnabled: true,
			moduleOn:      false,
			status:        modapi.InstallationProviderStatus{Authority: string(modapi.ModuleOwnershipClaimed), Matched: true, Enabled: false, Active: false, Provider: matchedProvider},
			inAvail:       available,
			wantOK:        true,
			wantLoaded:    false,
			wantAvail:     moduleOff,
		},
		{
			name:          "unclaimed legacy rejected",
			recordEnabled: true,
			moduleOn:      true,
			status:        modapi.InstallationProviderStatus{Authority: string(modapi.ModuleOwnershipLegacy), Matched: false},
			inAvail:       available,
			wantOK:        false,
			wantAvail:     available,
		},
		{
			name:          "frozen rejected",
			recordEnabled: true,
			moduleOn:      true,
			status:        modapi.InstallationProviderStatus{Authority: string(modapi.ModuleOwnershipFrozen), Matched: false},
			inAvail:       available,
			wantOK:        false,
			wantAvail:     available,
		},
		{
			name:          "unmatched target rejected",
			recordEnabled: true,
			moduleOn:      true,
			status:        modapi.InstallationProviderStatus{Authority: string(modapi.ModuleOwnershipClaimed), Matched: false, Provider: matchedProvider},
			inAvail:       available,
			wantOK:        false,
			wantAvail:     available,
		},
		{
			name:          "stale installation generation rejected",
			recordEnabled: true,
			moduleOn:      true,
			status: modapi.InstallationProviderStatus{
				Authority: string(modapi.ModuleOwnershipClaimed), Matched: true, Enabled: true, Active: true,
				Provider: &modapi.InstallationProvider{Extension: "health", StorageKey: "health", InstallationGeneration: installedAt.UnixMicro() - 1},
			},
			inAvail:   available,
			wantOK:    false,
			wantAvail: available,
		},
		{
			name:          "wrong storage key rejected",
			recordEnabled: true,
			moduleOn:      true,
			status: modapi.InstallationProviderStatus{
				Authority: string(modapi.ModuleOwnershipClaimed), Matched: true, Enabled: true, Active: true,
				Provider: &modapi.InstallationProvider{Extension: "health", StorageKey: "other", InstallationGeneration: installedAt.UnixMicro()},
			},
			inAvail:   available,
			wantOK:    false,
			wantAvail: available,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotProvider, gotAvail, ok := moduleslot.ClaimedProvider("health", "health", installedAt, tc.recordEnabled, tc.moduleOn, tc.status, tc.inAvail)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (provider=%+v avail=%+v)", ok, tc.wantOK, gotProvider, gotAvail)
			}
			if gotAvail != tc.wantAvail {
				t.Fatalf("availability = %+v, want %+v", gotAvail, tc.wantAvail)
			}
			if !tc.wantOK {
				if gotProvider != (assistantwire.IntegrationModuleProvider{}) {
					t.Fatalf("rejected provider must be zero, got %+v", gotProvider)
				}
				return
			}
			wantProvider := assistantwire.IntegrationModuleProvider{Module: "health", Official: true, Loaded: tc.wantLoaded}
			if gotProvider != wantProvider {
				t.Fatalf("provider = %+v, want %+v", gotProvider, wantProvider)
			}
		})
	}
}

func TestHotAliasProviderReadiness(t *testing.T) {
	available := assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateAvailable}
	disabled := assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateDisabled}
	notConnected := assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateUnavailable, Reason: assistantwire.IntegrationReasonNotConnected}

	p, a := moduleslot.HotAliasProvider("briefing", true, false, available)
	if !p.Official || !p.HotAlias || p.Loaded || p.Module != "briefing" || a != notConnected {
		t.Fatalf("enabled not-active = (%+v, %+v)", p, a)
	}
	p, a = moduleslot.HotAliasProvider("briefing", true, true, available)
	if !p.Official || !p.HotAlias || !p.Loaded || a != available {
		t.Fatalf("enabled active = (%+v, %+v)", p, a)
	}
	p, a = moduleslot.HotAliasProvider("briefing", false, false, disabled)
	if !p.Official || !p.HotAlias || p.Loaded || a != disabled {
		t.Fatalf("disabled = (%+v, %+v)", p, a)
	}
}

func TestDeclaredProvider(t *testing.T) {
	if got := moduleslot.DeclaredProvider("volc"); got != (assistantwire.IntegrationModuleProvider{Module: "volc"}) {
		t.Fatalf("DeclaredProvider(volc) = %+v", got)
	}
	for _, id := range []string{"health", "unknown"} {
		if got := moduleslot.DeclaredProvider(id); got != (assistantwire.IntegrationModuleProvider{}) {
			t.Fatalf("DeclaredProvider(%q) = %+v, want zero", id, got)
		}
	}
}

func TestInstalledProviderModule(t *testing.T) {
	if m, ok := moduleslot.InstalledProviderModule("imessage"); !ok || m.ID != "imessage" || len(m.Contributions) != 1 || m.Contributions[0] != "connectors/imessage" {
		t.Fatalf("InstalledProviderModule(imessage) = (%+v, %v)", m, ok)
	}

	// Register a retired built-in provider contract like modules/all does, and restore afterward.
	saved := make(map[string]extension.RetiredBuiltin)
	for _, id := range extension.RetiredBuiltinIDs() {
		manifest, _ := extension.RetiredBuiltinManifest(id)
		evidence, _ := extension.RetiredBuiltinEvidence(id)
		entry := extension.NewRetiredBuiltin(manifest, evidence...)
		if contribs, ok := extension.RetiredModuleContributions(id); ok {
			entry = entry.WithModuleContributions(contribs...)
		}
		saved[id] = entry
	}
	t.Cleanup(func() { extension.SetRetiredBuiltins(saved, nil) })

	extension.SetRetiredBuiltins(map[string]extension.RetiredBuiltin{
		"github": extension.NewRetiredBuiltin(json.RawMessage(`{"id":"github"}`)).WithModuleContributions("connectors/github"),
		"plain":  extension.NewRetiredBuiltin(json.RawMessage(`{"id":"plain"}`)),
	}, nil)

	m, ok := moduleslot.InstalledProviderModule("github")
	if !ok || m.ID != "github" || m.RequiresHTTP || len(m.Contributions) != 1 || m.Contributions[0] != "connectors/github" {
		t.Fatalf("InstalledProviderModule(github) = (%+v, %v)", m, ok)
	}
	withConnector := &extension.Manifest{
		ID:          "github",
		Contributes: map[string]json.RawMessage{"connectors": json.RawMessage(`[{"id":"github","name":"GitHub","capabilities":["status"]}]`)},
	}
	withoutConnector := &extension.Manifest{ID: "github", Contributes: map[string]json.RawMessage{}}
	if !moduleslot.ProvidesModule(m, withConnector) || moduleslot.ProvidesModule(m, withoutConnector) {
		t.Fatalf("ProvidesModule(github) did not gate on connectors/github")
	}
	for _, id := range []string{"", "unknown", "health", "plain"} {
		if got, ok := moduleslot.InstalledProviderModule(id); ok || got.ID != "" {
			t.Fatalf("InstalledProviderModule(%q) = (%+v, %v), want zero/false", id, got, ok)
		}
	}
}
