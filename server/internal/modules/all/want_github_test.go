//go:build !persona_without_github && !persona_core_only

package all

import (
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

func init() { wantModules = append(wantModules, "github") }

func TestGitHubMetadataRegistration(t *testing.T) {
	info := githubMetadata{}.Info()
	if info.ID != "github" || info.Origin != "builtin" || info.API != 1 || info.Feature != "module.github" || !info.HotReload || info.HostTarget == nil || info.HostTarget.Kind != "extension" || info.HostTarget.ID != "github" {
		t.Fatalf("GitHub settings target: %+v", info)
	}
	if len(info.HubRoutes)+len(info.MCPTools)+len(info.Settings)+len(info.I18nNamespaces) != 0 {
		t.Fatalf("unexpected GitHub kernel slots: %+v", info)
	}
	for _, p := range builtinext.StandardExtensions(moduleswitch.Set{}) {
		if p.Module == "github" {
			t.Fatal("github bundled standard producer should be retired")
		}
	}
	for _, module := range Builtin() {
		if mInfo := module.Info(); mInfo.ID == "github" && !mInfo.DefaultOff() && mInfo.HostTarget != nil && mInfo.HostTarget.Kind == "extension" && mInfo.HostTarget.ID == "github" {
			return
		}
	}
	t.Fatal("the default-on module switch lost its GitHub extension target")
}
