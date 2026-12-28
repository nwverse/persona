package models

import (
	"context"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestGatewayCatalogOffers(t *testing.T) {
	l := StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
		Name: "example-gateway", BaseURL: "https://gateway.example.test/deployment", Model: "former-default",
		Models: []proto.ProviderModel{{ID: "former-model"}, {ID: "typed-model", Manual: true}},
	}, GatewayCatalog: &gatewayModelCatalog{Models: []proto.ProviderModel{{ID: "new-model"}}}}
	if !canSyncGatewayModels(l) {
		t.Fatal("the saved gateway should support discovery")
	}
	for _, id := range []string{"new-model", "former-default", "typed-model"} {
		if !providerOffers(l, id) {
			t.Errorf("expected %s to stay offered", id)
		}
	}
	if providerOffers(l, "former-model") {
		t.Error("a retired model was still offered to automatic candidates")
	}
	rows, unlisted := reconcileGatewayCatalog(l, []string{"former-model"})
	if len(rows) != 4 || !slices.Equal(unlisted, []string{"former-default", "former-model"}) {
		t.Fatalf("active bindings were lost: %v, %v", rows, unlisted)
	}
	l.ChannelAlias = "channel-owned"
	if canSyncGatewayModels(l) {
		t.Error("channel aliases use their channel's own catalog refresh")
	}
	l.ChannelAlias, l.BaseURL = "", ""
	if canSyncGatewayModels(l) {
		t.Error("a launcher without a gateway should not attempt discovery")
	}
}

func TestAPIConfigResolvesGatewayCatalogCapabilities(t *testing.T) {
	s, _, st := modelService(t)
	ctx := context.Background()
	noImage := false
	saved := []StoredLauncher{{
		ManagedLauncher: proto.ManagedLauncher{
			Name:    "gw-cap",
			Kind:    "api",
			API:     "messages",
			BaseURL: "https://gateway.example.test/v1",
			Model:   "saved-only",
			Models: []proto.ProviderModel{
				{ID: "saved-only", Efforts: []string{"medium", "high"}},
				{ID: "edited-model", Efforts: []string{"high"}, Manual: true},
			},
		},
		GatewayCatalog: &gatewayModelCatalog{
			Models: []proto.ProviderModel{
				{ID: "live-model", Efforts: []string{"low", "medium", "high"}, MaxOutputTokens: 16384, ImageInput: &noImage},
				{ID: "live-no-effort", NoEffort: true},
				{ID: "edited-model", Efforts: []string{"low", "medium"}},
			},
		},
	}}
	if err := st.PutSetting(ctx, LaunchersManagedKey, persistedLaunchers(saved)); err != nil {
		t.Fatal(err)
	}

	cfg, err := s.apiConfig(ctx, assistantwire.ModelBinding{Provider: "launcher.gw-cap", Model: "live-model"}, false)
	if err != nil {
		t.Fatalf("apiConfig(live-model): %v", err)
	}
	if !slices.Equal(cfg.ModelEfforts, []string{"low", "medium", "high"}) || cfg.ModelNoEffort || cfg.ModelMaxOutputTokens != 16384 || !cfg.ModelNoImageInput {
		t.Fatalf("live-model config = %+v, want efforts=[low medium high] maxOut=16384 noImage=true", cfg)
	}

	noEffortCfg, err := s.apiConfig(ctx, assistantwire.ModelBinding{Provider: "launcher.gw-cap", Model: "live-no-effort"}, false)
	if err != nil {
		t.Fatalf("apiConfig(live-no-effort): %v", err)
	}
	if !noEffortCfg.ModelNoEffort || len(noEffortCfg.ModelEfforts) != 0 {
		t.Fatalf("live-no-effort config = %+v, want ModelNoEffort=true", noEffortCfg)
	}

	savedOnlyCfg, err := s.apiConfig(ctx, assistantwire.ModelBinding{Provider: "launcher.gw-cap", Model: "saved-only"}, false)
	if err != nil {
		t.Fatalf("apiConfig(saved-only): %v", err)
	}
	if !slices.Equal(savedOnlyCfg.ModelEfforts, []string{"medium", "high"}) {
		t.Fatalf("saved-only config = %+v, want efforts=[medium high]", savedOnlyCfg)
	}

	editedCfg, err := s.apiConfig(ctx, assistantwire.ModelBinding{Provider: "launcher.gw-cap", Model: "edited-model"}, false)
	if err != nil {
		t.Fatalf("apiConfig(edited-model): %v", err)
	}
	if !slices.Equal(editedCfg.ModelEfforts, []string{"high"}) {
		t.Fatalf("edited-model config = %+v, want manual efforts=[high]", editedCfg)
	}
}
