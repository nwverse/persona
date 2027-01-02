package settings

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

type fakeHideDispatchedStore struct {
	on        bool
	refreshes int
}

func (f *fakeHideDispatchedStore) ReadDisplay(context.Context) (assistantwire.AgentsDisplay, error) {
	return assistantwire.AgentsDisplay{HideDispatchedAgents: f.on}, nil
}

func (f *fakeHideDispatchedStore) SetHideDispatchedAgents(_ context.Context, on bool) error {
	if f.on != on {
		f.on = on
		f.refreshes++
	}
	return nil
}

func TestHideDispatchedAgentsSettingGetSetAndCatalog(t *testing.T) {
	entry := ManagerEntry(HideDispatchedAgentsKey, []string{"get", "set"})
	if entry.Key != HideDispatchedAgentsKey || entry.Title == "" || entry.About == "" {
		t.Fatalf("unexpected catalog entry: %+v", entry)
	}
	if CardTitleKeys[HideDispatchedAgentsKey] != "title_hide_dispatched_agents" {
		t.Fatalf("CardTitleKeys[%q] = %q", HideDispatchedAgentsKey, CardTitleKeys[HideDispatchedAgentsKey])
	}
	if !ReversibleSettingAutoApproved(HideDispatchedAgentsKey) {
		t.Fatalf("%s must be a directly applied reversible display setting", HideDispatchedAgentsKey)
	}
	if IsTemplateExcluded(HideDispatchedAgentsKey) {
		t.Fatalf("a template the owner applies may no longer carry %s", HideDispatchedAgentsKey)
	}

	if !strings.Contains(entry.Value, "default true") || !strings.Contains(entry.About, "on (the default)") {
		t.Fatalf("catalog entry should describe default true: %+v", entry)
	}
	prefs := &fakeHideDispatchedStore{on: true}
	type adapted struct {
		summary  string
		cardText func(i18n.Lang) string
		apply    func(context.Context) (string, error)
	}
	adapt := func(summary string, cardText func(i18n.Lang) string, apply func(context.Context) (string, error), err error) (*adapted, error) {
		if err != nil {
			return nil, err
		}
		return &adapted{summary: summary, cardText: cardText, apply: apply}, nil
	}

	get := HideDispatchedAgentsGet(func() *fakeHideDispatchedStore { return prefs })
	set := HideDispatchedAgentsSet(func() *fakeHideDispatchedStore { return prefs }, adapt)

	got, err := get(t.Context())
	if err != nil || got != "true" {
		t.Fatalf("default get = %q, %v", got, err)
	}
	if _, err := set(t.Context(), json.RawMessage(`"yes"`)); err == nil {
		t.Fatal("non-boolean value should fail")
	}
	if _, err := set(t.Context(), json.RawMessage(`null`)); err == nil {
		t.Fatal("null value should fail")
	}
	ch, err := set(t.Context(), json.RawMessage(`true`))
	if err != nil || ch.apply != nil || !strings.Contains(ch.summary, "unchanged") {
		t.Fatalf("unchanged set = %+v, %v", ch, err)
	}
	ch, err = set(t.Context(), json.RawMessage(`false`))
	if err != nil || ch.apply == nil || ch.cardText == nil || ch.cardText(i18n.En) == "" {
		t.Fatalf("disable set = %+v, %v", ch, err)
	}
	applied, err := ch.apply(t.Context())
	if err != nil || !strings.Contains(applied, HideDispatchedAgentsKey) {
		t.Fatalf("apply false = %q, %v", applied, err)
	}
	if prefs.on || prefs.refreshes != 1 {
		t.Fatalf("cached=%v refreshes=%d", prefs.on, prefs.refreshes)
	}
	got, err = get(t.Context())
	if err != nil || got != "false" {
		t.Fatalf("get after false = %q, %v", got, err)
	}
}

// hideAgentChange is the generic setter's adapted change in these tests.
type hideAgentChange struct {
	summary  string
	cardText func(i18n.Lang) string
	apply    func(context.Context) (string, error)
}

func hideAgentAdapt(summary string, cardText func(i18n.Lang) string, apply func(context.Context) (string, error), err error) (*hideAgentChange, error) {
	if err != nil {
		return nil, err
	}
	return &hideAgentChange{summary: summary, cardText: cardText, apply: apply}, nil
}

// The display preference is applied directly and carries a restore call with the previous value, so the decision
// history can undo the change without an owner approval card.
func TestHideDispatchedAgentsReversalCarriesPreviousValue(t *testing.T) {
	prefs := &fakeHideDispatchedStore{on: true}
	raw, _ := json.Marshal(false)

	before, after, restoreArgs, ok := HideDispatchedAgentsReversal(t.Context(), func() *fakeHideDispatchedStore { return prefs }, raw)
	if !ok || before != true || after != false {
		t.Fatalf("reversal = (%v,%v,ok=%v), want true -> false", before, after, ok)
	}
	var restore struct {
		Action string `json:"action"`
		Key    string `json:"key"`
		Value  bool   `json:"value"`
	}
	if err := json.Unmarshal(restoreArgs, &restore); err != nil {
		t.Fatalf("restore args: %v (%s)", err, restoreArgs)
	}
	if restore.Action != "set" || restore.Key != HideDispatchedAgentsKey || restore.Value != true {
		t.Fatalf("restore args = %+v, want the previous value true", restore)
	}

	// Applying the setter's own closure flips the store, and the same value then needs no reversal.
	set := HideDispatchedAgentsSet(func() *fakeHideDispatchedStore { return prefs }, hideAgentAdapt)
	ch, err := set(t.Context(), raw)
	if err != nil || ch.apply == nil {
		t.Fatalf("set false: %+v %v", ch, err)
	}
	if _, err := ch.apply(t.Context()); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if prefs.on {
		t.Fatalf("store value after apply = %v, want false", prefs.on)
	}
	if _, _, _, ok := HideDispatchedAgentsReversal(t.Context(), func() *fakeHideDispatchedStore { return prefs }, raw); ok {
		t.Fatal("applying the same value again must not need a reversal record")
	}
	if _, _, _, ok := HideDispatchedAgentsReversal(t.Context(), func() *fakeHideDispatchedStore { return prefs }, json.RawMessage(`"yes"`)); ok {
		t.Fatal("an invalid value must not produce a reversal")
	}
}
