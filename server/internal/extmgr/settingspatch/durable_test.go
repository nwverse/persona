package settingspatch

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/approval"
)

func TestDurableSettingIntegerValueDecodesAfterRestart(t *testing.T) {
	rawArgs, err := json.Marshal(durableArgs{
		Action: "set", Key: "example.count", Value: json.RawMessage(`{"count":15,"limit":900}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	d, err := approval.NewDurable(approval.FamilyExtSetting, "persona_settings", rawArgs)
	if err != nil {
		t.Fatal(err)
	}
	d, err = d.WithMeta(durableMeta{Proposal: "set it", ExpectedDigest: "digest"})
	if err != nil {
		t.Fatal(err)
	}
	// PostgreSQL JSONB rewrites the numbers of the stored envelope: 9e2 becomes 900.
	var generic any
	raw, err := json.Marshal(d)
	if err == nil {
		err = json.Unmarshal(raw, &generic)
	}
	if err == nil {
		raw, err = json.Marshal(generic)
	}
	if err != nil {
		t.Fatalf("rewrite JSONB-style numbers: %v", err)
	}
	d = approval.Durable{}
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatalf("restore durable: %v", err)
	}

	change, err := ReadDurable(d)
	if err != nil {
		t.Fatalf("read durable %s: %v", d.CanonicalArgs(), err)
	}
	var value struct {
		Count int `json:"count"`
		Limit int `json:"limit"`
	}
	if err := json.Unmarshal(change.Value(), &value); err != nil {
		t.Fatalf("decode setting value %s: %v", change.Value(), err)
	}
	if value.Count != 15 || value.Limit != 900 {
		t.Fatalf("setting value = %+v", value)
	}
	if change.Action() != "set" || change.Key() != "example.count" || change.ID() != "" {
		t.Fatalf("setting call = %q %q %q", change.Action(), change.Key(), change.ID())
	}
	if !change.Proposes("set it", "digest") || change.Proposes("set it", "other") || change.Proposes("other", "digest") {
		t.Fatalf("setting meta %s is not the card's proposal", d.Meta())
	}
}

// A descriptor whose arguments or proposal cannot be read is refused, never replayed as an empty change.
func TestReadDurableRefusesWhatItCannotRead(t *testing.T) {
	for _, tc := range []struct{ name, args, meta string }{
		{"arguments of another shape", `{"action":1}`, `{"proposal":"set it","expected_digest":"digest"}`},
		{"no proposal", `{"action":"set","key":"example.count"}`, `{"expected_digest":"digest"}`},
		{"metadata of another shape", `{"action":"set","key":"example.count"}`, `{"proposal":1}`},
	} {
		d, err := approval.NewDurable(approval.FamilyExtSetting, "persona_settings", json.RawMessage(tc.args))
		if err != nil {
			t.Fatal(err)
		}
		if d, err = d.WithMeta(json.RawMessage(tc.meta)); err != nil {
			t.Fatal(err)
		}
		if c, err := ReadDurable(d); err == nil {
			t.Errorf("%s: read as %+v", tc.name, c)
		}
	}
}
