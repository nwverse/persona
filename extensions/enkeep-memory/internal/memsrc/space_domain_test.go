package memsrc

import (
	"context"
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestSpaceDomainSingleSource_EntriesAndRecall(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	st := &store.State{
		Entries: map[string]*entry.Entry{
			"e-life-space": {
				ID:          "e-life-space",
				Facet:       entry.World,
				Status:      entry.Stable,
				Origin:      entry.Behavior,
				OriginSpace: "life-space",
				Text:        "Use quarterly budget spreadsheet for synth-orchid planning.",
				ActiveDays:  []string{"2026-12-20", "2026-12-22"},
				Sessions:    2,
				Count:       2,
				Last:        "2026-12-22",
				Updated:     "2026-12-22T10:00:00Z",
				Evidence:    []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-20"}},
			},
			"e-custom-space": {
				ID:          "e-custom-space",
				Facet:       entry.World,
				Status:      entry.Stable,
				Origin:      entry.Behavior,
				OriginSpace: "custom-space",
				Text:        "Collect maple syrup jars for synth-cobalt weekends.",
				ActiveDays:  []string{"2026-12-20", "2026-12-22"},
				Sessions:    2,
				Count:       2,
				Last:        "2026-12-22",
				Updated:     "2026-12-22T10:00:00Z",
				Evidence:    []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-20"}},
			},
			"e-main": {
				ID:         "e-main",
				Facet:      entry.World,
				Status:     entry.Stable,
				Origin:     entry.Behavior,
				Text:       "Keep weekly review notes brief and structured.",
				ActiveDays: []string{"2026-12-20", "2026-12-22"},
				Sessions:   2,
				Count:      2,
				Last:       "2026-12-22",
				Updated:    "2026-12-22T10:00:00Z",
				Evidence:   []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-20"}},
			},
		},
	}

	findEntry := func(entries []Entry, id string) (Entry, bool) {
		for _, ent := range entries {
			if ent.ID == id {
				return ent, true
			}
		}
		return Entry{}, false
	}

	t.Run("slug containing life defaults to Hub work without self-filtering", func(t *testing.T) {
		res, _, err := HubPageWithContext(context.Background(), st, nil, nil, Params{
			Limit:   50,
			Space:   "life-space",
			Domain:  WireDomainWork,
			AsOfDay: "2026-12-24",
		})
		if err != nil {
			t.Fatalf("HubPageWithContext failed: %v", err)
		}
		ent, ok := findEntry(res.Entries, "e-life-space")
		if !ok {
			t.Fatalf("life-space entry was self-filtered when Hub passed domain=work: got %+v", res.Entries)
		}
		if ent.Domain != WireDomainWork {
			t.Fatalf("e-life-space domain = %q, want %q", ent.Domain, WireDomainWork)
		}
		if slices.Contains(ent.Subjects, TrackLife) {
			t.Fatalf("e-life-space subjects %v must not contain %q when Hub resolved work", ent.Subjects, TrackLife)
		}
		if !slices.Contains(ent.Subjects, TrackWork) {
			t.Fatalf("e-life-space subjects %v should contain %q", ent.Subjects, TrackWork)
		}
	})

	t.Run("explicit life domain wins on custom space slug", func(t *testing.T) {
		res, _, err := HubPageWithContext(context.Background(), st, nil, nil, Params{
			Limit:   50,
			Space:   "custom-space",
			Domain:  WireDomainLife,
			AsOfDay: "2026-12-24",
		})
		if err != nil {
			t.Fatalf("HubPageWithContext failed: %v", err)
		}
		ent, ok := findEntry(res.Entries, "e-custom-space")
		if !ok {
			t.Fatalf("custom-space entry missing under explicit domain=life")
		}
		if ent.Domain != WireDomainLife {
			t.Fatalf("e-custom-space domain = %q, want %q", ent.Domain, WireDomainLife)
		}
		if !slices.Contains(ent.Subjects, TrackLife) {
			t.Fatalf("e-custom-space subjects %v should contain %q under explicit life", ent.Subjects, TrackLife)
		}
	})

	t.Run("domain change takes effect on the next turn without re-curation", func(t *testing.T) {
		// Turn 1: life-space is work -> returned as work.
		r1, _, err := HubPageWithContext(context.Background(), st, nil, nil, Params{
			Limit:   50,
			Space:   "life-space",
			Domain:  WireDomainWork,
			AsOfDay: "2026-12-24",
		})
		if err != nil {
			t.Fatal(err)
		}
		e1, ok := findEntry(r1.Entries, "e-life-space")
		if !ok || e1.Domain != WireDomainWork {
			t.Fatalf("turn 1: ok=%v domain=%q, want work", ok, e1.Domain)
		}

		// Turn 2: Hub changes life-space to life -> immediately emitted as life with track:life.
		r2, _, err := HubPageWithContext(context.Background(), st, nil, nil, Params{
			Limit:   50,
			Space:   "life-space",
			Domain:  WireDomainLife,
			AsOfDay: "2026-12-24",
		})
		if err != nil {
			t.Fatal(err)
		}
		e2, ok := findEntry(r2.Entries, "e-life-space")
		if !ok || e2.Domain != WireDomainLife || !slices.Contains(e2.Subjects, TrackLife) {
			t.Fatalf("turn 2: ok=%v domain=%q subjects=%v, want life + track:life", ok, e2.Domain, e2.Subjects)
		}

		// Turn 3: Hub flips life-space back to work -> immediately emitted as work again.
		r3, _, err := HubPageWithContext(context.Background(), st, nil, nil, Params{
			Limit:   50,
			Space:   "life-space",
			Domain:  WireDomainWork,
			AsOfDay: "2026-12-24",
		})
		if err != nil {
			t.Fatal(err)
		}
		e3, ok := findEntry(r3.Entries, "e-life-space")
		if !ok || e3.Domain != WireDomainWork || slices.Contains(e3.Subjects, TrackLife) {
			t.Fatalf("turn 3: ok=%v domain=%q subjects=%v, want work without track:life", ok, e3.Domain, e3.Subjects)
		}
	})

	t.Run("old Hub without domain preserves legacy life-space slug fallback", func(t *testing.T) {
		res, _, err := HubPageWithContext(context.Background(), st, nil, nil, Params{
			Limit:   50,
			AsOfDay: "2026-12-24",
		})
		if err != nil {
			t.Fatal(err)
		}
		ent, ok := findEntry(res.Entries, "e-life-space")
		if !ok {
			t.Fatalf("e-life-space missing on legacy call")
		}
		if !slices.Contains(ent.Subjects, TrackLife) {
			t.Fatalf("old Hub without domain must preserve legacy %q tag on life-space: %v", TrackLife, ent.Subjects)
		}
	})
}

func TestClassifyRecallPrivacy_SpaceDomainSingleSource(t *testing.T) {
	t.Run("Hub work domain overrides life-space slug", func(t *testing.T) {
		cls := ClassifyRecallPrivacy(RecallPrivacyInput{
			Domain:       WireDomainWork,
			OriginSpaces: []string{"life-space"},
			SpaceDomains: map[string]string{"life-space": WireDomainWork},
		})
		if cls != RecallPrivacyPublicOrWork {
			t.Fatalf("got %v, want RecallPrivacyPublicOrWork", cls)
		}
	})

	t.Run("Hub work domain overrides stale life domain after space flip while preserving sensitive categories", func(t *testing.T) {
		cls := ClassifyRecallPrivacy(RecallPrivacyInput{
			Domain:       WireDomainLife,
			OriginSpaces: []string{"alpha-space"},
			SpaceDomains: map[string]string{"alpha-space": WireDomainWork},
		})
		if cls != RecallPrivacyPublicOrWork {
			t.Fatalf("flipped space got %v, want RecallPrivacyPublicOrWork", cls)
		}
		sens := ClassifyRecallPrivacy(RecallPrivacyInput{
			Domain:       WireDomainLife,
			Categories:   []string{"finance"},
			OriginSpaces: []string{"alpha-space"},
			SpaceDomains: map[string]string{"alpha-space": WireDomainWork},
		})
		if sens != RecallPrivacyOwnerPrivate {
			t.Fatalf("sensitive category must remain owner private, got %v", sens)
		}
	})

	t.Run("Hub explicit life domain upgrades custom space to owner private", func(t *testing.T) {
		cls := ClassifyRecallPrivacy(RecallPrivacyInput{
			Domain:       WireDomainWork,
			OriginSpaces: []string{"custom-space"},
			SpaceDomains: map[string]string{"custom-space": WireDomainLife},
		})
		if cls != RecallPrivacyOwnerPrivate {
			t.Fatalf("got %v, want RecallPrivacyOwnerPrivate", cls)
		}
	})

	t.Run("Hub health domain blocks item", func(t *testing.T) {
		cls := ClassifyRecallPrivacy(RecallPrivacyInput{
			Domain:       WireDomainWork,
			OriginSpaces: []string{"custom-space"},
			SpaceDomains: map[string]string{"custom-space": WireDomainHealth},
		})
		if cls != RecallPrivacyBlock {
			t.Fatalf("got %v, want RecallPrivacyBlock", cls)
		}
	})

	t.Run("old Hub without SpaceDomains preserves legacy life slug privacy", func(t *testing.T) {
		cls := ClassifyRecallPrivacy(RecallPrivacyInput{
			Domain:       WireDomainWork,
			OriginSpaces: []string{"life-space"},
		})
		if cls != RecallPrivacyOwnerPrivate {
			t.Fatalf("got %v, want RecallPrivacyOwnerPrivate for old Hub fallback", cls)
		}
	})
}
