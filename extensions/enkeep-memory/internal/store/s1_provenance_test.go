package store

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestSeenSessionKeyAndQuoteHintAssistantUUIDParity(t *testing.T) {
	const uid = "00000000-1111-2222-3333-444444444444"
	if got := SeenSessionKeyFromRef("chats/persona-" + uid + "@n1"); got != "persona-"+uid {
		t.Fatalf("SeenSessionKeyFromRef(chats/persona-...) = %q, want persona-%s", got, uid)
	}
	if got := SeenSessionKeyFromRef("agents/host-a/" + uid + "#frag"); got != "host-a/"+uid {
		t.Fatalf("SeenSessionKeyFromRef(agents/...) = %q, want host-a/%s", got, uid)
	}
	if got := SeenSessionKeyFromRef("chats/regular-chat"); got != "" {
		t.Fatalf("SeenSessionKeyFromRef(non-persona chat) = %q, want empty", got)
	}

	st := &State{
		SeenSessions: map[string]*SeenSession{
			"host-a/" + uid: {
				SessionClass:       entry.SessionDispatchedTask,
				ByPersona:          true,
				SessionClassReason: "by_persona",
			},
			// Even if a weaker direct_human entry existed under persona-<uid>, stronger mark wins.
			"persona-" + uid: {
				SessionClass: entry.SessionDirectHuman,
			},
		},
	}

	hLoaded := st.QuoteHint("chats/persona-" + uid)
	if !hLoaded.ByPersona || hLoaded.SessionClass != entry.SessionDispatchedTask {
		t.Fatalf("loaded QuoteHint(chats/persona-uuid) = %+v, want ByPersona=true dispatched_task", hLoaded)
	}

	// Verify 100% parity after unloading SeenSessions into hot quoteHints summary.
	st.captureSeenSessionHotSummaries()
	st.SeenSessions = nil
	hUnloaded := st.QuoteHint("chats/persona-" + uid)
	if !hUnloaded.ByPersona || hUnloaded.SessionClass != entry.SessionDispatchedTask {
		t.Fatalf("unloaded QuoteHint(chats/persona-uuid) = %+v, want ByPersona=true dispatched_task", hUnloaded)
	}
}

func TestRecordNonUserAssistantSessionNeverWritesUserAndKeepsStronger(t *testing.T) {
	st := &State{
		SeenSessions: map[string]*SeenSession{
			"host-a/sched-uuid": {
				SessionClass:       entry.SessionScheduled,
				SessionClassReason: "scheduled_title",
			},
		},
	}
	st.RecordNonUserAssistantSession("chats/persona-u1", "user")
	st.RecordNonUserAssistantSession("chats/persona-u2", "channel")
	st.RecordNonUserAssistantSession("chats/persona-u3", "")
	if st.SeenSessions["persona-u1"] != nil || st.SeenSessions["persona-u2"] != nil || st.SeenSessions["persona-u3"] != nil {
		t.Fatalf("user/channel/empty origins must never be written to SeenSessions: %+v", st.SeenSessions)
	}

	st.RecordNonUserAssistantSession("chats/persona-sp1", "spawned")
	if ss := st.SeenSessions["persona-sp1"]; ss == nil || ss.SessionClass != entry.SessionDispatchedTask || ss.SessionClassReason != "hub_conv_origin:spawned" {
		t.Fatalf("spawned session = %+v, want dispatched_task hub_conv_origin:spawned", ss)
	}

	// Stronger existing scheduled mark on same UUID must not be downgraded or duplicated.
	st.RecordNonUserAssistantSession("chats/persona-sched-uuid", "extension")
	if st.SeenSessions["persona-sched-uuid"] != nil {
		t.Fatalf("must not overwrite/duplicate stronger same-UUID scheduled mark: %+v", st.SeenSessions["persona-sched-uuid"])
	}
	if h := st.QuoteHint("chats/persona-sched-uuid"); h.SessionClass != entry.SessionScheduled {
		t.Fatalf("stronger same-UUID mark lost: %+v", h)
	}
}
