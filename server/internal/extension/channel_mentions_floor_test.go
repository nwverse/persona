package extension

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/channel"
)

// olderHubChannel is channel.Item as the last hub before accepts_mentions_from (v0.33.0) decodes it. Keep it frozen: it
// stands for hubs already installed.
type olderHubChannel struct {
	ID             string               `json:"id"`
	Name           string               `json:"name"`
	Kind           channel.Kind         `json:"kind"`
	Connector      string               `json:"connector,omitempty"`
	Bind           channel.Bind         `json:"bind,omitempty"`
	Description    string               `json:"description,omitempty"`
	OwnerReply     bool                 `json:"owner_reply,omitempty"`
	DefaultPurpose string               `json:"default_purpose,omitempty"`
	SendTools      []string             `json:"send_tools,omitempty"`
	Capabilities   channel.Capabilities `json:"capabilities"`
}

// mentionTrustValues are the values of accepts_mentions_from this hub decodes. An older hub refuses the key with any.
var mentionTrustValues = []any{[]string{"friend"}, []string{}, nil}

// mentionManifest is a channel extension for the hubs of the range persona, with channel fields added.
func mentionManifest(tb rapid.TB, persona string, fields map[string]any) []byte {
	tb.Helper()
	item := map[string]any{"id": "examplechat", "name": "Example Chat", "kind": "im", "owner_reply": true,
		"send_tools": []string{"example_send"}, "capabilities": map[string]any{"format": "markdown"}}
	for name, value := range fields {
		item[name] = value
	}
	engines := map[string]any{"extension_protocol": 1}
	if persona != "" {
		engines["persona"] = persona
	}
	raw, err := json.Marshal(map[string]any{
		"manifest_version": 1, "id": "example", "name": "Example", "version": "1.0.0", "engines": engines,
		"runtime":           map[string]any{"command": map[string]string{"linux-amd64": "example"}, "rpc": "stdio"},
		"activation_events": []string{"on_startup"},
		"contributes":       map[string]any{"channel": []any{item}},
	})
	if err != nil {
		tb.Fatal(err)
	}
	return raw
}

// readByOlderHub decodes the manifest's channels as a hub from before the field does.
func readByOlderHub(t *testing.T, raw []byte) ([]olderHubChannel, error) {
	t.Helper()
	var m struct {
		Contributes map[string]json.RawMessage `json:"contributes"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	var items []olderHubChannel
	err := strict(m.Contributes["channel"], &items)
	return items, err
}

// An extension without the list is the same to both hubs, whatever it says about engines. One with the list is refused
// by the older hub, so this hub only takes it when the manifest keeps itself away from such hubs.
func TestOlderHubsKeepChannelsWithoutAMentionTrustList(t *testing.T) {
	for _, persona := range []string{"", ">=202611050000", "<209912312359"} {
		raw := mentionManifest(t, persona, nil)
		m, err := Parse(raw)
		if err != nil {
			t.Fatalf("engines %q: %v", persona, err)
		}
		items, err := readByOlderHub(t, raw)
		if err != nil || len(items) != 1 || items[0].ID != "examplechat" {
			t.Fatalf("engines %q: an older hub reads %+v, %v", persona, items, err)
		}
		// What this hub writes back for such a channel has no new key either.
		written, err := json.Marshal(m.Channels())
		if err != nil {
			t.Fatal(err)
		}
		if err := strict(written, &items); err != nil {
			t.Fatalf("an older hub refuses what this one writes: %v", err)
		}
	}
	for _, list := range mentionTrustValues {
		raw := mentionManifest(t, fmt.Sprintf(">=%d", acceptsMentionsFromBuild), map[string]any{"accepts_mentions_from": list})
		if _, err := readByOlderHub(t, raw); err == nil || !strings.Contains(err.Error(), "accepts_mentions_from") {
			t.Fatalf("the frozen older hub takes the field: %v", err)
		}
	}
}

func TestMentionTrustListNeedsAHubFloor(t *testing.T) {
	first := int64(acceptsMentionsFromBuild)
	for _, tc := range []struct {
		name, persona string
		ok            bool
	}{
		{"no range", "", false},
		{"only an upper bound", "<209912312359", false},
		{"one build too low", fmt.Sprintf(">=%d", first-1), false},
		{"the first build", fmt.Sprintf(">=%d", first), true},
		{"later, with an upper bound", fmt.Sprintf(">=%d <209912312359", first+1), true},
		{"the higher lower bound counts", fmt.Sprintf(">=1 >=%d", first), true},
		{"a range no hub is in", fmt.Sprintf(">=%d <%d", first, first), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, list := range mentionTrustValues {
				raw := mentionManifest(t, tc.persona, map[string]any{"accepts_mentions_from": list})
				_, err := Parse(raw)
				if (err == nil) != tc.ok || err != nil && !strings.Contains(err.Error(), "engines.persona") {
					t.Fatalf("list %v: %v, want accepted %v", list, err, tc.ok)
				}
				// An installed extension keeps loading: the check is for what a hub takes in.
				if _, err := ParseStored(raw); err != nil {
					t.Fatalf("list %v: a stored manifest no longer loads: %v", list, err)
				}
			}
		})
	}
}

// A key that leaves no list behind once decoded, or that only encoding/json's loose matching reads, still keeps the package
// off older hubs, in whichever channel it is.
func TestMentionTrustKeyCountsWithoutAList(t *testing.T) {
	const plain = `{"id":"firstchat","name":"First","kind":"im","capabilities":{}}`
	for _, field := range []string{
		`"accepts_mentions_from":null`,
		`"accepts_mentions_from" : null `,
		`"accepts_mentions_from":[]`,
		`"Accepts_Mentions_From":null`,
		`"ACCEPTS_MENTIONS_FROM":["friend"]`,
		`"accepts_mentions_from":["friend"],"accepts_mentions_from":null`,
		`"\u0061ccepts_mentions_from":null`,
	} {
		t.Run(field, func(t *testing.T) {
			manifest := func(persona string) []byte {
				return []byte(`{"manifest_version":1,"id":"example","name":"Example","version":"1.0.0","engines":{` + persona +
					`"extension_protocol":1},"runtime":{"command":{"linux-amd64":"example"},"rpc":"stdio"},` +
					`"activation_events":["on_startup"],"contributes":{"channel":[` + plain +
					`,{"id":"examplechat","name":"Example","kind":"im",` + field + `,"capabilities":{}}]}}`)
			}
			raw := manifest("")
			if _, err := readByOlderHub(t, raw); err == nil {
				t.Fatal("the frozen older hub takes the field")
			}
			if _, err := Parse(raw); err == nil || !strings.Contains(err.Error(), "accepts_mentions_from requires") {
				t.Fatalf("without a lower bound: %v", err)
			}
			if _, err := Parse(manifest(fmt.Sprintf(`"persona":">=%d",`, acceptsMentionsFromBuild))); err != nil {
				t.Fatalf("with the lower bound: %v", err)
			}
		})
	}
}

// For any two bounds and any value, the field is taken exactly when no hub from before it is in the range and some hub is.
func TestMentionTrustListFloorProperty(t *testing.T) {
	near := rapid.Int64Range(acceptsMentionsFromBuild-2, acceptsMentionsFromBuild+2)
	build := rapid.OneOf(near, near, rapid.Int64Range(1, 1<<62))
	rapid.Check(t, func(rt *rapid.T) {
		var bounds []string
		from, until := int64(1), int64(1<<63-1)
		if rapid.IntRange(0, 4).Draw(rt, "has lower") != 0 {
			from = build.Draw(rt, "lower")
			bounds = append(bounds, fmt.Sprintf(">=%d", from))
		}
		if rapid.Bool().Draw(rt, "has upper") {
			until = build.Draw(rt, "upper")
			bounds = append(bounds, fmt.Sprintf("<%d", until))
		}
		persona := strings.Join(rapid.Permutation(bounds).Draw(rt, "order"), " ")
		_, err := Parse(mentionManifest(rt, persona, map[string]any{
			"accepts_mentions_from": rapid.SampledFrom(mentionTrustValues).Draw(rt, "value")}))
		if want := from >= acceptsMentionsFromBuild && from < until; (err == nil) != want {
			rt.Fatalf("engines.persona %q: %v, want accepted %v", persona, err, want)
		}
		if _, err := Parse(mentionManifest(rt, persona, nil)); err != nil {
			rt.Fatalf("engines.persona %q without the list: %v", persona, err)
		}
	})
}

// The publisher refuses a manifest the hub would refuse. The comparison is here because the extension repository guards
// check out scripts/ without server/.
func TestHubAndPublisherAskForTheSameBuild(t *testing.T) {
	source, err := os.ReadFile("../../../scripts/extensions/catalog.py")
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("\nACCEPTS_MENTIONS_FROM_BUILD = %d\n", acceptsMentionsFromBuild); !strings.Contains(string(source), want) {
		t.Fatalf("scripts/extensions/catalog.py has no line %q", strings.TrimSpace(want))
	}
}

// The marketplace keeps the release from before the list for hubs that cannot read it, and refuses a release that has
// the list and would be offered to them.
func TestMarketKeepsTheLegacyPackageForOlderHubs(t *testing.T) {
	first := int64(acceptsMentionsFromBuild)
	trusting := func(m map[string]any) {
		m["contributes"] = map[string]any{"channel": []any{map[string]any{"id": "examplechat", "name": "Example Chat",
			"kind": "im", "accepts_mentions_from": []string{"friend"}, "capabilities": map[string]any{}}}}
	}
	legacy := testMarketRelease(t, "1.0.0", "", nil)
	floored := testMarketRelease(t, "1.1.0", fmt.Sprintf(">=%d", first), trusting)
	unfloored := testMarketRelease(t, "1.1.0", "", trusting)
	for _, tc := range []struct {
		name     string
		release  MarketRelease
		build    int64
		version  string
		warnings int
	}{
		{"older hub", floored, first - 1, "1.0.0", 0},
		{"first hub with the field", floored, first, "1.1.0", 0},
		{"release without a floor, older hub", unfloored, first - 1, "1.0.0", 1},
		{"release without a floor, newer hub", unfloored, first, "1.0.0", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ix, warnings, err := ParseIndexForBuild(releaseCatalog(t, legacy, tc.release), tc.build)
			if err != nil || len(ix.Extensions) != 1 || len(warnings) != tc.warnings {
				t.Fatalf("index %+v, warnings %v, error %v", ix, warnings, err)
			}
			if got := ix.Extensions[0].Parsed.Version; got != tc.version {
				t.Fatalf("offers %s, want %s", got, tc.version)
			}
		})
	}
}
