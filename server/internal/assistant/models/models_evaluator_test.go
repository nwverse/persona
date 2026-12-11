package models

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestProfilePurposePreviewMatchesLiveAcrossTwoParents(t *testing.T) {
	// Exercise a deeper graph without changing the production catalog or record ownership.
	previous := ModelPurposes
	ModelPurposes = slices.Clone(ModelPurposes)
	t.Cleanup(func() { ModelPurposes = previous })
	triage := slices.IndexFunc(ModelPurposes, func(p ModelPurpose) bool { return p.ID == "inbox.triage" })
	ModelPurposes[triage].modelParent = "kb"

	const background = "launcher.background"
	pinned := assistantwire.ModelBinding{Provider: "legacy.ai", Model: "fixed-translation", Effort: "medium"}
	for _, tc := range []struct {
		name        string
		translation *assistantwire.ModelBinding
		keepTriage  bool
		want        assistantwire.ModelBinding
	}{
		{
			name:        "model-only inherits the prospective provider and parent effort",
			translation: &assistantwire.ModelBinding{Model: "custom-translation"},
			want:        assistantwire.ModelBinding{Provider: background, Model: "custom-translation", Effort: "low"},
		},
		{
			name:        "effort-only sees the prospective launcher model",
			translation: &assistantwire.ModelBinding{Effort: "medium"},
			want:        assistantwire.ModelBinding{Provider: background, Model: "profile-background", Effort: "medium"},
		},
		{
			name:        "the live middle record inherits the prospective grandparent",
			translation: &assistantwire.ModelBinding{Effort: "medium"},
			keepTriage:  true,
			want:        assistantwire.ModelBinding{Provider: background, Model: "screening-model", Effort: "medium"},
		},
		{
			name:        "empty resets the live override",
			translation: &assistantwire.ModelBinding{},
			want:        assistantwire.ModelBinding{Provider: background, Model: "profile-background", Effort: "low"},
		},
		{
			name: "missing leaves the live override alone",
			want: pinned,
		},
		{
			name:        "an explicit provider and model stay pinned",
			translation: &assistantwire.ModelBinding{Provider: "legacy.ai", Model: "selected-translation", Effort: "medium"},
			want:        assistantwire.ModelBinding{Provider: "legacy.ai", Model: "selected-translation", Effort: "medium"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, st := modelServiceL3(t)
			ctx := context.Background()
			f.hello.Models.AI = ai.Config{API: "responses", BaseURL: "https://example.invalid", APIKey: "fixture-key", Model: "legacy-background"}
			key, err := s.SealKey("background-test-key")
			if err != nil {
				t.Fatal(err)
			}
			putLaunchers(t, s, StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
				Name: "background", Kind: "api", API: "responses", BaseURL: "https://background.example.invalid", Model: "live-background",
			}, KeySealed: key})
			setModel(t, s, "inbox.triage", assistantwire.ModelBinding{Model: "screening-model"})
			setModel(t, s, PurposeTranslate, pinned)
			p := ModelProfile{ID: "planned", Name: "Planned",
				Purposes:  map[string]assistantwire.ModelBinding{"kb": {Provider: background}},
				Launchers: map[string]LauncherModels{"background": {Model: ProfileValue("profile-background")}},
			}
			if !tc.keepTriage {
				p.Purposes["inbox.triage"] = assistantwire.ModelBinding{Effort: "low"}
			}
			if tc.translation != nil {
				p.Purposes[PurposeTranslate] = *tc.translation
			}
			storeProfiles(t, st, p)
			before, puts := profileStoreSnapshot(st)
			preview := managedProfileM8(t, s, p.ID).PurposesResolved
			requireProfileStoreUnchanged(t, st, before, puts)
			translation, present := preview[PurposeTranslate]
			if present != (tc.translation != nil) {
				t.Fatalf("translation preview presence = %t for profile binding %v", present, tc.translation)
			}
			if present && (translation.Provider != tc.want.Provider || translation.Model != tc.want.Model || translation.Effort != tc.want.Effort) {
				t.Fatalf("translation preview = %+v, want %+v", translation, tc.want)
			}
			if _, err := s.ApplyModelProfile(ctx, p.ID, ProfileActor{}); err != nil {
				t.Fatal(err)
			}
			for id, planned := range preview {
				if got := purposeOf(t, s, id).EffectiveResolved; !reflect.DeepEqual(got, &planned) {
					t.Errorf("%s detail = %+v, preview was %+v", id, got, planned)
				}
			}
			b, err := s.ResolveModel(ctx, PurposeTranslate)
			if err != nil || b.Provider != tc.want.Provider || b.Effort != tc.want.Effort {
				t.Fatalf("live translation = %+v, %v; want %+v", b, err, tc.want)
			}
			if config, err := s.ApiConfig(ctx, b); err != nil || config.Model != tc.want.Model {
				t.Fatalf("live translation calls %q, %v; want %q", config.Model, err, tc.want.Model)
			}
			if _, err := s.RollbackModelProfile(ctx, ProfileActor{}); err != nil {
				t.Fatal(err)
			}
			if b, err := s.ResolveModel(ctx, PurposeTranslate); err != nil || b != pinned {
				t.Errorf("rolled back translation = %+v, %v; want %+v", b, err, pinned)
			}
		})
	}
}

func TestUnversionedModelCatalogContract(t *testing.T) {
	wantCategories := []string{"assistant", "agent.new", "kb", "inbox.triage", "agent.delegate", "translate"}
	if !slices.Equal(ModelCategoryIDs, wantCategories) {
		t.Fatalf("profile categories = %v, want %v", ModelCategoryIDs, wantCategories)
	}
	want := []struct {
		id, parent, kind, launch string
		uses                     int
	}{
		{"assistant", "", "launcher", "headless", 4},
		{"agent.new", "", "launcher", "engine", 2},
		{"kb", "", "api", "", 6},
		{"inbox.triage", "", "api", "", 3},
		{"agent.delegate", "", "api", "", 1},
		{"translate", "", "api", "", 1},
		{"inbox.agent", "agent.new", "launcher", "headless", 0},
		{"lark.agent", "assistant", "launcher", "headless", 0},
		{"assistant.supervise", "assistant", "launcher", "headless", 0},
		{"meeting.room", "assistant", "launcher", "headless", 0},
		{"meeting.minutes", "kb", "api", "", 0},
		{"assistant.main", "assistant", "launcher", "headless", 0},
		{"review.code", "", "launcher", "engine", 1},
		{"review.plan", "", "api", "", 1},
	}
	s, _, _ := modelService(t)
	var view struct{ Purposes []json.RawMessage }
	if err := json.Unmarshal(getJSON(t, s, "/api/v1/model-config"), &view); err != nil {
		t.Fatal(err)
	}
	if len(view.Purposes) != len(want) {
		t.Fatalf("got %d catalog rows, want %d", len(view.Purposes), len(want))
	}
	for i, w := range want {
		var row ModelPurpose
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(view.Purposes[i], &row); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(view.Purposes[i], &keys); err != nil {
			t.Fatal(err)
		}
		category := w.id
		if w.parent != "" {
			category = w.parent
		}
		if row.ID != w.id || row.CategoryID != category || row.Parent != w.parent || row.Kind != w.kind || row.Launch != w.launch ||
			len(row.Uses) != w.uses || len(row.Fields) == 0 || (keys["uses"] != nil) != (w.uses > 0) || (keys["parent"] != nil) != (w.parent != "") {
			t.Errorf("catalog row %d for %s changed: %s", i, w.id, view.Purposes[i])
		}
	}
}
