package mentions

import (
	"testing"
	"time"
)

func TestClassifyChatsTiersOrderAndFilters(t *testing.T) {
	target := Target{
		owner:   Owner{id: "ou_me"},
		blocked: func(id string) bool { return id == "oc_blocked" },
	}
	list := []Chat{
		{id: "oc_old", name: "Example group", ownerID: "ou_other"},
		{id: "oc_new", name: "Example group", ownerID: "ou_me"},
		{id: "oc_blocked", name: "Example group", ownerID: "ou_me"},
		{id: "bad_id", name: "Example group"},
		{id: "oc_old", name: "Example group", ownerID: "ou_other"},
	}
	chats := classifyChats(list, map[string]bool{"oc_old": true}, target, "Example group")
	if chats.total != 2 || len(chats.newlyJoined) != 1 || chats.newlyJoined[0].id != "oc_new" ||
		len(chats.named) != 1 || chats.named[0].id != "oc_old" || len(chats.owned) != 0 || len(chats.other) != 0 {
		t.Fatalf("tiers = %+v", chats)
	}
}

func TestNormalizeMentionsResolvesAppNameAndOpenID(t *testing.T) {
	match := &Match{bot: "ou_bot", app: "cli_test", name: "Persona"}
	item := Message{mentions: []Mention{
		{key: "@_user_1", id: "cli_test", idType: "app_id"},
		{key: "@_user_2", id: "", name: "Persona"},
		{key: "@_user_3", id: "ou_other"},
	}}
	mentions := match.normalizeMentions(item)
	if mentions[0].openID != "ou_bot" || mentions[1].openID != "ou_bot" || mentions[2].openID != "ou_other" {
		t.Fatalf("normalized mentions = %+v", mentions)
	}
}

func TestNearerAnchorClearsIDOnAmbiguousTie(t *testing.T) {
	at := time.Unix(1000, 0)
	first := Anchor{id: "om_a", at: at.Add(-time.Second)}
	second := Anchor{id: "om_b", at: at.Add(time.Second)}
	best := nearerAnchor(Anchor{}, first, at)
	if best.id != "om_a" {
		t.Fatalf("first candidate = %q", best.id)
	}
	tied := nearerAnchor(best, second, at)
	if tied.id != "" {
		t.Fatalf("tie must not choose an id, got %q", tied.id)
	}
	if nearerAnchor(Anchor{}, Anchor{id: "om_old", at: at.Add(-Window - time.Millisecond)}, at).id != "" {
		t.Fatal("anchor outside the window accepted")
	}
}

func TestFilterImagesBoundsTypeSizeAndCount(t *testing.T) {
	images := []Image{
		{mime: "text/plain", data: "x"},
		{mime: "image/png", data: "ok"},
		{mime: "image/jpeg", data: string(make([]byte, 4<<20+1))},
		{mime: "image/gif", data: ""},
		{mime: "image/webp", data: "a"},
		{mime: "image/png", data: "b"},
		{mime: "image/png", data: "c"},
	}
	got := filterImages(images)
	if len(got) != 4 {
		t.Fatalf("kept %d images: %+v", len(got), got)
	}
	for _, image := range got {
		if image.mime != "image/png" && image.mime != "image/webp" {
			t.Fatalf("unexpected image kept: %+v", image)
		}
	}
}
