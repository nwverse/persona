//go:build !persona_without_imessage && !persona_core_only

package all

import (
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

func init() { wantModules = append(wantModules, "imessage") }

func TestIMessageMetadataRegistration(t *testing.T) {
	info := (messagesMetadata{}).Info()
	if info.ID != "imessage" || info.Origin != "builtin" || info.API != 1 || info.Feature != "module.imessage" ||
		info.HostTarget == nil || info.HostTarget.Kind != "extension" || info.HostTarget.ID != "imessage" ||
		len(info.HubRoutes)+len(info.MCPTools)+len(info.Settings)+len(info.I18nNamespaces) != 0 {
		t.Fatalf("unexpected Messages host registration: %+v", info)
	}
	for _, desc := range builtinext.StandardExtensions(moduleswitch.Set{}) {
		if desc.Module == "imessage" {
			t.Fatal("imessage bundled standard producer should be retired")
		}
	}
	for _, module := range Builtin() {
		if mInfo := module.Info(); mInfo.ID == "imessage" && !mInfo.DefaultOff() &&
			mInfo.HostTarget != nil && mInfo.HostTarget.Kind == "extension" && mInfo.HostTarget.ID == "imessage" {
			return
		}
	}
	t.Fatal("the default-on module switch lost its Messages extension target")
}
