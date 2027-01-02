package extwire_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/extwire"
)

func TestSettingDurableIntegerValueDecodesAfterJSONBRoundTrip(t *testing.T) {
	rawArgs, err := json.Marshal(extwire.SettingDurableArgs{
		Action: "set", Key: "example.count", Value: extwire.SettingValueDocument(`{"count":15,"limit":900}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	durable, err := approval.NewDurable(approval.FamilyExtSetting, "persona_settings", rawArgs)
	if err != nil {
		t.Fatal(err)
	}
	durable, err = durable.WithMeta(extwire.SettingDurableMeta{Proposal: "set it", ExpectedDigest: "digest"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(durable)
	if err != nil {
		t.Fatal(err)
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(generic)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &durable); err != nil {
		t.Fatal(err)
	}
	var args extwire.SettingDurableArgs
	if err := json.Unmarshal(durable.CanonicalArgs(), &args); err != nil {
		t.Fatal(err)
	}
	var value struct {
		Count int `json:"count"`
		Limit int `json:"limit"`
	}
	if err := json.Unmarshal(args.Value, &value); err != nil {
		t.Fatal(err)
	}
	if value.Count != 15 || value.Limit != 900 {
		t.Fatalf("setting value = %+v", value)
	}
	var meta extwire.SettingDurableMeta
	if err := json.Unmarshal(durable.Meta(), &meta); err != nil || meta.Proposal != "set it" {
		t.Fatalf("setting meta %s = %+v, err %v", durable.Meta(), meta, err)
	}
}
