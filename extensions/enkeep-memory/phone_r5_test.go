package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestR5ReviewAllIsDecidableAndHomeUsesSameCount(t *testing.T) {
	a := v4App(t)
	a.c.St.Lock()
	ps := []*store.Proposal{
		{ID: "K-0001", Kind: "person_card", Title: "Synthetic blocked", Status: "blocked", Needs: "hub capability"},
		{ID: "K-0002", Kind: "pin_fact", Title: "Synthetic normal", Status: "pending", Risk: "low"},
		{ID: "K-0003", Kind: "guardrail_new", Title: "Synthetic priority", Status: "pending", Risk: "low"},
		{ID: "K-0004", Kind: "pin_fact", Title: "Synthetic later", Status: "later", Risk: "low"},
		{ID: "K-0005", Kind: "pin_fact", Title: "Synthetic auto", Status: "auto", Acked: false},
	}
	a.c.St.S.Proposals = append(a.c.St.S.Proposals, ps...)
	a.c.St.Unlock()

	g := a.reviewGroupsClassify(a.c.St.S)
	if len(g.All) != 3 || len(g.Record) != 2 {
		t.Fatalf("All=%d Record=%d, want 3/2", len(g.All), len(g.Record))
	}
	if g.All[0].ID != "K-0003" || g.All[1].ID != "K-0002" || g.All[2].ID != "K-0004" {
		t.Fatalf("All order = %s,%s,%s; want priority,normal,later", g.All[0].ID, g.All[1].ID, g.All[2].ID)
	}
	_, raw := render(t, a, page{Tab: tabReview, Show: reviewGroupAll}, "zh-Hans")
	for _, text := range visibleJSONStrings(raw) {
		for _, gone := range []string{"K-0001", "K-0002", "K-0003", "K-0004", "K-0005", "等 hub"} {
			if strings.Contains(text, gone) {
				t.Errorf("review All exposes %q in %q", gone, text)
			}
		}
	}
	home := a.prioritySection(tr{}, a.c.St.S)
	if home.Items == nil || home.Items[0].Badge == nil || home.Items[0].Badge.Text != "3" {
		t.Fatalf("home review badge = %+v, want 3", home.Items)
	}
}

func TestR5InvalidFilterDetailRestoreAndEditOnDemand(t *testing.T) {
	a := phoneLazyApp(t, 0)
	a.c.St.Lock()
	a.c.St.S.Entries["e-invalid-r5"] = &entry.Entry{
		ID: "e-invalid-r5", Facet: entry.World, Status: entry.Retired, ValidTo: "2026-12-20",
		Text: "Synthetic invalid memory", First: "2026-12-01", Last: "2026-12-20", Count: 2,
		Flags: []string{"superseded_by:e-replacement-r5"},
	}
	a.c.St.S.Entries["e-replacement-r5"] = &entry.Entry{
		ID: "e-replacement-r5", Facet: entry.World, Status: entry.Stable,
		Text: "Synthetic replacement memory", First: "2026-12-20", Last: "2026-12-21", Count: 1,
	}
	a.c.St.S.Entries["e-wrong-r5"] = &entry.Entry{
		ID: "e-wrong-r5", Facet: entry.World, Status: entry.Retired,
		Text: "Synthetic wrong memory", Verdicts: []entry.Verdict{{Mark: "wrong", By: "user", At: "2026-12-21T00:00:00Z"}},
	}
	a.c.Publish()
	a.c.St.Unlock()

	s := page{Tab: tabFacets, Facet: string(entry.World)}
	v, _ := render(t, a, s, "zh-Hans")
	s, v = r3Do(t, a, s, v, "facet:state", map[string]string{"state": "invalid"})
	if !strings.Contains(r5JSON(t, v), "Synthetic invalid memory") {
		t.Fatalf("invalid filter did not show the invalid entry")
	}
	if strings.Contains(r5JSON(t, v), "Synthetic replacement memory") || strings.Contains(r5JSON(t, v), "Synthetic wrong memory") {
		t.Fatalf("invalid filter listed a live replacement or a wrong-marked entry")
	}
	s, v = r3Do(t, a, s, v, "entry:search", map[string]string{"q": "e-invalid-r5"})
	if s.Query != "e-invalid-r5" || !strings.Contains(r5JSON(t, v), "Synthetic invalid memory") {
		t.Fatal("invalid entry is not searchable by its stored ID")
	}
	s, v = r3Push(t, a, v, "open:e-invalid-r5")
	raw := r5JSON(t, v)
	for _, want := range []string{"已失效", "看看替代它的那条", "恢复使用", "如果替代它的那条还在用，会同时停用"} {
		if !strings.Contains(raw, want) {
			t.Errorf("invalid detail misses %q", want)
		}
	}
	if findActionComponent(v, "act:invalid_restore:e-invalid-r5") == nil {
		t.Fatal("invalid detail does not expose the independent restore action")
	}
	if strings.Contains(raw, "重新使用") {
		t.Error("invalid detail uses the superseded recovery wording")
	}
	if hasNamedField(v, "text") {
		t.Fatal("entry body starts in edit mode")
	}
	s, v = r3Do(t, a, s, v, "entry:edit", nil)
	if !hasNamedField(v, "text") || findActionComponent(v, "act:edit:e-invalid-r5") == nil {
		t.Fatal("Edit did not reveal the text field and Save button")
	}
	_, _ = r3Do(t, a, s, v, "act:edit:e-invalid-r5", map[string]string{"text": "Synthetic edited memory"})
	if e := a.c.St.S.Entries["e-invalid-r5"]; e.User == nil || e.User.Text != "Synthetic edited memory" {
		t.Fatalf("edited user wording was not saved: %+v", e.User)
	}

	a.c.St.Lock()
	e := a.c.St.S.Entries["e-invalid-r5"]
	e.ValidTo = ""
	e.Flags = nil
	a.c.Publish()
	a.c.St.Unlock()
	v, _ = render(t, a, page{Tab: tabFacets, Facet: string(entry.World), Open: "e:e-wrong-r5"}, "zh-Hans")
	if raw := r5JSON(t, v); strings.Contains(raw, "这条已停用") || strings.Contains(raw, "这条已失效") {
		t.Fatalf("wrong-marked entry was mislabelled as invalid: %s", raw)
	}
	v, _ = render(t, a, page{Tab: tabFacets, Facet: string(entry.World), Open: "e:e-invalid-r5"}, "zh-Hans")
	if raw := r5JSON(t, v); !strings.Contains(raw, "没有记录失效日期") || !strings.Contains(raw, "恢复使用") {
		t.Fatalf("retired entry without a date lacks the plain explanation and restore action: %s", raw)
	}
	act(t, a, page{Tab: tabFacets, Facet: string(entry.World), Open: "e:e-invalid-r5"}, "act:invalid_restore:e-invalid-r5", nil, "zh-Hans")
	deadline := time.Now().Add(10 * time.Second)
	for {
		a.c.St.Lock()
		live := a.c.St.S.Entries["e-invalid-r5"].Live()
		a.c.St.Unlock()
		if live {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background invalid-restore drain did not restore the entry")
		}
		time.Sleep(10 * time.Millisecond)
	}
	a.c.St.Lock()
	defer a.c.St.Unlock()
	if e := a.c.St.S.Entries["e-invalid-r5"]; !e.Live() || e.Status != entry.Stable {
		t.Fatalf("invalid-restore action did not return the entry to normal use: %+v", e)
	}
}

func TestR5ConfirmedDeletedSessionDropsOnlyItsButton(t *testing.T) {
	a := phoneLazyApp(t, 0)
	a.c.St.Lock()
	a.c.St.S.Entries["e-sessions-r5"] = &entry.Entry{
		ID: "e-sessions-r5", Facet: entry.Workflow, Status: entry.Stable, Text: "Synthetic session sources",
		Evidence: []entry.Evidence{
			r3Evidence("agents/node-a/ses-gone", "deleted session quote"),
			r3Evidence("agents/node-a/ses-missing", "ambiguous 404 quote"),
		},
	}
	if a.c.St.S.SeenSessions == nil {
		a.c.St.S.SeenSessions = map[string]*store.SeenSession{}
	}
	a.c.St.S.SeenSessions["node-a/ses-gone"] = &store.SeenSession{ReadErr: "HTTP 410 conversation_deleted"}
	a.c.St.S.SeenSessions["node-a/ses-missing"] = &store.SeenSession{ReadErr: "hub 404 not_found"}
	a.c.Publish()
	a.c.St.Unlock()
	_, raw := render(t, a, page{Tab: tabFacets, Open: "e:e-sessions-r5"}, "zh-Hans")
	if strings.Count(raw, "打开原会话") != 1 {
		t.Fatalf("open-session buttons = %d, want only the ambiguous 404 one", strings.Count(raw, "打开原会话"))
	}
	if !strings.Contains(raw, "原会话已删除") || !strings.Contains(raw, "deleted session quote") {
		t.Fatalf("deleted-session text or quote missing: %s", raw)
	}
}

func TestR5InterruptedStatusAndFourSurfaces(t *testing.T) {
	a := v4App(t)
	a.c.St.Lock()
	a.c.St.S.Runs = []*store.Run{{Kind: "daily", Period: "2026-12-22", Finished: time.Now().Add(-time.Hour).Format(time.RFC3339)}}
	a.c.St.Unlock()
	got := curationStatusAt(tr{}, a.c.St.S, "03:30", false, false, time.Now(), "2026-12-31")
	if !strings.Contains(got, "12月31日整理到一半，稍后接着") {
		t.Fatalf("interrupted status = %q", got)
	}
	want := a.curationStatus(tr{}, a.c.St.S)
	for _, p := range []page{{Tab: tabStart}, {Tab: tabFacets}, {Tab: tabFacets, Facet: string(entry.World)}, {Tab: tabPeople}, {Tab: tabStart, Open: "manage"}} {
		_, raw := render(t, a, p, "zh-Hans")
		if !strings.Contains(raw, want) {
			t.Errorf("page %+v does not carry the shared status %q", p, want)
		}
	}
}

func r5JSON(t *testing.T, v *wire.View) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func hasNamedField(v *wire.View, name string) bool {
	for _, sec := range v.Sections {
		for _, c := range sec.Items {
			if c.Type == wire.ComponentField && c.Name == name {
				return true
			}
		}
	}
	return false
}
