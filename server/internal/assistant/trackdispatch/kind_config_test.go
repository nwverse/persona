package trackdispatch_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/trackdispatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestKindConfigKeepsValidationAndNormalization(t *testing.T) {
	schemaErr := errors.New("new schema")
	usageErr := errors.New("looser usage")
	categories := func(cats []string) ([]string, bool) {
		for _, cat := range cats {
			if cat != "finance" {
				return nil, false
			}
		}
		return cats, true
	}
	normal := func(c assistantwire.TrackKindConfig) (assistantwire.TrackKindConfig, error) {
		return trackdispatch.NormalKindConfig(c, []string{"space"}, func(icon string) bool { return icon == "" }, categories, func(assistantwire.TrackUsageRule) error { return usageErr }, schemaErr)
	}
	valid := assistantwire.TrackKindConfig{Template: "space", Context: "track", Supervision: "none", Assembly: "track", Attention: assistantwire.TrackAttention{PushCap: "P0", DeepDefault: "quick", EnterMode: "none"}}
	got, err := normal(valid)
	if err != nil || got.Schema != assistantwire.TrackKindSchema || got.DefaultCategories == nil || got.TagFocus == nil || got.Channels == nil || got.Rhythms == nil || got.Usage == nil {
		t.Fatal(got, err)
	}
	for _, change := range []struct {
		name, match string
		edit        func(*assistantwire.TrackKindConfig)
	}{
		{"schema", "new schema", func(c *assistantwire.TrackKindConfig) { c.Schema = assistantwire.TrackKindSchema + 1 }},
		{"category", "default_categories", func(c *assistantwire.TrackKindConfig) { c.DefaultCategories = []string{"unknown"} }},
		{"rhythm", "cron", func(c *assistantwire.TrackKindConfig) {
			c.Rhythms = []assistantwire.TrackRhythm{{Title: "Check", Prompt: "Review", Cron: "invalid", TopicPolicy: "new"}}
		}},
		{"usage", "looser usage", func(c *assistantwire.TrackKindConfig) {
			c.Usage = []assistantwire.TrackUsageRule{{Category: "finance"}}
		}},
		{"icon", "sidebar.icon", func(c *assistantwire.TrackKindConfig) { c.Sidebar.Icon = "bad" }},
	} {
		t.Run(change.name, func(t *testing.T) {
			c := valid
			change.edit(&c)
			if _, err := normal(c); err == nil || !strings.Contains(err.Error(), change.match) {
				t.Fatal(err)
			}
		})
	}
	if _, err := trackdispatch.ParseKindConfig([]byte(`{"unknown":true}`), normal, schemaErr); err == nil {
		t.Fatal("unknown stored fields accepted")
	}
	effective, err := trackdispatch.EffectiveTrackConfig(got, "space", []string{"finance"}, nil, normal, categories)
	if err != nil || len(effective.DefaultCategories) != 1 || effective.DefaultCategories[0] != "finance" {
		t.Fatal(effective, err)
	}
}
