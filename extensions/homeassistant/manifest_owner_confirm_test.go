package main

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// Locks, alarms, garage doors and valves go through secureAction, whose name says neither "unlock" nor "disarm";
// runAction runs scripts, scenes and automations that may open a door, and editAction writes an automation that may do
// so later with nobody asked: the manifest keeps all three for the owner in every orchestration tier (confirm_owner),
// and on a card under an allow rule (confirm_always). The ordinary call stays with the tier.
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
	for _, action := range []string{secureAction, runAction, editAction} {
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

// ownerKeptApp has a garage door, a gate, a curtain, a cover with no class, a valve, a script, a scene and an
// automation. Nothing is read yet.
func ownerKeptApp(t *testing.T) (*app, *richHA) {
	t.Helper()
	r := newRichHA(t)
	for eid, class := range map[string]string{"cover.garage": "garage", "cover.gate": "gate", "cover.front": "door",
		"cover.curtain": "curtain", "cover.plain": "", "valve.main": "water", "script.leaving": "", "scene.night": "",
		"automation.arrive": ""} {
		attrs := map[string]any{"friendly_name": eid}
		if class != "" {
			attrs["device_class"] = class
		}
		r.state[eid] = State{EntityID: eid, State: "closed", Attributes: attrs}
	}
	r.areas = `[["yard","院子",["cover.garage","cover.curtain"]]]`
	r.services = `[{"domain":"cover","services":{"open_cover":{},"close_cover":{}}},{"domain":"valve","services":{"open_valve":{},"close_valve":{}}},` +
		`{"domain":"script","services":{"turn_on":{},"turn_off":{}}},{"domain":"scene","services":{"turn_on":{}}},` +
		`{"domain":"automation","services":{"trigger":{},"turn_on":{},"turn_off":{},"toggle":{}}}]`
	return richApp(t, r, Config{}), r
}

// Garage doors (and gates and doors), valves, scripts, scenes and automations run only through an action the manifest
// keeps for the owner: homeassistant_call, which the autonomous tier may run by itself, refuses them, on the card and
// when it runs.
func TestOwnerKeptEntitiesNeedTheSecureCall(t *testing.T) {
	a, r := ownerKeptApp(t)
	if _, err := a.home(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	for eid, service := range map[string]string{"cover.garage": "open_cover", "cover.gate": "open_cover", "cover.front": "open_cover",
		"valve.main": "open_valve", "script.leaving": "turn_on", "scene.night": "turn_on"} {
		args := map[string]any{"entity_id": eid, "service": service}
		if _, err := describe(t, a, callAction, args); err == nil || !strings.Contains(err.Error(), secureAction) {
			t.Errorf("%s: describe through %s: %v", eid, callAction, err)
		}
		if _, err := doAction(t, a, callAction, args, "call-"+eid); err == nil || r.lastCall() != "" {
			t.Fatalf("%s ran through %s: %v %q", eid, callAction, err, r.lastCall())
		}
		if _, err := describe(t, a, secureAction, args); err != nil {
			t.Errorf("%s: describe through %s: %v", eid, secureAction, err)
		}
	}
	// one garage door among curtains is enough
	mixed := map[string]any{"entity_id": []string{"cover.curtain", "cover.garage"}, "service": "open_cover"}
	if _, err := describe(t, a, callAction, mixed); err == nil || !strings.Contains(err.Error(), "cover.garage") {
		t.Errorf("a garage door among curtains: %v", err)
	}
	// curtains, and covers with no device class, stay ordinary
	for _, eid := range []string{"cover.curtain", "cover.plain"} {
		args := map[string]any{"entity_id": eid, "service": "open_cover"}
		if _, err := describe(t, a, callAction, args); err != nil {
			t.Errorf("%s through %s: %v", eid, callAction, err)
		}
		if _, err := describe(t, a, secureAction, args); err == nil {
			t.Errorf("%s went through %s", eid, secureAction)
		}
	}
	// the read tool names the action that works
	contains(t, callT(t, a, id+"_entity", map[string]any{"entity_id": "cover.garage"}), "用 "+secureAction)
	contains(t, callT(t, a, id+"_entity", map[string]any{"entity_id": "cover.curtain"}), "用 "+callAction)

	card, err := describe(t, a, secureAction, map[string]any{"entity_id": "cover.garage", "service": "open_cover"})
	if err != nil || !strings.HasPrefix(card, "【车库门 / 大门】") {
		t.Fatalf("card: %q %v", card, err)
	}
	if _, err := doAction(t, a, secureAction, map[string]any{"entity_id": "cover.garage", "service": "open_cover"}, "open"); err != nil ||
		r.lastCall() != "cover.open_cover [cover.garage] {}" {
		t.Fatalf("do: %v %q", err, r.lastCall())
	}
}

// By area, the curtains move and the garage door is listed as left out.
func TestCoversByAreaLeaveTheGarageDoorOut(t *testing.T) {
	a, r := ownerKeptApp(t)
	callT(t, a, id+"_search", map[string]any{"area": "院子"})
	args := map[string]any{"area": "院子", "domain": "cover", "service": "close_cover"}
	card, err := describe(t, a, callAction, args)
	if err != nil {
		t.Fatal(err)
	}
	contains(t, card, "的 1 个", "不操作：", "（cover.garage）：车库门、大门要用 "+secureAction)
	if _, err := doAction(t, a, callAction, args, "area"); err != nil || r.lastCall() != "cover.close_cover [cover.curtain] {}" {
		t.Fatalf("do: %v %q", err, r.lastCall())
	}
}

// A cover never read may be a garage door. describe may not reach out, so it refuses; a card confirmed across a restart
// reads the states first, and still refuses the garage door.
func TestUnreadCoverIsNotAssumedACurtain(t *testing.T) {
	a, r := ownerKeptApp(t)
	curtain := map[string]any{"entity_id": "cover.curtain", "service": "open_cover"}
	if _, err := describe(t, a, callAction, curtain); err == nil || !strings.Contains(err.Error(), "homeassistant_search") {
		t.Fatalf("an unread cover: %v", err)
	}
	if _, err := doAction(t, a, callAction, map[string]any{"entity_id": "cover.garage", "service": "open_cover"}, "garage"); err == nil || r.lastCall() != "" {
		t.Fatalf("an unread garage door ran: %v %q", err, r.lastCall())
	}
	b, r2 := ownerKeptApp(t)
	if _, err := doAction(t, b, callAction, curtain, "curtain"); err != nil || r2.lastCall() != "cover.open_cover [cover.curtain] {}" {
		t.Fatalf("a curtain after a restart: %v %q", err, r2.lastCall())
	}
}

// An automation may open a door: triggering it, and switching it on or off, is the owner's by entity and by area, read
// yet or not. The secure call and homeassistant_run, both in confirm_owner, still take it.
func TestAutomationsNeedTheOwner(t *testing.T) {
	a, r := ownerKeptApp(t)
	r.areas = `[["yard","院子",["automation.arrive"]]]`
	call := func(service string) map[string]any {
		return map[string]any{"entity_id": "automation.arrive", "service": service}
	}
	refused := func(args map[string]any, req string) {
		t.Helper()
		if _, err := describe(t, a, callAction, args); err == nil || !strings.Contains(err.Error(), secureAction) {
			t.Errorf("%v: describe through %s: %v", args, callAction, err)
		}
		if _, err := doAction(t, a, callAction, args, req); err == nil || r.lastCall() != "" {
			t.Fatalf("%v ran through %s: %v %q", args, callAction, err, r.lastCall())
		}
	}
	refused(call("trigger"), "unread")
	callT(t, a, id+"_search", map[string]any{"area": "院子"})
	for _, service := range []string{"trigger", "turn_on", "turn_off", "toggle"} {
		refused(call(service), service)
	}
	refused(map[string]any{"area": "院子", "domain": "automation", "service": "trigger"}, "area")
	contains(t, callT(t, a, id+"_entity", map[string]any{"entity_id": "automation.arrive"}), "用 "+secureAction)

	if _, err := describe(t, a, runAction, map[string]any{"entity_id": "automation.arrive", "op": "trigger"}); err != nil {
		t.Errorf("describe through %s: %v", runAction, err)
	}
	if card, err := describe(t, a, secureAction, call("trigger")); err != nil || !strings.HasPrefix(card, "【自动化】") {
		t.Errorf("describe through %s: %q %v", secureAction, card, err)
	}
	if _, err := doAction(t, a, secureAction, call("trigger"), "secure"); err != nil || r.lastCall() != "automation.trigger [automation.arrive] {}" {
		t.Fatalf("do: %v %q", err, r.lastCall())
	}
}
