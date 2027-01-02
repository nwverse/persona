package models

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestReceptionPurpose(t *testing.T) {
	const id = assistantwire.PurposeReception
	for _, p := range ModelPurposes {
		if p.ID != id {
			continue
		}
		if p.Parent != "kb" || p.Kind != "api" || !OwnModelRecord(id) {
			t.Errorf("the front lane's model use is %+v, want one of Processing's with a record of its own", p)
		}
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			shown := p.Localized(lang)
			if shown.Name == "" || shown.Description == "" || strings.Contains(shown.Name+shown.Description, "assistant_reception") {
				t.Errorf("%s: shown as %q, %q", lang, shown.Name, shown.Description)
			}
		}
		return
	}
	t.Errorf("%s is no model use", id)
}
