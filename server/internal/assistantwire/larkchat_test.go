package assistantwire

import (
	"testing"
	"time"
)

func personaThread(machine, session string, at time.Time) *ChatThread {
	return &ChatThread{Target: ChatTarget{Kind: ChatPersona, MachineID: machine, SessionID: session}, At: at}
}

func TestTopicBindingForSessionExactMatchAndMalformedKeys(t *testing.T) {
	now := time.Unix(1000, 0)
	sessions := map[string]*ChatThread{
		"oc_space/omt_space":  personaThread("server", "space-1", now),
		"oc_other/omt_other":  personaThread("server", "space-2", now),
		"oc_agent/omt_agent":  {Target: ChatTarget{Kind: ChatAgent, MachineID: "server", SessionID: "space-1"}, At: now},
		"oc_machine/omt_box":  personaThread("box", "space-1", now),
		"oc_main/omt_main":    {Target: ChatTarget{Kind: ChatMain}, At: now},
		"oc_nil/omt_nil":      nil,
		"v2:group:oc_1/omt_x": personaThread("server", "space-1", now),
		"oc_bad/omt/extra":    personaThread("server", "space-1", now),
		" oc_space/omt_sp":    personaThread("server", "space-1", now),
	}

	chat, thread, ok := TopicBindingForSession(sessions, "server", "space-1", now, 30*24*time.Hour)
	if !ok || chat != "oc_space" || thread != "omt_space" {
		t.Fatalf("binding = %q/%q, %v; want oc_space/omt_space", chat, thread, ok)
	}
	if _, _, ok := TopicBindingForSession(sessions, "box", "space-1", now, 30*24*time.Hour); !ok {
		t.Fatal("the box machine binding should match its exact machine")
	}
	for _, ref := range [][2]string{{"server", "missing"}, {"", "space-1"}, {"server", ""}} {
		if _, _, ok := TopicBindingForSession(sessions, ref[0], ref[1], now, 30*24*time.Hour); ok {
			t.Fatalf("%v unexpectedly matched", ref)
		}
	}
}

func TestTopicBindingForSessionPrefersCanonicalTopicKeyOverRootAlias(t *testing.T) {
	now := time.Unix(1000, 0)
	// The root-message alias and the real topic key share the stored thread and timestamp.
	sessions := map[string]*ChatThread{
		"oc_g/om_123":  personaThread("server", "space-1", now),
		"oc_g/omt_456": personaThread("server", "space-1", now),
	}
	chat, thread, ok := TopicBindingForSession(sessions, "server", "space-1", now, 30*24*time.Hour)
	if !ok || chat != "oc_g" || thread != "omt_456" {
		t.Fatalf("binding = %q/%q, %v; want oc_g/omt_456", chat, thread, ok)
	}

	// Legacy state with only the root key still resolves.
	legacy := map[string]*ChatThread{"oc_g/om_123": personaThread("server", "space-1", now)}
	if _, thread, ok := TopicBindingForSession(legacy, "server", "space-1", now, 30*24*time.Hour); !ok || thread != "om_123" {
		t.Fatalf("legacy root binding = %q, %v", thread, ok)
	}
}

func TestTopicBindingForSessionFailsClosedOnAmbiguity(t *testing.T) {
	now := time.Unix(1000, 0)
	tests := map[string]map[string]*ChatThread{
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
			if _, _, ok := TopicBindingForSession(sessions, "server", "space-1", now, 30*24*time.Hour); ok {
				t.Fatal("ambiguous binding must fail closed")
			}
		})
	}
}
