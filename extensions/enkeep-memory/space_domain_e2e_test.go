package main

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func seedSpaceDomainApp(t *testing.T, entries map[string]*entry.Entry) *app {
	t.Helper()
	memsrc.ClearPagePoolCache()
	t.Cleanup(memsrc.ClearPagePoolCache)

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Replace(&store.State{Entries: entries})
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	c := &curate.Curator{
		St:   st,
		Cfg:  curate.Defaults(),
		Loc:  time.UTC,
		Live: &curate.Live{},
		Now:  func() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) },
	}
	c.Publish()

	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c
	a.rebuildRecallIndexAfterPublish(c.Live.Snapshot().State)
	return a
}

func callEntriesRPC(t *testing.T, a *app, p memsrc.Params) memsrc.Result {
	t.Helper()
	p.Contribution = memorySourceID
	if p.Limit == 0 {
		p.Limit = 50
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.memory(context.Background(), "entries", raw)
	if err != nil {
		t.Fatalf("memory.entries failed: %v", err)
	}
	res, ok := got.(memsrc.Result)
	if !ok {
		t.Fatalf("unexpected memory.entries result type %T", got)
	}
	return res
}

func callRecallRPC(t *testing.T, a *app, req memsrc.RecallRequest) *memsrc.RecallResponse {
	t.Helper()
	req.Contribution = memorySourceID
	if req.Trigger == "" {
		req.Trigger = memsrc.RecallTriggerTurnOpen
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.memory(context.Background(), "recall", raw)
	if err != nil {
		t.Fatalf("memory.recall failed: %v", err)
	}
	resp, ok := got.(*memsrc.RecallResponse)
	if !ok {
		t.Fatalf("unexpected memory.recall result type %T", got)
	}
	return resp
}

func TestSpaceDomainSingleSource_EndToEndRPC(t *testing.T) {
	ev := []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-20"}}
	days := []string{"2026-12-20", "2026-12-22"}

	t.Run("slug containing life defaults to Hub work across entries and recall", func(t *testing.T) {
		a := seedSpaceDomainApp(t, map[string]*entry.Entry{
			"e-life-space-1": {
				ID:          "e-life-space-1",
				Facet:       entry.World,
				Status:      entry.Stable,
				Origin:      entry.Behavior,
				Domain:      entry.Work,
				OriginSpace: "life-space",
				Text:        "Use quarterly synth-marigold checklist for life-space reviews.",
				ActiveDays:  days,
				Sessions:    2,
				Count:       2,
				Last:        "2026-12-22",
				Updated:     "2026-12-22T10:00:00Z",
				Evidence:    ev,
			},
		})

		entriesRes := callEntriesRPC(t, a, memsrc.Params{
			Space:  "life-space",
			Domain: memsrc.WireDomainWork,
		})
		if len(entriesRes.Entries) != 1 || entriesRes.Entries[0].ID != "e-life-space-1" {
			t.Fatalf("memory.entries self-filtered life-space under domain=work: %+v", entriesRes.Entries)
		}
		if entriesRes.Entries[0].Domain != memsrc.WireDomainWork || slices.Contains(entriesRes.Entries[0].Subjects, memsrc.TrackLife) {
			t.Fatalf("unexpected domain/subjects: domain=%q subjects=%v", entriesRes.Entries[0].Domain, entriesRes.Entries[0].Subjects)
		}

		recallRes := callRecallRPC(t, a, memsrc.RecallRequest{
			SessionID:           "sess-life-space-work",
			Space:               "life-space",
			Domain:              memsrc.WireDomainWork,
			IsOwnerPrivateSpace: false,
			Query:               "synth-marigold checklist reviews",
		})
		if len(recallRes.Items) != 1 || recallRes.Items[0].ID != "e-life-space-1" {
			t.Fatalf("memory.recall self-filtered life-space under domain=work: %+v", recallRes.Items)
		}
		if recallRes.Items[0].Domain != memsrc.WireDomainWork {
			t.Fatalf("recall item domain = %q, want work", recallRes.Items[0].Domain)
		}
	})

	t.Run("domain change takes effect on the next turn across entries and recall", func(t *testing.T) {
		a := seedSpaceDomainApp(t, map[string]*entry.Entry{
			"e-flip-1": {
				ID:          "e-flip-1",
				Facet:       entry.World,
				Status:      entry.Stable,
				Origin:      entry.Behavior,
				Domain:      entry.Work,
				OriginSpace: "alpha-space",
				Text:        "Keep synth-sequoia travel binder synced across devices.",
				ActiveDays:  days,
				Sessions:    2,
				Count:       2,
				Last:        "2026-12-22",
				Updated:     "2026-12-22T10:00:00Z",
				Evidence:    ev,
			},
		})

		// Turn 1: alpha-space is work.
		e1 := callEntriesRPC(t, a, memsrc.Params{Space: "alpha-space", Domain: memsrc.WireDomainWork})
		if len(e1.Entries) != 1 || e1.Entries[0].Domain != memsrc.WireDomainWork {
			t.Fatalf("turn 1 entries = %+v, want domain=work", e1.Entries)
		}
		r1 := callRecallRPC(t, a, memsrc.RecallRequest{
			SessionID:           "sess-flip-1",
			Space:               "alpha-space",
			Domain:              memsrc.WireDomainWork,
			IsOwnerPrivateSpace: false,
			Query:               "synth-sequoia travel binder",
		})
		if len(r1.Items) != 1 || r1.Items[0].Domain != memsrc.WireDomainWork {
			t.Fatalf("turn 1 recall = %+v, want domain=work", r1.Items)
		}

		// Turn 2: Hub flips alpha-space to life. No re-curation occurs.
		e2 := callEntriesRPC(t, a, memsrc.Params{Space: "alpha-space", Domain: memsrc.WireDomainLife})
		if len(e2.Entries) != 1 || e2.Entries[0].Domain != memsrc.WireDomainLife || !slices.Contains(e2.Entries[0].Subjects, memsrc.TrackLife) {
			t.Fatalf("turn 2 entries = %+v, want domain=life + track:life", e2.Entries)
		}
		// Non-private work space must immediately lose access to alpha-space's life item.
		r2Blocked := callRecallRPC(t, a, memsrc.RecallRequest{
			SessionID:           "sess-flip-2-work",
			Space:               "team-ops",
			Domain:              memsrc.WireDomainWork,
			IsOwnerPrivateSpace: false,
			Query:               "synth-sequoia travel binder",
		})
		if len(r2Blocked.Items) != 0 {
			t.Fatalf("turn 2 work space leaked flipped life item: %+v", r2Blocked.Items)
		}
		// Owner-private alpha-space turn immediately receives it as life.
		r2Life := callRecallRPC(t, a, memsrc.RecallRequest{
			SessionID:           "sess-flip-2-life",
			Space:               "alpha-space",
			Domain:              memsrc.WireDomainLife,
			IsOwnerPrivateSpace: true,
			Query:               "synth-sequoia travel binder",
		})
		if len(r2Life.Items) != 1 || r2Life.Items[0].Domain != memsrc.WireDomainLife {
			t.Fatalf("turn 2 life recall = %+v, want domain=life", r2Life.Items)
		}

		// Turn 3: Hub flips alpha-space back to work -> immediately visible as work again.
		e3 := callEntriesRPC(t, a, memsrc.Params{Space: "alpha-space", Domain: memsrc.WireDomainWork})
		if len(e3.Entries) != 1 || e3.Entries[0].Domain != memsrc.WireDomainWork || slices.Contains(e3.Entries[0].Subjects, memsrc.TrackLife) {
			t.Fatalf("turn 3 entries = %+v, want domain=work without track:life", e3.Entries)
		}
		r3 := callRecallRPC(t, a, memsrc.RecallRequest{
			SessionID:           "sess-flip-3",
			Space:               "alpha-space",
			Domain:              memsrc.WireDomainWork,
			IsOwnerPrivateSpace: false,
			Query:               "synth-sequoia travel binder",
		})
		if len(r3.Items) != 1 || r3.Items[0].Domain != memsrc.WireDomainWork {
			t.Fatalf("turn 3 recall = %+v, want domain=work", r3.Items)
		}
	})

	t.Run("old Hub omitting domain preserves legacy extension behavior", func(t *testing.T) {
		a := seedSpaceDomainApp(t, map[string]*entry.Entry{
			"e-legacy-life": {
				ID:          "e-legacy-life",
				Facet:       entry.World,
				Status:      entry.Stable,
				Origin:      entry.Behavior,
				Domain:      entry.Work,
				OriginSpace: "life-space",
				Text:        "Store synth-amber seasonal checklist in hallway cabinet.",
				ActiveDays:  days,
				Sessions:    2,
				Count:       2,
				Last:        "2026-12-22",
				Updated:     "2026-12-22T10:00:00Z",
				Evidence:    ev,
			},
		})

		// Old Hub omits domain on memory.entries -> legacy track:life tag preserved.
		entriesRes := callEntriesRPC(t, a, memsrc.Params{})
		if len(entriesRes.Entries) != 1 || !slices.Contains(entriesRes.Entries[0].Subjects, memsrc.TrackLife) {
			t.Fatalf("old Hub entries = %+v, want legacy track:life tag", entriesRes.Entries)
		}

		// Old Hub omits space/domain on memory.recall -> legacy owner-private wall preserved.
		recallWork := callRecallRPC(t, a, memsrc.RecallRequest{
			SessionID:           "sess-legacy-work",
			IsOwnerPrivateSpace: false,
			Query:               "synth-amber seasonal checklist",
		})
		if len(recallWork.Items) != 0 {
			t.Fatalf("old Hub non-private recall should keep legacy life-space protection, got %+v", recallWork.Items)
		}
		recallPriv := callRecallRPC(t, a, memsrc.RecallRequest{
			SessionID:           "sess-legacy-priv",
			IsOwnerPrivateSpace: true,
			Query:               "synth-amber seasonal checklist",
		})
		if len(recallPriv.Items) != 1 || recallPriv.Items[0].ID != "e-legacy-life" {
			t.Fatalf("old Hub owner-private recall should return legacy life-space item, got %+v", recallPriv.Items)
		}
	})

	t.Run("wire places sidecar persists space_domain and seeds app registry", func(t *testing.T) {
		dir := t.TempDir()
		sc := &wirePlacesSidecar{
			Version:   wirePlacesCacheVersion,
			UpdatedAt: time.Now().UTC().Format(time.RFC3339),
			Conversations: map[string]memsrc.WireConversationPlace{
				"conv-1": {Space: "life-space", SpaceDomain: memsrc.WireDomainWork},
			},
			Sessions: map[string]memsrc.WireSessionPlace{
				"sess-1": {Found: true, LogicalID: "conv-2", Space: "custom-space", SpaceDomain: memsrc.WireDomainLife},
			},
		}
		if err := saveWirePlacesSidecar(dir, sc); err != nil {
			t.Fatal(err)
		}
		a := newApp()
		t.Cleanup(a.Close)
		a.openWirePlaces(dir, nil)
		got := a.spaceDomainsSnapshot()
		if got["life-space"] != memsrc.WireDomainWork || got["custom-space"] != memsrc.WireDomainLife {
			t.Fatalf("sidecar-seeded spaceDomains = %+v, want life-space=work custom-space=life", got)
		}
	})
}
