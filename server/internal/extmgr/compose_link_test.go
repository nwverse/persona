package extmgr

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
)

func TestComposeLinkNeedsItsOwnQuickPrompt(t *testing.T) {
	m := &extension.Manifest{Contributes: map[string]json.RawMessage{
		"prompts": json.RawMessage(`[
			{"id":"today","kind":"quick","title":"Today","text":"What happened today?"},
			{"id":"plan","kind":"instructions","file":"plan.md"}
		]`),
	}}
	page := extension.UIItem{ID: "page", Placement: "extension_page"}
	for _, ok := range []string{
		"persona://compose?prompt=today&text=What%20happened%20today%3F",
		"jarvis://compose/?prompt=today&text=What%20happened%20today%3F",
	} {
		if err := checkOpenURL("example", m, page, "", ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"persona://compose?prompt=missing&text=What%20happened%20today%3F",
		"persona://compose?prompt=plan&text=plan",
		"persona://compose?prompt=another-extension-prompt&text=What%20happened%20today%3F",
		"persona://compose?prompt=today&text=Something%20else",
		"persona://compose?prompt=today&prompt=plan&text=What%20happened%20today%3F",
	} {
		if err := checkOpenURL("example", m, page, "", bad); err == nil {
			t.Errorf("%s: allowed", bad)
		}
	}
	if err := checkOpenURL("example", nil, page, "", "persona://compose?prompt=today&text=What%20happened%20today%3F"); err == nil {
		t.Error("a compose link without a manifest was allowed")
	}
	if err := checkOpenURL("example", m, page, "", "https://example.com"); err != nil {
		t.Errorf("https: %v", err)
	}
}
