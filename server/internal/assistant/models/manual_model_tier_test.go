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

const manualTestMachine = "server"

// manualTierService stores a two-candidate tier: example-primary carries one saved model row while the node list
// omits that id, and example-backup is listed and healthy.
func manualTierService(t *testing.T, primaryModels []proto.ProviderModel) *Component {
	t.Helper()
	s, f, _ := modelService(t)
	f.launcherList = []proto.Launcher{
		{Name: "example-primary", Agent: "claude", Model: "example-manual-a"},
		{Name: "example-backup", Agent: "claude", Model: "example-backup-a"},
	}
	f.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
		return proto.LauncherModels{Agent: "claude", Models: []proto.AgentModel{
			{ID: "example-node-a"},
			{ID: "example-backup-a"},
		}}, nil
	})
	putLaunchers(t, s,
		StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{
				Name:   "example-primary",
				Agent:  "claude",
				Model:  "example-manual-a",
				Models: primaryModels,
			},
			GatewayCatalog: gatewayCatalogForTest("example-node-a"),
		},
		StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{
				Name:  "example-backup",
				Agent: "claude",
				Model: "example-backup-a",
			},
			GatewayCatalog: gatewayCatalogForTest("example-backup-a"),
		},
	)
	return s
}

func manualTierProfile() *ModelProfile {
	return &ModelProfile{ID: "example-profile", Tiers: map[string]ModelTier{
		"core": {Candidates: []TierCandidate{
			{Launcher: "example-primary", Model: "example-manual-a"},
			{Launcher: "example-backup", Model: "example-backup-a"},
		}},
	}}
}

// Old code (base main): the exact manual id is still called unlisted and the tier skips it to the backup, so this
// test fails there and passes only with the narrow tier exception.
func TestTierCandidateAcceptsManualSavedModel(t *testing.T) {
	s := manualTierService(t, []proto.ProviderModel{
		{ID: "example-manual-a", Manual: true},
	})
	pick, err := s.PickTierCandidate(context.Background(), "core", TierFacts{
		Machine: manualTestMachine, Profile: manualTierProfile(),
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

// Old code: a plain saved row absent from the catalog is rejected; this test passes on base and must stay green.
func TestTierCandidateStillSkipsNonManualModel(t *testing.T) {
	s := manualTierService(t, []proto.ProviderModel{
		{ID: "example-manual-a", Manual: false},
	})
	pick, err := s.PickTierCandidate(context.Background(), "core", TierFacts{
		Machine: manualTestMachine, Profile: manualTierProfile(),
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

// Old code: catalogChoice is true and a single unlisted candidate is refused. With the exception it is accepted.
func TestSingleManualCandidatePassesCatalogChoice(t *testing.T) {
	s := manualTierService(t, []proto.ProviderModel{
		{ID: "example-manual-a", Manual: true},
	})
	profile := &ModelProfile{ID: "example-single", Tiers: map[string]ModelTier{
		"core": {Launcher: "example-primary", Model: "example-manual-a"},
	}}
	pick, err := s.PickTierCandidate(context.Background(), "core", TierFacts{
		Machine: manualTestMachine, Profile: profile,
	})
	if err != nil {
		t.Fatalf("single manual candidate was refused: %v", err)
	}
	if pick.Tier.Model != "example-manual-a" {
		t.Fatalf("picked model = %q; want example-manual-a", pick.Tier.Model)
	}
}

// manualExceptionService stores one launcher and answers the node model list with nodeIDs.
func manualExceptionService(t *testing.T, l StoredLauncher, nodeIDs ...string) *Component {
	t.Helper()
	s, f, _ := modelService(t)
	nodeModels := make([]proto.AgentModel, 0, len(nodeIDs))
	for _, id := range nodeIDs {
		nodeModels = append(nodeModels, proto.AgentModel{ID: id})
	}
	f.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
		return proto.LauncherModels{Agent: l.AgentType(), Models: nodeModels}, nil
	})
	putLaunchers(t, s, l)
	return s
}

func manualExceptionLauncher(id string) StoredLauncher {
	return StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{
			Name:   "example-primary",
			Agent:  "claude",
			Model:  id,
			Models: []proto.ProviderModel{{ID: id, Manual: true}},
		},
		GatewayCatalog: gatewayCatalogForTest("example-node-a"),
	}
}

// Every counterexample must keep the base behavior: no manual exception, so the candidate stays unlisted. Each
// subtest comment states the expectation on old code (the shared predicate and catalog resolution are unchanged).
func TestManualTierExceptionRejectsCounterexamples(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name  string
		asked string
		makeL func() StoredLauncher
	}{
		{
			// Old code: the prefixed spelling is not the saved short id and the catalog lacks it, so it is unlisted.
			name:  "routed prefix is not folded to the manual short name",
			asked: "vendor/example-manual-a",
			makeL: func() StoredLauncher { return manualExceptionLauncher("example-manual-a") },
		},
		{
			// Old code: the [1m] spelling is folded only for catalog-allowed rows; the catalog omits it, so refused.
			name:  "one-million suffix is not accepted as the manual row",
			asked: "example-manual-a[1m]",
			makeL: func() StoredLauncher { return manualExceptionLauncher("example-manual-a") },
		},
		{
			// Old code: "opus" is a built-in Claude alias and the catalog does not list it; still unlisted.
			name:  "manual row named as a built-in alias",
			asked: "opus",
			makeL: func() StoredLauncher { return manualExceptionLauncher("opus") },
		},
		{
			// Old code: a family alias is not a concrete model id; still unlisted.
			name:  "family alias is not accepted",
			asked: "family:claude",
			makeL: func() StoredLauncher { return manualExceptionLauncher("family:claude") },
		},
		{
			// Old code: non-chat ids are filtered out of gateway catalog matching; still unlisted.
			name:  "non-chat model is not accepted",
			asked: "text-embedding-3-large",
			makeL: func() StoredLauncher { return manualExceptionLauncher("text-embedding-3-large") },
		},
		{
			// Old code: a suffix-only spelling has no base id; still unlisted.
			name:  "suffix-only spelling is not accepted",
			asked: "[1m]",
			makeL: func() StoredLauncher { return manualExceptionLauncher("example-manual-a") },
		},
		{
			// Old code: a local launcher scoped to another computer is not registered on "server", so its name is
			// treated as the computer's own and the manual exception does not apply.
			name:  "same-name launcher on another machine is not registered here",
			asked: "example-manual-a",
			makeL: func() StoredLauncher {
				l := manualExceptionLauncher("example-manual-a")
				l.Local = true
				l.Share = ShareSelected
				l.ScopeMachines = []string{"other-machine"}
				return l
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := manualExceptionService(t, tc.makeL(), "example-node-a")
			_, unlisted := s.UnlistedGatewayCandidate(ctx, manualTestMachine, "example-primary", tc.asked)
			if !unlisted {
				t.Fatalf("asked %q must stay unlisted without a verbatim registered manual row", tc.asked)
			}
		})
	}

	// The shared catalog predicate itself keeps its old meaning: a manual row absent from the catalog is still
	// "unlisted" there; the exception lives only in tier selection. Passes on old and new code.
	t.Run("shared gateway predicate is unchanged", func(t *testing.T) {
		l := manualExceptionLauncher("example-manual-a")
		if _, unlisted := UnlistedGatewayModel(l, "example-manual-a"); !unlisted {
			t.Fatal("UnlistedGatewayModel must not exempt manual rows; the exception is tier-only")
		}
	})
}

// The save step OR-merges the marker from the stored row, so an update body that omits it (or sends the same id
// without manual=true) does not clear provenance (models_launchers_save.go applyProvider). Passes on old and new code.
func TestManualModelMarkerSurvivesLauncherSave(t *testing.T) {
	stored := StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{
			Name: "example-launcher",
			Models: []proto.ProviderModel{
				{ID: "example-manual-a", Manual: true},
			},
		},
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
// catalog reconciliation still appends a manual row the fresh catalog omits. Passes on old and new code.
func TestManualModelMarkerSurvivesCatalogRefresh(t *testing.T) {
	s, _ := scopeService(t)
	created := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	l := StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{
			Name:  "example-launcher",
			Kind:  "launcher",
			Agent: "claude",
			Model: "example-manual-a",
			Models: []proto.ProviderModel{
				{ID: "example-manual-a", Manual: true},
			},
		},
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
