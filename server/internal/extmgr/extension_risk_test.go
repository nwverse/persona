package extmgr

import (
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/extension"
	"testing"
)

func TestGuidedTier1ExtensionRisk(t *testing.T) {
	for _, f := range []extension.Field{{Name: "other"}, {Name: "limit", Secret: &extension.SecretSpec{}}, {Name: "limit", ClearsSecret: true}, {Name: "limit", Confirm: "confirm"}, {Name: "limit", Section: "connection"}, {Name: "limit", Format: "uri"}, {Name: "limit", Format: "email"}, {Name: "limit", Format: "hostname"}, {Name: "limit", Format: "model"}, {Name: "limit", Format: "launcher"}} {
		f.Type = "integer"
		p := &extension.Extension{Schema: &extension.Schema{Fields: []extension.Field{f}}}
		if AssessExtensionPatch(p, savedSettings([]byte(`{"limit":2}`))).Tier() == autonomy.Tier1InternalReversible {
			t.Fatal(f)
		}
	}
}
func TestGuidedTier1ExtensionRollback(t *testing.T) {
	h := extensionSettingsHub(t)
	ctx := context.Background()
	change, err := h.setExtensionSettings("example-chat", "Example", []byte(`{"hours":12}`))
	if err != nil || change.runtime == nil {
		t.Fatalf("missing runtime change: %v", err)
	}
	id, base, b, a := change.runtime.Snapshot()
	rev, err := change.runtime.Commit(ctx)
	if err != nil || rev == base {
		t.Fatal(err)
	}
	if err := h.RestoreExtensionConfig(ctx, id, base, b, a); err == nil {
		t.Fatal("stale revision")
	}
	if err := h.RestoreExtensionConfig(ctx, id, rev, b, a); err != nil {
		t.Fatal(err)
	}
	if !sameValue(savedSettings(h.extensions.reg.Snapshot(id).Record.Config)["hours"], json.RawMessage("8")) {
		t.Fatal("restore failed")
	}
}
