package extension

import (
	"encoding/json"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"testing"
)

func TestPreviewManifestAdmission(t *testing.T) {
	check := func(c ConnectorItem) error {
		raw, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		_, err = Points["connectors"].Item(raw)
		return err
	}
	const action = "sample_rebuild"
	c := ConnectorItem{ID: "sample", Name: "Sample", Capabilities: []string{"actions"}, WritePolicies: []connectorwire.WritePolicy{{Action: action, DryRunArg: "preview", InternalOnly: true}}}
	if err := check(c); err != nil {
		t.Fatal(err)
	}
	c.ConfirmAlways = []string{"sample_*"}
	if check(c) == nil {
		t.Fatal("preview on confirm_always")
	}
	c.ConfirmAlways = nil
	c.VisibleWrites = []connectorwire.VisibleWritePolicy{{Action: action, Audience: "human_external", VisibleTextFields: []string{"text"}}}
	if check(c) == nil {
		t.Fatal("preview on external write")
	}
}
