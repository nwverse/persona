package extension

import (
	"fmt"
	"reflect"
	"testing"
)

// accepts_mentions_from is a wake-authorization claim on a channel contribution. It must not change what the user
// agrees to at install or upgrade: neither the consent digest, the permission summary lines nor the
// reauthorization decision may see it. Adding or removing the list on an existing channel keeps the same channel id.
func TestAcceptsMentionsFromIsNotPartOfPermissions(t *testing.T) {
	manifest := func(list []string) []byte {
		return with(t, func(m map[string]any) {
			m["activation_events"] = []any{"on_startup"}
			m["engines"].(map[string]any)["persona"] = fmt.Sprintf(">=%d", acceptsMentionsFromBuild)
			channelItem := map[string]any{
				"id":   "examplechat",
				"name": "Example Chat",
				"kind": "im",
				"capabilities": map[string]any{
					"format": "markdown",
				},
			}
			if list != nil {
				channelItem["accepts_mentions_from"] = list
			}
			m["contributes"] = map[string]any{"channel": []any{channelItem}}
		})
	}

	without := mustParse(t)(manifest(nil))
	added := mustParse(t)(manifest([]string{"larkx"}))
	removed := mustParse(t)(manifest([]string{}))

	if got := added.Channels(); len(got) != 1 || !got[0].AcceptsMentionFrom("larkx") {
		t.Fatalf("the manifest field did not parse into the channel item: %+v", got)
	}
	if len(removed.Channels()[0].AcceptsMentionsFrom) != 0 {
		t.Fatalf("an empty list must decode as absent: %+v", removed.Channels()[0].AcceptsMentionsFrom)
	}

	// The consent digest is byte-identical whether the claim is absent, present or emptied.
	if Digest(without) != Digest(added) || Digest(without) != Digest(removed) {
		t.Fatalf("accepts_mentions_from changed the permission digest:\nwithout=%s\nadded=%s\nremoved=%s",
			Digest(without), Digest(added), Digest(removed))
	}

	// The permission summary lines are identical (the channel line names only the channel name).
	if !reflect.DeepEqual(Explain(without), Explain(added)) {
		t.Fatalf("permission summary changed:\nwithout=%+v\nadded=%+v", Explain(without), Explain(added))
	}
	if !reflect.DeepEqual(Explain(without), Explain(removed)) {
		t.Fatalf("emptying accepts_mentions_from changed the permission summary:\n%+v", Explain(removed))
	}

	// Neither the generic upgrade comparison nor the digest-based one asks the owner to reauthorize.
	current := installedForConsent(without)
	if MorePermissions(current, added) {
		t.Fatal("adding accepts_mentions_from triggered a MorePermissions reauthorization")
	}
	if AutoUpgradeNeedsConsent(current, added) {
		t.Fatal("adding accepts_mentions_from triggered an auto-upgrade consent prompt")
	}
	if len(newChannels(without, added)) != 0 {
		t.Fatal("the channel id did not change, so it is not a new consented channel")
	}
}
