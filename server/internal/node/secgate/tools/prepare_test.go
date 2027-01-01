package tools

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantskills"
)

func TestPreparedConnectorAuthorityIsIsolatedAndRevocable(t *testing.T) {
	var p Preparations
	first, second := t.TempDir(), t.TempDir()
	skills := assistantskills.Selection{Connectors: []string{"example"}}
	names := map[string]string{"ex": "example"}
	p.Store(first, NewPreparation(skills, names))
	skills.Connectors[0] = "other"
	names["ex"] = "other"
	p.Store(second, NewPreparation(skills, names))
	p.Selection(first).Connectors[0] = "other"
	p.ConnectorCLIs(first)["ex"] = "other"
	if p.ConnectorCLIs(first)["ex"] != "example" {
		t.Fatal("mutable preparation escaped")
	}
	if !p.MayCall(first, "example_list") || p.MayCall(first, "examplex_list") || p.MayCall(first, "other_list") || p.MayCall(second, "example_list") {
		t.Fatal("connector authority crossed a directory or name boundary")
	}
	p.Store(first, Preparation{})
	if p.MayCall(first, "example_list") || !p.MayCall(second, "other_list") {
		t.Fatal("sign-out did not revoke exactly one directory")
	}
}
