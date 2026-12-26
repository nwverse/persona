package uiplacementscatalog_test

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementscatalog"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../../../../..")
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func TestGeneratedFilesAreUpToDate(t *testing.T) {
	files, err := uiplacementscatalog.GeneratedFiles()
	if err != nil {
		t.Fatal(err)
	}
	root := repoRoot(t)
	update := os.Getenv("UPDATE_UI_CATALOG") == "1"
	for _, file := range files {
		full := filepath.Join(root, filepath.FromSlash(file.Path()))
		if update {
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, file.Content(), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(full)
		if err != nil {
			t.Fatalf("%s: %v (run UPDATE_UI_CATALOG=1 go test ./internal/assistant/uiplacements/uiplacementscatalog -run TestGeneratedFilesAreUpToDate)", file.Path(), err)
		}
		if !bytes.Equal(want, file.Content()) {
			t.Errorf("%s is out of date; regenerate with UPDATE_UI_CATALOG=1 go test ./internal/assistant/uiplacements/uiplacementscatalog -run TestGeneratedFilesAreUpToDate", file.Path())
		}
	}
}

func TestCatalogInvariants(t *testing.T) {
	cat := uiplacementscatalog.PublicCatalog()
	if cat.SchemaVersion() != 1 {
		t.Fatalf("schema version = %d, want 1", cat.SchemaVersion())
	}
	regions := cat.Regions()
	if len(regions) == 0 {
		t.Fatal("catalog has no regions")
	}
	seenRegions := map[assistantwire.UIPlacementRegionID]bool{}
	allEntries := map[assistantwire.UIPlacementRegionID]map[assistantwire.UIPlacementID]bool{}
	for _, region := range regions {
		rid := region.RegionID()
		if seenRegions[rid] {
			t.Fatalf("duplicate region %s", rid)
		}
		seenRegions[rid] = true
		if region.Domain() == "" {
			t.Errorf("%s: missing domain", rid)
		}
		entries := map[assistantwire.UIPlacementID]uiplacementscatalog.EntryDef{}
		allEntries[rid] = map[assistantwire.UIPlacementID]bool{}
		for _, entry := range region.Entries() {
			if _, dup := entries[entry.ID()]; dup {
				t.Fatalf("%s: duplicate entry %s", rid, entry.ID())
			}
			entries[entry.ID()] = entry
			allEntries[rid][entry.ID()] = true
		}
		for _, scope := range region.Scopes() {
			sr, _ := region.Scope(scope)
			rel, ok := sr.Released()
			if !ok {
				t.Errorf("%s %s: missing released region state", rid, scope)
				continue
			}
			var supported []assistantwire.UIPlacementID
			for _, entry := range region.Entries() {
				if _, ok := entry.Scope(scope); ok {
					supported = append(supported, entry.ID())
				}
			}
			gotOrder := rel.Order()
			slices.Sort(gotOrder)
			wantSorted := slices.Clone(supported)
			slices.Sort(wantSorted)
			if !slices.Equal(gotOrder, wantSorted) {
				t.Errorf("%s %s: released order %v does not match supported entries %v", rid, scope, rel.Order(), supported)
			}
		}
	}

	// Verify presets reference only real catalog regions and entries.
	for _, preset := range uiplacementscatalog.PublicPresets() {
		for _, bucket := range preset.Overrides {
			regionEntries, ok := allEntries[bucket.RegionID]
			if !ok {
				t.Errorf("preset %s references unknown region %s", preset.ID, bucket.RegionID)
				continue
			}
			for _, entry := range bucket.Entries {
				if !regionEntries[entry.ID] {
					t.Errorf("preset %s references unknown entry %s in %s", preset.ID, entry.ID, bucket.RegionID)
				}
			}
		}
	}

	// Verify web:compact header released vs recommended separation (no legacy parity hack needed).
	header, ok := cat.Region(uiplacementscatalog.ConversationHeader)
	if !ok {
		t.Fatal("missing conversation header region")
	}
	for _, entry := range header.Entries() {
		switch entry.ID() {
		case uiplacementscatalog.ConversationLocate, uiplacementscatalog.ConversationOverview, uiplacementscatalog.ConversationNewChat:
			se, ok := entry.Scope("web:compact")
			if !ok || se.Released().Visibility() != assistantwire.UIPlacementVisibilityPinned || se.Recommended().Visibility() != assistantwire.UIPlacementVisibilityMore {
				t.Errorf("%s web:compact = %+v, want released=pinned recommended=more", entry.ID(), se)
			}
		}
	}
}

func TestReleasedForHostMatchesDecoderContractForAllFiveHosts(t *testing.T) {
	source := uiplacementscatalog.DefaultReleasedSource()
	editable := func(v assistantwire.UIPlacementVisibility) bool {
		return v == assistantwire.UIPlacementVisibilityPinned ||
			v == assistantwire.UIPlacementVisibilityMore ||
			v == assistantwire.UIPlacementVisibilityHidden
	}
	for _, host := range assistantwire.UIPlacementHosts {
		buckets := source.ReleasedForHost(host)
		if len(buckets) == 0 {
			t.Fatalf("host %s returned empty released buckets", host)
		}
		type targetKey struct {
			scope  assistantwire.UIPlacementScope
			region assistantwire.UIPlacementRegionID
			mount  assistantwire.UIPlacementMountID
		}
		seenTargets := map[targetKey]bool{}
		for _, b := range buckets {
			if b.Scope == "" || b.RegionID == "" {
				t.Fatalf("host %s: empty scope or region in bucket %+v", host, b)
			}
			tk := targetKey{scope: b.Scope, region: b.RegionID, mount: b.Mount}
			if seenTargets[tk] {
				t.Fatalf("host %s: duplicate released bucket for %+v", host, tk)
			}
			seenTargets[tk] = true
			if !b.CountRule.Valid() {
				t.Fatalf("host %s %+v: invalid count_rule %q", host, tk, b.CountRule)
			}
			if b.Limit != nil && *b.Limit < 0 {
				t.Fatalf("host %s %+v: negative limit %d", host, tk, *b.Limit)
			}
			if b.Indent != nil {
				if !b.Indent.Anchor.Valid() {
					t.Fatalf("host %s %+v: invalid indent anchor %q", host, tk, b.Indent.Anchor)
				}
				if b.Indent.HeadingUnits != nil && *b.Indent.HeadingUnits < 0 {
					t.Fatalf("host %s %+v: negative heading_units", host, tk)
				}
				if b.Indent.RowUnits != nil && *b.Indent.RowUnits < 0 {
					t.Fatalf("host %s %+v: negative row_units", host, tk)
				}
			}
			seenEntries := map[assistantwire.UIPlacementID]bool{}
			for _, e := range b.Entries {
				if e.ID == "" || seenEntries[e.ID] {
					t.Fatalf("host %s %+v: empty or duplicate entry %q", host, tk, e.ID)
				}
				seenEntries[e.ID] = true
				if !editable(e.Visibility) {
					t.Fatalf("host %s %+v %s: non-editable visibility %q", host, tk, e.ID, e.Visibility)
				}
				if e.Source != assistantwire.UIPlacementResolvedSourceReleased {
					t.Fatalf("host %s %+v %s: source = %q, want released", host, tk, e.ID, e.Source)
				}
			}
		}
		if host == assistantwire.UIPlacementHostWeb {
			// Verify multi-mount buckets on core/message.more (desktop vs context).
			var foundDesktop, foundContext bool
			for _, b := range buckets {
				if b.Scope == "web:regular" && b.RegionID == "core/message.more" && b.Mount == "desktop" {
					foundDesktop = true
					for _, e := range b.Entries {
						if e.ID == "core/message.promote-side-question" && e.Visibility != assistantwire.UIPlacementVisibilityPinned {
							t.Errorf("desktop promote-side-question = %q, want pinned", e.Visibility)
						}
						if e.ID == "core/message.send-to-parent" && e.Visibility != assistantwire.UIPlacementVisibilityPinned {
							t.Errorf("desktop send-to-parent = %q, want pinned", e.Visibility)
						}
					}
				}
				if b.Scope == "web:regular" && b.RegionID == "core/message.more" && b.Mount == "context" {
					foundContext = true
					for _, e := range b.Entries {
						if e.ID == "core/message.promote-side-question" && e.Visibility != assistantwire.UIPlacementVisibilityHidden {
							t.Errorf("context promote-side-question = %q, want hidden", e.Visibility)
						}
						if e.ID == "core/message.send-to-parent" && e.Visibility != assistantwire.UIPlacementVisibilityMore {
							t.Errorf("context send-to-parent = %q, want more", e.Visibility)
						}
					}
				}
			}
			if !foundDesktop || !foundContext {
				t.Errorf("expected desktop and context mount buckets for core/message.more (desktop=%v, context=%v)", foundDesktop, foundContext)
			}
		}
	}
	if got := source.ReleasedForHost("unknown"); got != nil {
		t.Errorf("unknown host returned %d buckets, want nil", len(got))
	}
}

func TestPlanningSeamsComeFromCatalog(t *testing.T) {
	source := uiplacementscatalog.DefaultReleasedSource()
	fold := source.LegacyFoldTarget()
	if fold == nil || fold.Scope != "global" || fold.RegionID != uiplacementscatalog.MessageProcessBlocks || fold.ID != uiplacementscatalog.MessageBackgroundActivity {
		t.Fatalf("unexpected legacy fold target: %+v", fold)
	}
	if got := source.PresetGlobalEntries(uiplacementscatalog.CompactFocusPresetID); !slices.Equal(got, []assistantwire.UIPlacementID{uiplacementscatalog.MessageBackgroundActivity}) {
		t.Fatalf("compact_focus global entries = %+v, want [%s]", got, uiplacementscatalog.MessageBackgroundActivity)
	}
	globalPreset := source.PresetGlobalTargets(uiplacementscatalog.CompactFocusPresetID)
	if !slices.Equal(globalPreset, []assistantwire.UIPlacementTarget{*fold}) {
		t.Fatalf("compact_focus global targets = %+v, want [%+v]", globalPreset, *fold)
	}
	if got := source.ProtectedEntries(); len(got) != 0 {
		t.Fatalf("protected entries = %+v, want empty (answer-body is visibility-locked, not immovable)", got)
	}
	wantLocked := []assistantwire.UIPlacementTarget{{
		Scope:    "global",
		RegionID: uiplacementscatalog.MessageProcessBlocks,
		ID:       "core/message.answer-body",
	}}
	if got := source.VisibilityLockedEntries(); !slices.Equal(got, wantLocked) {
		t.Fatalf("visibility-locked entries = %+v, want %+v", got, wantLocked)
	}
}
