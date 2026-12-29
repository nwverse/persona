package main

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/pluginkit/cloudkit"
	"github.com/nwverse/persona-extensions/pluginkit/cloudkit/cloudkittest"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The program speaks the protocol, and offers no provider until a token is set.
func TestProtocol(t *testing.T) {
	res := exttest.Check(t, manifest, exttest.Serve(t, program()))
	if got := string(res.Contributes["cloud_hosts"]); got != "[]" {
		t.Fatalf("contributes.cloud_hosts with no settings: %s", got)
	}
}

// The manifest declares the one provider, and the profile agrees with it and with what the adapter can do.
func TestManifestAndProfile(t *testing.T) {
	var m wire.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	ids, _, err := cloudkit.Declared(manifest)
	if err != nil || !slices.Equal(ids, []string{contribution}) {
		t.Fatalf("providers %v %v", ids, err)
	}
	a, err := newAdapter(config{Keys: "ibk_key_for_the_profile"})
	if err != nil {
		t.Fatal(err)
	}
	p := cloudkittest.CheckProfile(t, profile, manifest, a)
	if p.Tier != "free_allowance" || p.Free.Card != "yes" {
		t.Fatalf("the profile %+v", p)
	}
}
