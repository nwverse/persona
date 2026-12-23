package externalreview

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/modapi"
)

func TestModuleManifest(t *testing.T) {
	info := (Module{}).Info()
	if info.ID != "external-review" || info.API != modapi.API || info.Origin != modapi.OriginBuiltin ||
		info.Default != modapi.DefaultOff || !info.DefaultOff() || info.HotReload ||
		info.Feature != "module.external-review" || info.Title != "External reviews" ||
		!slices.Equal(info.Categories, []string{"apps"}) || info.Tier != modapi.TierFeatured {
		t.Fatalf("unexpected manifest: %+v", info)
	}
	if !slices.Contains(modapi.OptInModules(), info.ID) {
		t.Fatalf("external-review missing from modapi.OptInModules(): %v", modapi.OptInModules())
	}
}
