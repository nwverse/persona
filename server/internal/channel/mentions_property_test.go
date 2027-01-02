package channel

import (
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// mentionListRules are the limits of accepts_mentions_from as schema/extension/manifest.schema.json states them, so the
// parser is checked against the published contract and not against its own constants.
type mentionListRules struct {
	id     *regexp.Regexp
	most   int
	unique bool
}

func readMentionListRules(t *testing.T) mentionListRules {
	t.Helper()
	raw, err := os.ReadFile("../../../schema/extension/manifest.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Defs struct {
			ID struct {
				Pattern string `json:"pattern"`
			} `json:"ID"`
			ChannelItem struct {
				Properties struct {
					List struct {
						MaxItems    int  `json:"maxItems"`
						UniqueItems bool `json:"uniqueItems"`
						Items       struct {
							Ref string `json:"$ref"`
						} `json:"items"`
					} `json:"accepts_mentions_from"`
				} `json:"properties"`
			} `json:"ChannelItem"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	list := schema.Defs.ChannelItem.Properties.List
	if schema.Defs.ID.Pattern == "" || list.MaxItems != 8 || !list.UniqueItems || list.Items.Ref != "#/$defs/ID" {
		t.Fatalf("the schema no longer limits accepts_mentions_from to 8 unique extension ids: %+v", schema.Defs)
	}
	return mentionListRules{id: regexp.MustCompile(schema.Defs.ID.Pattern), most: list.MaxItems, unique: list.UniqueItems}
}

func (r mentionListRules) allow(list []string) bool {
	distinct := slices.Compact(slices.Sorted(slices.Values(list)))
	return len(list) <= r.most && (!r.unique || len(distinct) == len(list)) &&
		!slices.ContainsFunc(list, func(id string) bool { return !r.id.MatchString(id) })
}

func channelTrusting(list []string) Item {
	return Item{ID: "examplechat", Name: "Example Chat", Kind: KindIM, AcceptsMentionsFrom: list,
		Capabilities: Capabilities{Format: FormatMarkdown}}
}

// checkMentionList holds the parser to the schema for one list, and a list it takes to exact membership.
func checkMentionList(t rapid.TB, rules mentionListRules, list []string, probe string) {
	t.Helper()
	before := slices.Clone(list)
	item := channelTrusting(list)
	err := item.Validate()
	if (err == nil) != rules.allow(list) {
		t.Fatalf("Validate(%q) = %v, the schema allows it: %v", list, err, rules.allow(list))
	}
	if !slices.Equal(list, before) {
		t.Fatalf("Validate changed the list: %q, was %q", list, before)
	}
	if err != nil {
		return
	}
	if got := item.AcceptsMentionFrom(probe); got != slices.Contains(list, probe) {
		t.Fatalf("%q trusts %q = %v", list, probe, got)
	}
	for _, id := range list {
		if !item.AcceptsMentionFrom(id) {
			t.Fatalf("%q does not trust its own %q", list, id)
		}
	}
}

// Lists that a parser with one check dropped (length, duplicates, either end of the id pattern) lets through, and the
// edges next to them.
func TestMentionListBoundaries(t *testing.T) {
	rules := readMentionListRules(t)
	eight := []string{"a", "b", "c", "d", "e", "f", "g", "0"}
	for _, tc := range []struct {
		name string
		list []string
		ok   bool
	}{
		{"absent", nil, true},
		{"empty", []string{}, true},
		{"one character", []string{"0"}, true},
		{"32 characters", []string{strings.Repeat("a", 32)}, true},
		{"33 characters", []string{strings.Repeat("a", 33)}, false},
		{"eight", eight, true},
		{"nine", append(slices.Clone(eight), "h"), false},
		{"nine with a duplicate", append(slices.Clone(eight), "a"), false},
		{"duplicates next to each other", []string{"a", "a"}, false},
		{"duplicates apart", []string{"a", "b", "a"}, false},
		{"empty id", []string{""}, false},
		{"empty id after a valid one", []string{"a", ""}, false},
		{"uppercase", []string{"A"}, false},
		{"uppercase inside", []string{"aB"}, false},
		{"hyphen first", []string{"-a"}, false},
		{"underscore first", []string{"_a"}, false},
		{"hyphen and underscore last", []string{"a-", "a_"}, true},
		{"space before", []string{" a"}, false},
		{"space after", []string{"a "}, false},
		{"line break after", []string{"a\n"}, false},
		{"fullwidth letter", []string{"ａ"}, false},
		{"invalid UTF-8", []string{"a\xff"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if rules.allow(tc.list) != tc.ok {
				t.Fatalf("the schema allows %q: %v, want %v", tc.list, !tc.ok, tc.ok)
			}
			checkMentionList(t, rules, tc.list, "a")
		})
	}
}

// For any list of 0 to 16 ids, valid or broken in any way, in any order and with any duplicates, the parser takes
// exactly what the schema allows.
func TestMentionListProperty(t *testing.T) {
	rules := readMentionListRules(t)
	valid := rapid.StringMatching(`[a-z0-9][a-z0-9_-]{0,31}`)
	edge := rapid.SampledFrom([]string{"", "", "-", "_", "A", ".", " ", "\n", "\x00", "é"})
	broken := rapid.OneOf(
		rapid.Custom(func(t *rapid.T) string {
			return edge.Draw(t, "before") + rapid.StringMatching(`[a-z0-9][a-z0-9_-]{0,3}`).Draw(t, "id") + edge.Draw(t, "after")
		}),
		rapid.StringMatching(`[A-Za-z0-9_. \t\n-]{0,4}`),
		rapid.StringMatching(`[a-z0-9_-]{31,34}`),
		rapid.String(),
	)
	id := rapid.OneOf(valid, valid, broken)
	rapid.Check(t, func(rt *rapid.T) {
		var list []string
		switch rapid.SampledFrom([]string{"valid", "one broken", "duplicated", "any"}).Draw(rt, "shape") {
		case "valid":
			list = rapid.SliceOfNDistinct(valid, 0, 16, rapid.ID[string]).Draw(rt, "list")
		case "one broken":
			list = rapid.SliceOfNDistinct(valid, 0, 8, rapid.ID[string]).Draw(rt, "list")
			at := rapid.IntRange(0, len(list)).Draw(rt, "at")
			list = slices.Insert(list, at, broken.Draw(rt, "broken"))
		case "duplicated":
			pool := rapid.SliceOfN(valid, 1, 8).Draw(rt, "pool")
			list = rapid.SliceOfN(rapid.SampledFrom(pool), 0, 16).Draw(rt, "list")
		default:
			list = rapid.SliceOfN(id, 0, 16).Draw(rt, "list")
		}
		checkMentionList(rt, rules, list, id.Draw(rt, "probe"))
	})
}
