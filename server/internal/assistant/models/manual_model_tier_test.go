package models

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// All ids here are fabricated fixtures; no real provider or model name is used.

func manualTierService(t *testing.T, primaryModels []proto.ProviderModel) (*Component, *serviceHost) {
	t.Helper()
	s, f, _ := modelService(t)
	f.launcherList = []proto.Launcher{
		{Name: "example-primary", Agent: "claude", Model: "example-manual-a"},
		{Name: "example-backup", Agent: "claude", Model: "example-backup-a"},
	}
	// The node's own model list is known but omits the hand-typed id, as a changed upstream catalog would.
	f.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
		return proto.LauncherModels{Agent: "claude", Models: []proto.AgentModel{
			{ID: "example-node-a"},
			{ID: "example-backup-a"},
		}}, nil
	})
	putLaunchers(t, s,
		StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{
				Name: "example-primary", Agent: "claude", Model: "example-manual-a",
			},
			Models:         primaryModels,
			GatewayCatalog: gatewayCatalogForTest("example-node-a"),
		},
		StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{
				Name: "example-backup", Agent: "claude", Model: "example-backup-a",
			},
			GatewayCatalog: gatewayCatalogForTest("example-backup-a"),
		},
	)
	return s, f
}

func manualTierProfile() *ModelProfile {
	return &ModelProfile{ID: "example-profile", Tiers: map[string]ModelTier{
		"core": {Candidates: []TierCandidate{
			{Launcher: "example-primary", Model: "example-manual-a"},
			{Launcher: "example-backup", Model: "example-backup-a"},
		}},
	}}
}

func TestManualSavedModelIsNotUnlisted(t *testing.T) {
	l := StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{Name: "example-launcher"},
		Models: []proto.ProviderModel{
			{ID: "example-manual-a", Manual: true},
			{ID: "example-plain-a"},
		},
		GatewayCatalog: gatewayCatalogForTest("example-catalog-a"),
	}

	if _, unlisted := UnlistedGatewayModel(l, "example-manual-a"); unlisted {
		t.Fatal("a hand-typed saved row must not be reported as withdrawn")
	}
	for _, id := range []string{"example-plain-a", "example-missing-a"} {
		if _, unlisted := UnlistedGatewayModel(l, id); !unlisted {
			t.Fatalf("model %q absent from the catalog must still be reported unlisted", id)
		}
	}
}

func TestResolveLauncherModelAcceptsManualSavedRow(t *testing.T) {
	s, _ := manualTierService(t, []proto.ProviderModel{
		{ID: "example-manual-a", Manual: true},
	})
	got, ok := s.ResolveLauncherModel(context.Background(), "server", "example-primary", "example-manual-a")
	if !ok || got != "example-manual-a" {
		t.Fatalf("ResolveLauncherModel = %q, %v; want the saved manual id offered", got, ok)
	}

	// The same id without the manual marker is not offered by the known upstream list.
	plain, _ := manualTierService(t, []proto.ProviderModel{
		{ID: "example-manual-a", Manual: false},
	})
	if _, ok := plain.ResolveLauncherModel(context.Background(), "server", "example-primary", "example-manual-a"); ok {
		t.Fatal("a plain saved row absent from the upstream list must not resolve as offered")
	}
}

func TestTierCandidateAcceptsManualSavedModel(t *testing.T) {
	s, _ := manualTierService(t, []proto.ProviderModel{
		{ID: "example-manual-a", Manual: true},
	})
	pick, err := s.PickTierCandidate(context.Background(), "core", TierFacts{
		Machine: "server", Profile: manualTierProfile(),
	})
	if err != nil {
		t.Fatalf("manual candidate was refused: %v", err)
	}
	if pick.Candidate != 0 || pick.Tier.Launcher != "example-primary" || pick.Tier.Model != "example-manual-a" {
		t.Fatalf("pick = candidate %d %s/%s; want example-primary/example-manual-a",
			pick.Candidate, pick.Tier.Launcher, pick.Tier.Model)
	}
	check := pick.Checks[0]
	if check.ModelRejected || !check.Available {
		t.Fatalf("manual candidate check = %+v; want available and not model-rejected", check)
	}
}

func TestTierCandidateStillSkipsNonManualModel(t *testing.T) {
	s, _ := manualTierService(t, []proto.ProviderModel{
		{ID: "example-manual-a", Manual: false},
	})
	pick, err := s.PickTierCandidate(context.Background(), "core", TierFacts{
		Machine: "server", Profile: manualTierProfile(),
	})
	if err != nil {
		t.Fatalf("the healthy backup candidate should be picked: %v", err)
	}
	if pick.Candidate != 1 || pick.Tier.Launcher != "example-backup" {
		t.Fatalf("pick = candidate %d %s; want the backup", pick.Candidate, pick.Tier.Launcher)
	}
	if !pick.Checks[0].ModelRejected || pick.Checks[0].Available {
		t.Fatalf("plain absent row check = %+v; want model rejected", pick.Checks[0])
	}
}

func TestSingleManualCandidatePassesCatalogChoice(t *testing.T) {
	s, _ := manualTierService(t, []proto.ProviderModel{
		{ID: "example-manual-a", Manual: true},
	})
	profile := &ModelProfile{ID: "example-single", Tiers: map[string]ModelTier{
		"core": {Launcher: "example-primary", Model: "example-manual-a"},
	}}
	pick, err := s.PickTierCandidate(context.Background(), "core", TierFacts{
		Machine: "server", Profile: profile,
	})
	if err != nil {
		t.Fatalf("single manual candidate was refused: %v", err)
	}
	if pick.Tier.Model != "example-manual-a" {
		t.Fatalf("picked model = %q; want example-manual-a", pick.Tier.Model)
	}
}

// The save step OR-merges the marker from the stored row, so an update body that omits it (or sends the same id
// without manual=true) does not clear provenance (models_launchers_save.go applyProvider).
func TestManualModelMarkerSurvivesLauncherSave(t *testing.T) {
	stored := StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{Name: "example-launcher"},
		Models:          []proto.ProviderModel{{ID: "example-manual-a", Manual: true}},
	}
	incoming := []proto.ProviderModel{{ID: "example-manual-a"}}
	in := LauncherInput{Models: &incoming}
	in.applyProvider(&stored)
	if len(stored.Models) != 1 || !stored.Models[0].Manual {
		t.Fatalf("marker lost on an update omitting manual: %+v", stored.Models)
	}

	// A newly typed row carrying the marker is stored as-is.
	newRow := []proto.ProviderModel{{ID: "example-manual-b", Manual: true}}
	fresh := StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "example-launcher"}}
	LauncherInput{Models: &newRow}.applyProvider(&fresh)
	if len(fresh.Models) != 1 || !fresh.Models[0].Manual {
		t.Fatalf("manual marker not stored: %+v", fresh.Models)
	}

	// The marker crosses the JSON wire format used by the save body and the stored setting.
	raw, err := json.Marshal(stored.Models[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"manual":true`) {
		t.Fatalf("manual marker missing from stored JSON: %s", raw)
	}
}

// A gateway discovery refresh replaces only GatewayCatalog; the saved model list (and its marker) is untouched, and
// catalog reconciliation still appends a manual row the fresh catalog omits.
func TestManualModelMarkerSurvivesCatalogRefresh(t *testing.T) {
	s, _ := scopeService(t)
	created := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	l := StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{
			Name: "example-launcher", Kind: "launcher", Agent: "claude", Model: "example-manual-a",
		},
		Models:  []proto.ProviderModel{{ID: "example-manual-a", Manual: true}},
		Created: created,
		Updated: created,
	}
	putLaunchers(t, s, l)
	fetched := s.StoredLaunchers(context.Background())[0]
	if !s.saveGatewayCatalog(context.Background(), fetched, &gatewayModelCatalog{
		Models:   []proto.ProviderModel{{ID: "example-catalog-a"}},
		SyncedAt: time.Now().UTC(),
	}) {
		t.Fatal("saveGatewayCatalog failed")
	}

	got := s.StoredLaunchers(context.Background())[0]
	if len(got.Models) != 1 || got.Models[0].ID != "example-manual-a" || !got.Models[0].Manual {
		t.Fatalf("manual row lost after catalog refresh: %+v", got.Models)
	}
	if got.GatewayCatalog == nil || len(got.GatewayCatalog.Models) != 1 {
		t.Fatalf("catalog was not refreshed: %+v", got.GatewayCatalog)
	}

	rows, _ := reconcileGatewayCatalog(got, nil)
	if !slices.ContainsFunc(rows, func(m proto.ProviderModel) bool { return m.ID == "example-manual-a" }) {
		t.Fatalf("reconciled catalog rows dropped the manual entry: %+v", rows)
	}
}
