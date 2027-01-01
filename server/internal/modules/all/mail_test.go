package all

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

func TestMailMetadataFollowsBuildTags(t *testing.T) {
	want := slices.Contains(wantModules, "mail")
	for _, program := range builtinext.StandardExtensions(moduleswitch.Set{}) {
		if program.Module == "mail" {
			t.Fatal("mail bundled standard producer should be retired")
		}
	}
	if builtinext.ProgramOff(moduleswitch.Off("mail"), "mail") {
		t.Fatal("retired mail program unexpectedly reported by ProgramOff")
	}
	found := false
	for _, module := range modules {
		info := module.Info()
		if info.ID != "mail" {
			continue
		}
		found = true
		if info.API != 1 || info.Origin != "builtin" || len(info.HubRoutes)+len(info.MCPTools)+len(info.Settings)+len(info.I18nNamespaces) != 0 {
			t.Fatalf("unexpected Mail kernel slots or identity: %+v", info)
		}
		if info.Feature != "module.mail" || info.HotReload || info.HostTarget == nil || info.HostTarget.Kind != "service" || info.HostTarget.ID != "mail" {
			t.Fatalf("changed Mail settings: %+v", info)
		}
	}
	if found != want {
		t.Fatalf("Mail metadata present: %t, want %t", found, want)
	}
}
