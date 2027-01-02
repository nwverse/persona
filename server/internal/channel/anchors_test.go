package channel

import (
	"cmp"
	"encoding/json"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
	"slices"
	"testing"
)

func TestChannelAnchorLegacyStateAndEviction(t *testing.T) {
	var anchors Anchors
	if err := json.Unmarshal([]byte(`{"machine/shared":{"contribution":"chat","reply_to":"first","sequence":1}}`), &anchors); err != nil {
		t.Fatal(err)
	}
	first, ok := anchors.Resolve("machine", "shared", "")
	if !ok || first.ReplyTo != "first" {
		t.Fatal("legacy single anchor no longer works")
	}
	for sequence := int64(2); sequence <= anchorsPerConversation+1; sequence++ {
		anchors = anchors.With("machine", "shared", assistantwire.ChannelAnchor{
			Contribution: "chat", ChatID: "group", ReplyTo: fmt.Sprint(sequence), TopicID: "topic", Sequence: sequence,
		})
	}
	anchors = anchors.With("machine", "shared", first)
	for _, id := range []string{"", AnchorID("chat", "first")} {
		if _, ok := anchors.Resolve("machine", "shared", id); ok {
			t.Fatalf("evicted or ambiguous anchor %q fell back to latest", id)
		}
	}
	if got, ok := anchors.Resolve("machine", "shared", AnchorID("chat", "2")); !ok || got.Sequence != 2 {
		t.Fatalf("oldest retained anchor lost: %+v", got)
	}
}

func TestConversationForReplyPrivateEmptyChatID(t *testing.T) {
	private := Anchors{}.With("m", "s", assistantwire.ChannelAnchor{
		Contribution: "chat", ReplyTo: "root-1", Private: true, Sequence: 1,
	})
	// A private-only route (empty chat id) matches a private anchor that also omits the chat id.
	if m, s, ok := private.ConversationForReply("chat", "", "root-1", true); !ok || m != "m" || s != "s" {
		t.Fatalf("private anchor lookup %q %q %v", m, s, ok)
	}
	// The same empty chat id is rejected on a non-private route.
	if _, _, ok := private.ConversationForReply("chat", "", "root-1", false); ok {
		t.Fatal("non-private route must not match an empty-chat-id anchor")
	}
	// A legacy anchor without the Private marker fails closed even on a verified private route.
	legacy := Anchors{}.With("m", "s", assistantwire.ChannelAnchor{
		Contribution: "chat", ReplyTo: "root-1", Sequence: 1,
	})
	if _, _, ok := legacy.ConversationForReply("chat", "", "root-1", true); ok {
		t.Fatal("legacy anchor without Private marker must not match an empty chat id")
	}
	// An anchor naming a chat id cannot match a private message that carries none.
	identified := Anchors{}.With("m", "s", assistantwire.ChannelAnchor{
		Contribution: "chat", ReplyTo: "root-1", ChatID: "group-1", Private: true, Sequence: 1,
	})
	if _, _, ok := identified.ConversationForReply("chat", "", "root-1", true); ok {
		t.Fatal("identified anchor must not match an empty chat id")
	}
	// Non-empty chat ids keep the exact match regardless of the private flag.
	group := Anchors{}.With("m", "s", assistantwire.ChannelAnchor{
		Contribution: "chat", ReplyTo: "root-2", ChatID: "group-1", Sequence: 1,
	})
	if _, _, ok := group.ConversationForReply("chat", "group-1", "root-2", false); !ok {
		t.Fatal("exact chat id match must not require the private flag")
	}
	if _, _, ok := group.ConversationForReply("chat", "group-2", "root-2", false); ok {
		t.Fatal("another chat id must not match")
	}
	// The root API keeps its chat-id requirement.
	if _, _, ok := private.ConversationForRoot("chat", "", "root-1"); ok {
		t.Fatal("ConversationForRoot must keep rejecting an empty chat id")
	}
}
func TestRapidAnchorKeyAndIDNoCollisions(t *testing.T) {
	part := rapid.OneOf(
		rapid.String(),
		rapid.StringMatching(`[a-zA-Z0-9:/%\\" ]{0,14}`),
		rapid.SampledFrom([]string{"", "/", "%2F", "%25", ":", `"`, `\"`, "a/b", "a:b"}),
	)
	var checked int
	rapid.Check(t, func(rt *rapid.T) {
		a1 := part.Draw(rt, "a1")
		b1 := part.Draw(rt, "b1")
		a2 := part.Draw(rt, "a2")
		b2 := part.Draw(rt, "b2")
		if a1 == a2 && b1 == b2 {
			return
		}
		checked++
		if anchorKey(a1, b1) == anchorKey(a2, b2) {
			rt.Fatalf("anchorKey collision: (%q,%q) and (%q,%q) -> %q", a1, b1, a2, b2, anchorKey(a1, b1))
		}
		if AnchorID(a1, b1) == AnchorID(a2, b2) {
			rt.Fatalf("AnchorID collision: (%q,%q) and (%q,%q)", a1, b1, a2, b2)
		}
	})
	if checked == 0 {
		t.Fatal("no distinct pairs checked")
	}
}
func TestRapidAnchorsPermutationEvictionAndUnbindModel(t *testing.T) {
	destKey := func(a assistantwire.ChannelAnchor) (string, bool) {
		if a.ChatID == "" {
			return "", false
		}
		return fmt.Sprintf("%q|%q|%q", a.Contribution, a.ChatID, cmp.Or(string(a.TopicID), a.ReplyTo)), true
	}
	modelSingleDest := func(list []assistantwire.ChannelAnchor) bool {
		if len(list) == 0 {
			return false
		}
		if len(list) == 1 {
			return true
		}
		first, ok := destKey(list[0])
		if !ok {
			return false
		}
		for _, a := range list[1:] {
			k, ok := destKey(a)
			if !ok || k != first {
				return false
			}
		}
		return true
	}

	verifyModel := func(rt *rapid.T, input []assistantwire.ChannelAnchor, dropContrib string) {
		perm := slices.Clone(input)
		for i := len(perm) - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(rt, fmt.Sprintf("swap%d", i))
			perm[i], perm[j] = perm[j], perm[i]
		}

		var fromOrig, fromPerm, midSnap Anchors
		for i, a := range input {
			fromOrig = fromOrig.With("m", "s", a)
			if i == len(input)/2 {
				midSnap = fromOrig
			}
		}
		midLatest, midOK := midSnap.Lookup("m", "s")
		for _, a := range perm {
			fromPerm = fromPerm.With("m", "s", a)
		}
		if gotMid, ok := midSnap.Lookup("m", "s"); ok != midOK || gotMid != midLatest {
			rt.Fatalf("later With mutated earlier snapshot: got (%+v,%v), want (%+v,%v)", gotMid, ok, midLatest, midOK)
		}

		sortedDesc := slices.Clone(input)
		slices.SortFunc(sortedDesc, func(a, b assistantwire.ChannelAnchor) int {
			return cmp.Compare(b.Sequence, a.Sequence)
		})
		retained := sortedDesc[:min(len(sortedDesc), anchorsPerConversation)]
		evicted := sortedDesc[min(len(sortedDesc), anchorsPerConversation):]

		wantImplicitOK := modelSingleDest(input)
		origLatest, origOK := fromOrig.Lookup("m", "s")
		permLatest, permOK := fromPerm.Lookup("m", "s")
		if !origOK || !permOK || origLatest != sortedDesc[0] || permLatest != sortedDesc[0] {
			rt.Fatalf("Lookup mismatch: orig=%+v perm=%+v want=%+v", origLatest, permLatest, sortedDesc[0])
		}
		_, origImpOK := fromOrig.Resolve("m", "s", "")
		_, permImpOK := fromPerm.Resolve("m", "s", "")
		if origImpOK != wantImplicitOK || permImpOK != wantImplicitOK {
			rt.Fatalf("implicit Resolve mismatch: orig=%v perm=%v want=%v (n=%d)", origImpOK, permImpOK, wantImplicitOK, len(input))
		}

		for _, a := range retained {
			id := AnchorID(a.Contribution, a.ReplyTo)
			g1, ok1 := fromOrig.Resolve("m", "s", id)
			g2, ok2 := fromPerm.Resolve("m", "s", id)
			if !ok1 || !ok2 || g1 != a || g2 != a {
				rt.Fatalf("retained anchor seq=%d missing or mismatched: orig=(%+v,%v) perm=(%+v,%v)", a.Sequence, g1, ok1, g2, ok2)
			}
		}
		for _, a := range evicted {
			id := AnchorID(a.Contribution, a.ReplyTo)
			if _, ok := fromOrig.Resolve("m", "s", id); ok {
				rt.Fatalf("evicted anchor seq=%d remained resolvable in orig", a.Sequence)
			}
			if _, ok := fromPerm.Resolve("m", "s", id); ok {
				rt.Fatalf("evicted anchor seq=%d remained resolvable in perm", a.Sequence)
			}
		}

		removedAny := slices.ContainsFunc(retained, func(a assistantwire.ChannelAnchor) bool {
			return a.Contribution == dropContrib
		})
		afterDrop := fromPerm.Without(dropContrib)
		var remaining []assistantwire.ChannelAnchor
		for _, a := range retained {
			if a.Contribution != dropContrib {
				remaining = append(remaining, a)
			}
		}
		if len(remaining) == 0 {
			if _, ok := afterDrop.Lookup("m", "s"); ok {
				rt.Fatalf("conversation should be removed when all retained anchors belong to %q", dropContrib)
			}
			return
		}
		gotLatest, ok := afterDrop.Lookup("m", "s")
		if !ok || gotLatest != remaining[0] {
			rt.Fatalf("after Without(%q), Lookup=(%+v,%v), want %+v", dropContrib, gotLatest, ok, remaining[0])
		}
		for _, a := range remaining {
			if got, ok := afterDrop.Resolve("m", "s", AnchorID(a.Contribution, a.ReplyTo)); !ok || got != a {
				rt.Fatalf("remaining anchor seq=%d lost after Without(%q)", a.Sequence, dropContrib)
			}
		}
		for _, a := range retained {
			if a.Contribution == dropContrib {
				if _, ok := afterDrop.Resolve("m", "s", AnchorID(a.Contribution, a.ReplyTo)); ok {
					rt.Fatalf("dropped anchor seq=%d survived Without(%q)", a.Sequence, dropContrib)
				}
			}
		}
		if removedAny {
			wantAfterImp := modelSingleDest(remaining)
			_, gotAfterImp := afterDrop.Resolve("m", "s", "")
			if gotAfterImp != wantAfterImp {
				rt.Fatalf("after Without(%q), implicit Resolve=%v want=%v", dropContrib, gotAfterImp, wantAfterImp)
			}
		}
	}

	t.Run("top64_eviction_and_permutation_invariance", func(t *testing.T) {
		var evictionCases int
		rapid.Check(t, func(rt *rapid.T) {
			n := rapid.IntRange(anchorsPerConversation+1, anchorsPerConversation+12).Draw(rt, "n")
			input := make([]assistantwire.ChannelAnchor, n)
			for i := range n {
				seq := int64(i + 1)
				input[i] = assistantwire.ChannelAnchor{
					Contribution: rapid.SampledFrom([]string{"c1", "c2", "c3"}).Draw(rt, fmt.Sprintf("c%d", i)),
					ChatID:       assistantwire.ChannelChatID(rapid.SampledFrom([]string{"", "g1", "g2"}).Draw(rt, fmt.Sprintf("g%d", i))),
					TopicID:      assistantwire.ChannelTopicID(rapid.SampledFrom([]string{"", "t1", "t2"}).Draw(rt, fmt.Sprintf("t%d", i))),
					ReplyTo:      fmt.Sprintf("msg-%d", seq),
					Sequence:     seq,
				}
			}
			dropContrib := rapid.SampledFrom([]string{"c1", "c2", "c3"}).Draw(rt, "dropContrib")
			verifyModel(rt, input, dropContrib)
			evictionCases++
		})
		if evictionCases == 0 {
			t.Fatal("eviction subtest was vacuous")
		}
	})

	t.Run("single_topic_and_unbind_recovery", func(t *testing.T) {
		var recoveryCases int
		rapid.Check(t, func(rt *rapid.T) {
			sameCount := rapid.IntRange(1, 10).Draw(rt, "sameCount")
			otherCount := rapid.IntRange(1, 6).Draw(rt, "otherCount")
			singleInput := make([]assistantwire.ChannelAnchor, sameCount)
			for i := range sameCount {
				seq := int64(i + 1)
				var topicID assistantwire.ChannelTopicID
				replyTo := fmt.Sprintf("child-%d", seq)
				if i == 0 {
					replyTo = "root-msg"
				} else {
					topicID = "root-msg"
				}
				singleInput[i] = assistantwire.ChannelAnchor{
					Contribution: "c1",
					ChatID:       "group-1",
					TopicID:      topicID,
					ReplyTo:      replyTo,
					Sequence:     seq,
				}
			}
			// Verify pure single-topic permutation invariance first.
			verifyModel(rt, singleInput, "absent")

			// Mix in anchors from a second contribution and verify Without("c2") recovers implicit resolution.
			mixed := slices.Clone(singleInput)
			for i := range otherCount {
				seq := int64(sameCount + i + 1)
				mixed = append(mixed, assistantwire.ChannelAnchor{
					Contribution: "c2",
					ChatID:       "group-2",
					TopicID:      "other-topic",
					ReplyTo:      fmt.Sprintf("other-%d", seq),
					Sequence:     seq,
				})
			}
			verifyModel(rt, mixed, "c2")
			recoveryCases++
		})
		if recoveryCases == 0 {
			t.Fatal("recovery subtest was vacuous")
		}
	})
}
