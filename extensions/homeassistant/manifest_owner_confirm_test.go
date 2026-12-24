package main

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// Locks and alarms go through secureAction, whose name says neither "unlock" nor "disarm", and editAction writes an
// automation that may do the same later with nobody asked: the manifest keeps both for the owner in every
// orchestration tier (confirm_owner), and on a card under an allow rule (confirm_always). The ordinary call stays
// with the tier.
func TestSecureCallIsTheOwnersInEveryTier(t *testing.T) {
	raw, err := os.ReadFile("persona-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Engines struct {
			Persona string `json:"persona"`
		} `json:"engines"`
		Contributes struct {
			Connectors []struct {
				ID            string   `json:"id"`
				ConfirmAlways []string `json:"confirm_always"`
				ConfirmOwner  []string `json:"confirm_owner"`
			} `json:"connectors"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Contributes.Connectors) != 1 || m.Contributes.Connectors[0].ID != id {
		t.Fatalf("connectors: %+v", m.Contributes.Connectors)
	}
	c := m.Contributes.Connectors[0]
	for _, action := range []string{secureAction, editAction} {
		if !slices.Contains(c.ConfirmOwner, action) || !slices.Contains(c.ConfirmAlways, action) {
			t.Fatalf("%s: confirm_owner %v, confirm_always %v", action, c.ConfirmOwner, c.ConfirmAlways)
		}
	}
	if slices.Contains(c.ConfirmOwner, callAction) {
		t.Fatalf("%s is kept for the owner in every tier: %v", callAction, c.ConfirmOwner)
	}
	// A hub from before confirm_owner reads manifests strictly: the lower bound makes it report an incompatible
	// engine instead of a manifest it cannot read.
	if m.Engines.Persona == "" {
		t.Fatal("confirm_owner needs engines.persona: an older hub refuses the field")
	}
}
