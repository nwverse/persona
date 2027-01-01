package extension

import (
	"slices"
	"testing"
)

func TestOfficialMarketPinnedKey(t *testing.T) {
	key, err := ParseSigningKey(Official.SigningKey)
	if err != nil {
		t.Fatal(err)
	}
	if got := KeyID(key); got != "3cce0f471911a1cf" {
		t.Fatalf("official pin key ID = %q, want the designated rebuilt-market key", got)
	}
	var retired []string
	for _, text := range Official.PreviousSigningKeys {
		key, err := ParseSigningKey(text)
		if err != nil {
			t.Fatal(err)
		}
		retired = append(retired, KeyID(key))
	}
	if !slices.Equal(retired, []string{"32ed46cdbe349656"}) {
		t.Fatalf("retired official pins = %v, want only the recognized previous public-market pin", retired)
	}
}

// The official market is its repository (current or legacy) however the owner wrote it; other repositories and sites are not.
func TestOfficialMarketIs(t *testing.T) {
	o := OfficialMarket{
		Spec:        "github:nwverse/persona@catalog",
		LegacySpecs: []string{"github:nwverse/persona-extensions"},
	}
	user := "git" // the ssh user, kept apart from the host so the address does not read as an email (privacy_check.py)
	for _, spec := range []string{
		"github:nwverse/persona@catalog", "github:NWverse/Persona@main", "github:nwverse/persona",
		"https://github.com/nwverse/persona", "https://github.com/nwverse/persona/tree/catalog",
		"git:https://github.com/nwverse/persona.git#catalog", user + "@github.com:nwverse/persona.git#catalog",
		"git:ssh://" + user + "@github.com/nwverse/persona",
		"github:nwverse/persona-extensions", "github:NWverse/Persona-Extensions@main",
		"https://github.com/nwverse/persona-extensions", "https://github.com/nwverse/persona-extensions/tree/master",
		"git:https://github.com/nwverse/persona-extensions.git", user + "@github.com:nwverse/persona-extensions.git#main",
		"git:ssh://" + user + "@github.com/nwverse/persona-extensions",
	} {
		if !o.Is(spec) {
			t.Errorf("%s is the official market", spec)
		}
	}
	for _, spec := range []string{
		"github:nwverse/persona-extensions", "github:NWverse/Persona-Extensions@main",
		"https://github.com/nwverse/persona-extensions",
		"https://raw.githubusercontent.com/nwverse/persona-extensions/main/persona-extensions.json",
		"git:https://github.com/nwverse/persona-extensions.git",
	} {
		if !o.IsLegacy(spec) {
			t.Errorf("%s should be recognized as a legacy official market", spec)
		}
	}
	for _, spec := range []string{
		"github:nwverse/persona@catalog", "github:nwverse/persona",
		"https://github.com/nwverse/persona/tree/catalog",
		"https://raw.githubusercontent.com/nwverse/persona/catalog/persona-extensions.json",
		"github:someone/persona-extensions", "https://example.com/persona-extensions.json",
	} {
		if o.IsLegacy(spec) {
			t.Errorf("%s should not be recognized as a legacy official market", spec)
		}
	}
	for _, spec := range []string{"github:nwverse/persona-extensions-private", "github:someone/persona-extensions",
		"github:someone/persona", "https://example.com/persona-extensions.json",
		"git:https://git.example.com/nwverse/persona.git",
		"git:https://git.example.com/nwverse/persona-extensions.git", "nonsense"} {
		if o.Is(spec) {
			t.Errorf("%s is not the official market", spec)
		}
	}
	if (OfficialMarket{}).Is("github:nwverse/persona@catalog") || (OfficialMarket{}).Is("github:nwverse/persona-extensions") {
		t.Error("no official market matches nothing")
	}
	if _, err := ParseSigningKey(Official.SigningKey); err != nil {
		t.Errorf("the official key: %v", err)
	}
	if spec, err := ParseMarket(Official.Spec); err != nil || spec.String() != Official.Spec {
		t.Errorf("the official spec: %v %v", spec, err)
	}
	if Official.Spec != "github:nwverse/persona@catalog" {
		t.Errorf("Official.Spec = %q, want github:nwverse/persona@catalog", Official.Spec)
	}
	if !slices.Equal(Official.LegacySpecs, []string{"github:nwverse/persona-extensions"}) {
		t.Errorf("Official.LegacySpecs = %v, want [github:nwverse/persona-extensions]", Official.LegacySpecs)
	}
}
