package externalbindingadapt

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestWatchInputNormalizesTagsAndDebounceSeconds(t *testing.T) {
	got, err := WatchInput(assistantwire.ExternalWatchInput{
		Title:       "Listen groups",
		ExternalRef: assistantwire.ExternalRef{Provider: "lark"},
		PreFilter: assistantwire.ExternalPreFilter{
			Kinds: []string{"group"},
			Tags: map[string][]string{
				" Feed_Group ": {" listen ", "listen", "vip"},
				"region":       {"cn"},
			},
		},
		OnMatch:         assistantwire.ExternalWatchActionWake,
		DebounceSeconds: 90,
	})
	if err != nil {
		t.Fatalf("WatchInput failed: %v", err)
	}
	if got.DebounceSeconds != 90 {
		t.Fatalf("DebounceSeconds = %d, want 90", got.DebounceSeconds)
	}
	if !slices.Equal(got.PreFilter.Tags["feed_group"], []string{"listen", "vip"}) {
		t.Fatalf("feed_group tags = %+v", got.PreFilter.Tags)
	}
	if !slices.Equal(got.PreFilter.Tags["region"], []string{"cn"}) {
		t.Fatalf("region tags = %+v", got.PreFilter.Tags)
	}
}

func TestWatchInputRejectsInvalidTagsAndDebounceCombinations(t *testing.T) {
	base := assistantwire.ExternalWatchInput{
		ExternalRef: assistantwire.ExternalRef{Provider: "lark"},
		OnMatch:     assistantwire.ExternalWatchActionNotify,
	}
	cases := []struct {
		name   string
		mutate func(*assistantwire.ExternalWatchInput)
	}{
		{"empty tag value slice", func(in *assistantwire.ExternalWatchInput) {
			in.PreFilter.Tags = map[string][]string{"feed_group": {}}
		}},
		{"blank tag value", func(in *assistantwire.ExternalWatchInput) {
			in.PreFilter.Tags = map[string][]string{"feed_group": {"   "}}
		}},
		{"invalid tag key", func(in *assistantwire.ExternalWatchInput) {
			in.PreFilter.Tags = map[string][]string{"bad key!": {"listen"}}
		}},
		{"duplicate normalized tag key", func(in *assistantwire.ExternalWatchInput) {
			in.PreFilter.Tags = map[string][]string{"Feed_Group": {"a"}, "feed_group": {"b"}}
		}},
		{"negative debounce", func(in *assistantwire.ExternalWatchInput) {
			in.DebounceSeconds = -1
		}},
		{"debounce over max", func(in *assistantwire.ExternalWatchInput) {
			in.DebounceSeconds = 3601
		}},
		{"delay combined with debounce", func(in *assistantwire.ExternalWatchInput) {
			in.DelaySeconds = 30
			in.DebounceSeconds = 90
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := base
			tc.mutate(&in)
			if _, err := WatchInput(in); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}
