package lark

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

func personaThread(machine, session string, at time.Time) *assistantwire.ChatThread {
	return &assistantwire.ChatThread{
		Target: assistantwire.ChatTarget{Kind: assistantwire.ChatPersona, MachineID: machine, SessionID: session},
		At:     at,
	}
}

func TestTopicBindingForSessionExactMatchAndMalformedKeys(t *testing.T) {
	now := time.Unix(1000, 0)
	sessions := map[string]*assistantwire.ChatThread{
		"oc_space/omt_space":  personaThread("server", "space-1", now),
		"oc_other/omt_other":  personaThread("server", "space-2", now),
		"oc_agent/omt_agent":  {Target: assistantwire.ChatTarget{Kind: assistantwire.ChatAgent, MachineID: "server", SessionID: "space-1"}, At: now},
		"oc_machine/omt_box":  personaThread("box", "space-1", now),
		"oc_main/omt_main":    {Target: assistantwire.ChatTarget{Kind: assistantwire.ChatMain}, At: now},
		"oc_nil/omt_nil":      nil,
		"v2:group:oc_1/omt_x": personaThread("server", "space-1", now),
		"oc_bad/omt/extra":    personaThread("server", "space-1", now),
		" oc_space/omt_sp":    personaThread("server", "space-1", now),
	}

	chat, thread, ok := assistantwire.TopicBindingForSession(sessions, "server", "space-1", now, botThreadsKeepFor)
	if !ok || chat != "oc_space" || thread != "omt_space" {
		t.Fatalf("binding = %q/%q, %v; want oc_space/omt_space", chat, thread, ok)
	}
	if _, _, ok := assistantwire.TopicBindingForSession(sessions, "box", "space-1", now, botThreadsKeepFor); !ok {
		t.Fatal("the box machine binding should match its exact machine")
	}
	for _, ref := range [][2]string{{"server", "missing"}, {"", "space-1"}, {"server", ""}} {
		if _, _, ok := assistantwire.TopicBindingForSession(sessions, ref[0], ref[1], now, botThreadsKeepFor); ok {
			t.Fatalf("%v unexpectedly matched", ref)
		}
	}
}

func TestTopicBindingForSessionPrefersCanonicalTopicKeyOverRootAlias(t *testing.T) {
	now := time.Unix(1000, 0)
	sessions := map[string]*assistantwire.ChatThread{
		"oc_g/om_123":  personaThread("server", "space-1", now),
		"oc_g/omt_456": personaThread("server", "space-1", now),
	}
	chat, thread, ok := assistantwire.TopicBindingForSession(sessions, "server", "space-1", now, botThreadsKeepFor)
	if !ok || chat != "oc_g" || thread != "omt_456" {
		t.Fatalf("binding = %q/%q, %v; want oc_g/omt_456", chat, thread, ok)
	}

	legacy := map[string]*assistantwire.ChatThread{"oc_g/om_123": personaThread("server", "space-1", now)}
	if _, _, ok := assistantwire.TopicBindingForSession(legacy, "server", "space-1", now, botThreadsKeepFor); ok {
		t.Fatal("an om_-only legacy root must fail closed for background delivery")
	}
}

func TestTopicBindingForSessionFailsClosedOnAmbiguity(t *testing.T) {
	now := time.Unix(1000, 0)
	tests := map[string]map[string]*assistantwire.ChatThread{
		"two group chats": {
			"oc_a/omt_a": personaThread("server", "space-1", now),
			"oc_b/omt_b": personaThread("server", "space-1", now),
		},
		"two distinct topics in one chat": {
			"oc_g/omt_a": personaThread("server", "space-1", now),
			"oc_g/omt_b": personaThread("server", "space-1", now),
		},
		"two root aliases without a canonical topic": {
			"oc_g/om_a": personaThread("server", "space-1", now),
			"oc_g/om_b": personaThread("server", "space-1", now),
		},
	}
	for name, sessions := range tests {
		t.Run(name, func(t *testing.T) {
			if _, _, ok := assistantwire.TopicBindingForSession(sessions, "server", "space-1", now, botThreadsKeepFor); ok {
				t.Fatal("ambiguous binding must fail closed")
			}
		})
	}
}

func TestTopicBindingForSessionExpiresStaleBindings(t *testing.T) {
	now := time.Unix(10_000_000, 0)
	sessions := map[string]*assistantwire.ChatThread{
		"oc_old/omt_old": personaThread("server", "space-1", now.Add(-botThreadsKeepFor-time.Hour)),
		"oc_new/omt_new": personaThread("server", "space-1", now),
	}
	chat, thread, ok := assistantwire.TopicBindingForSession(sessions, "server", "space-1", now, botThreadsKeepFor)
	if !ok || chat != "oc_new" || thread != "omt_new" {
		t.Fatalf("expired binding returned %q/%q, %v; want oc_new/omt_new", chat, thread, ok)
	}
}

func authorizedSpaceService(t *testing.T, spaces map[string]string, chats []string) *Service {
	t.Helper()
	f := newFakeHub()
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_owner", OwnerChatID: "oc_owner",
			Chats: chats, TopicSpaces: spaces, Features: FeishuFeatures{}}, nil
	})
	return newTestService(t, f)
}

// AuthorizedTopicDestination verifies the exact binding against the live group/space status.
func TestTopicBindingForSessionRootAliasSurvivesRefreshDivergence(t *testing.T) {
	now := time.Unix(1000, 0)
	// A successful mirror refreshes only the canonical omt_ entry's At; the root alias keeps the older stamp.
	sessions := map[string]*assistantwire.ChatThread{
		"oc_g/omt_a": personaThread("server", "space-1", now),
		"oc_g/om_b":  personaThread("server", "space-1", now.Add(-time.Hour)),
	}
	chat, thread, ok := assistantwire.TopicBindingForSession(sessions, "server", "space-1", now, botThreadsKeepFor)
	if !ok || chat != "oc_g" || thread != "omt_a" {
		t.Fatalf("refreshed canonical + stale root alias = %q/%q, %v; want oc_g/omt_a", chat, thread, ok)
	}
}

func TestTopicBindingForSessionCanonicalIsAuthoritativeOverRoots(t *testing.T) {
	now := time.Unix(1000, 0)
	sessions := map[string]*assistantwire.ChatThread{
		"oc_g/omt_a": personaThread("server", "space-1", now),
		"oc_g/om_b":  personaThread("server", "space-1", now.Add(-time.Hour)),
		"oc_g/om_c":  personaThread("server", "space-1", now.Add(-2*time.Hour)),
	}
	chat, thread, ok := assistantwire.TopicBindingForSession(sessions, "server", "space-1", now, botThreadsKeepFor)
	if !ok || thread != "omt_a" {
		t.Fatalf("canonical must win over any root keys: %q/%q %v", chat, thread, ok)
	}
}

func TestTopicBindingForSessionRootOnlyFailsClosed(t *testing.T) {
	now := time.Unix(1000, 0)
	// A legacy om_ root for the session is never an accepted background destination, even with no canonical key.
	sessions := map[string]*assistantwire.ChatThread{
		"oc_g/om_b": personaThread("server", "space-1", now.Add(-time.Hour)),
	}
	if _, _, ok := assistantwire.TopicBindingForSession(sessions, "server", "space-1", now, botThreadsKeepFor); ok {
		t.Fatal("an om_-only binding must fail closed for background delivery")
	}

	// A canonical owned by another session in the same multi-topic group does not change that result.
	sessions["oc_g/omt_a"] = personaThread("server", "space-2", now)
	if _, _, ok := assistantwire.TopicBindingForSession(sessions, "server", "space-1", now, botThreadsKeepFor); ok {
		t.Fatal("a root-only session must fail closed even when another session owns a canonical topic")
	}
}

func TestTopicBindingForSessionEachTopicUsesItsOwnCanonical(t *testing.T) {
	now := time.Unix(1000, 0)
	sessions := map[string]*assistantwire.ChatThread{
		"oc_g/omt_a": personaThread("server", "space-1", now),
		"oc_g/omt_b": personaThread("server", "space-2", now),
	}
	for session, want := range map[string]string{"space-1": "omt_a", "space-2": "omt_b"} {
		chat, thread, ok := assistantwire.TopicBindingForSession(sessions, "server", session, now, botThreadsKeepFor)
		if !ok || chat != "oc_g" || thread != want {
			t.Fatalf("%s = %q/%q %v, want oc_g/%s", session, chat, thread, ok, want)
		}
	}
}

func TestAuthorizedTopicDestinationChecksLiveSpace(t *testing.T) {
	s := authorizedSpaceService(t, map[string]string{"oc_g": "research"}, []string{"oc_g"})
	ctx := t.Context()
	target := botTarget{Kind: targetPersona, MachineID: "server", SessionID: "space-1"}
	s.chat().rememberTopicSession(ctx, "oc_g", "omt_g", target, "Space")

	chat, thread, ok := s.layer.AuthorizedTopicDestination(ctx, "server", "space-1", "research")
	if !ok || chat != "oc_g" || thread != "omt_g" {
		t.Fatalf("destination = %q/%q, %v; want oc_g/omt_g", chat, thread, ok)
	}
	if _, _, ok := s.layer.AuthorizedTopicDestination(ctx, "server", "space-1", "other"); ok {
		t.Fatal("a different session space must not authorize the group")
	}
}

// The retry gate re-runs the group predicate, so a rebind/unbind between the first failed post and the retry stops it.
func TestMirrorGroupAllowedRejectsReboundSpaceOnRetry(t *testing.T) {
	to := assistantwire.LarkMirror{
		ThreadChatID: "oc_g", ThreadID: "omt_g", TopicSpace: "research",
	}
	base := FeishuStatus{Ready: true, OwnerChatID: "oc_owner", Chats: []string{"oc_g"},
		TopicSpaces: map[string]string{"oc_g": "research"}}
	if !assistantwire.MirrorGroupAllowed(base, to) {
		t.Fatal("the bound group should be allowed before a rebind")
	}
	rebound := base
	rebound.TopicSpaces = map[string]string{"oc_g": "other"}
	if assistantwire.MirrorGroupAllowed(rebound, to) {
		t.Fatal("a group rebound to another space must reject the retry")
	}
	unbound := base
	unbound.TopicSpaces = map[string]string{}
	if assistantwire.MirrorGroupAllowed(unbound, to) {
		t.Fatal("an unbound group must reject the retry")
	}
	removed := base
	removed.Chats = []string{"oc_other"}
	if assistantwire.MirrorGroupAllowed(removed, to) {
		t.Fatal("a group removed from the chat list must reject the retry")
	}
}

// The selector gate needs property coverage (server/REVIEW.md "Property tests"): random mixtures of machines,
// chats, root/canonical keys, timestamps and stale entries must always satisfy exact match, TTL and fail-closed
// ambiguity invariants.
func TestTopicBindingForSessionRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		now := time.Unix(1_000_000, 0)
		chats := []string{"oc_a", "oc_b"}
		machines := []string{"m1", "m2"}
		sessions := []string{"s1", "s2"}
		m := map[string]*assistantwire.ChatThread{}
		n := rapid.IntRange(0, 14).Draw(t, "entries")
		for i := 0; i < n; i++ {
			chat := rapid.SampledFrom(chats).Draw(t, "chat")
			canonical := rapid.Bool().Draw(t, "canonical")
			prefix := "om_"
			if canonical {
				prefix = "omt_"
			}
			thread := prefix + rapid.StringMatching(`[a-z0-9]{2,4}`).Draw(t, "tid")
			machine := rapid.SampledFrom(machines).Draw(t, "machine")
			session := rapid.SampledFrom(sessions).Draw(t, "session")
			ageHours := rapid.IntRange(0, 40*24).Draw(t, "age_hours")
			at := now.Add(-time.Duration(ageHours) * time.Hour)
			m[chat+"/"+thread] = personaThread(machine, session, at)
		}

		for _, machine := range machines {
			for _, session := range sessions {
				chat, thread, ok := assistantwire.TopicBindingForSession(m, machine, session, now, botThreadsKeepFor)
				// Independent view of the non-expired entries matching this session.
				type key struct{ chat, thread string }
				var mine []key
				for k, th := range m {
					if th == nil {
						continue
					}
					expired := !th.At.IsZero() && now.Sub(th.At) > botThreadsKeepFor
					c, tid, found := strings.Cut(k, "/")
					if !found || expired {
						continue
					}
					if th.Target.Kind == assistantwire.ChatPersona &&
						th.Target.MachineID == machine && th.Target.SessionID == session {
						mine = append(mine, key{c, tid})
					}
				}
				// Plan A: root om_ keys are never destinations; only canonical omt_ keys count.
				var canonicalKeys []key
				for _, k := range mine {
					if !strings.HasPrefix(k.thread, "om_") {
						canonicalKeys = append(canonicalKeys, k)
					}
				}
				switch {
				case len(canonicalKeys) == 1:
					if !ok || chat != canonicalKeys[0].chat || thread != canonicalKeys[0].thread {
						t.Fatalf("unique canonical for %s/%s = %q/%q ok=%v, want %q/%q", machine, session, chat, thread, ok, canonicalKeys[0].chat, canonicalKeys[0].thread)
					}
				default:
					// Zero or multiple canonical keys fail closed, regardless of root aliases.
					if ok {
						t.Fatalf("no unique canonical topic for %s/%s returned %q/%q", machine, session, chat, thread)
					}
				}
				if ok {
					th := m[chat+"/"+thread]
					if th == nil || th.Target.MachineID != machine || th.Target.SessionID != session {
						t.Fatalf("returned key does not match the requested session: %q/%q", chat, thread)
					}
				}
			}
		}
	})
}
