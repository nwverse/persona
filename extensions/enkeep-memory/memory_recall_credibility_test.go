package main

import (
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestRecallSourceFromEntry_MixedNoiseSessionClassGate(t *testing.T) {
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-20"

	makeEntry := func(id, dom string, evs []entry.Evidence) *entry.Entry {
		return &entry.Entry{
			ID:         id,
			Facet:      entry.Interaction,
			Status:     entry.Stable,
			Domain:     dom,
			Text:       "Always summarize migration rollback risks before deployment.",
			Sessions:   2,
			Count:      len(evs),
			ActiveDays: []string{"2026-12-10", "2026-12-12"},
			Last:       "2026-12-18",
			Evidence:   evs,
		}
	}

	noiseEv := entry.Evidence{
		Source:       entry.SrcAgent,
		Ref:          "agents/host-a/sess-meta",
		Role:         "user",
		Who:          entry.WhoSelf,
		SessionClass: entry.SessionMetaDev,
		Day:          "2026-12-10",
	}

	cases := []struct {
		name       string
		domain     string
		evs        []entry.Evidence
		seen       map[string]*store.SeenSession
		wantOK     bool
		wantReason string
	}{
		{
			name:   "s1_persona_chat_empty_authority_and_session_class_admitted",
			domain: "work",
			evs: []entry.Evidence{
				noiseEv,
				{Source: entry.SrcAssistant, Ref: "chats/persona-conv-1", Role: "user", Who: entry.WhoSelf, Day: "2026-12-12"},
			},
			wantOK: true,
		},
		{
			name:   "s2_ask_card_empty_authority_and_session_class_admitted",
			domain: "work",
			evs: []entry.Evidence{
				noiseEv,
				{Source: entry.SrcAsk, Ref: "asks/2026-12-12", Role: "user", Who: entry.WhoSelf, Day: "2026-12-12"},
			},
			wantOK: true,
		},
		{
			name:   "s8_instant_chat_empty_authority_and_session_class_admitted",
			domain: "work",
			evs: []entry.Evidence{
				noiseEv,
				{Source: entry.SrcChat, Ref: "chats/lark-dm-1", Role: "user", Who: entry.WhoSelf, Day: "2026-12-12"},
			},
			wantOK: true,
		},
		{
			name:   "s8_wechat_empty_authority_and_session_class_admitted",
			domain: "work",
			evs: []entry.Evidence{
				noiseEv,
				{Source: entry.SrcChat, Ref: "chats/wechat-room-1", Role: "user", Who: entry.WhoSelf, Day: "2026-12-12"},
			},
			wantOK: true,
		},
		{
			name:   "s8_wechat_connector_suffix_empty_authority_and_session_class_admitted",
			domain: "work",
			evs: []entry.Evidence{
				noiseEv,
				{Source: entry.SrcChat, Ref: "chats/customwechat-room-1", Role: "user", Who: entry.WhoSelf, Day: "2026-12-12"},
			},
			wantOK: true,
		},
		{
			name:   "s3_direct_human_and_direct_self_statement_rejected",
			domain: "work",
			evs: []entry.Evidence{
				noiseEv,
				{
					Source:       entry.SrcAgent,
					Ref:          "agents/host-a/sess-human",
					Role:         "user",
					Who:          entry.WhoSelf,
					SessionClass: entry.SessionDirectHuman,
					Authority:    entry.AuthDirectSelfStatement,
					Day:          "2026-12-12",
				},
			},
			wantOK:     false,
			wantReason: "noise_session_class",
		},
		{
			name:   "s1_with_agents_ref_admitted",
			domain: "work",
			evs: []entry.Evidence{
				noiseEv,
				{Source: entry.SrcAssistant, Ref: "agents/host-a/sess-asst", Role: "user", Who: entry.WhoSelf, Day: "2026-12-12"},
			},
			wantOK: true,
		},
		{
			name:   "owner_one_vs_multiple_s3_rejected",
			domain: "work",
			evs: []entry.Evidence{
				noiseEv,
				{Source: entry.SrcAgent, Ref: "agents/host-a/sess-s3-2", Role: "user", Who: entry.WhoSelf, SessionClass: entry.SessionDirectHuman, Day: "2026-12-11"},
				{Source: entry.SrcAssistant, Ref: "chats/persona-conv-ratio", Role: "user", Who: entry.WhoSelf, Day: "2026-12-12"},
			},
			wantOK:     false,
			wantReason: "noise_session_class",
		},
		{
			name:   "owner_equals_s3_count_admitted",
			domain: "work",
			evs: []entry.Evidence{
				noiseEv,
				{Source: entry.SrcAgent, Ref: "agents/host-a/sess-s3-2", Role: "user", Who: entry.WhoSelf, SessionClass: entry.SessionDirectHuman, Day: "2026-12-11"},
				{Source: entry.SrcAssistant, Ref: "chats/persona-conv-eq", Role: "user", Who: entry.WhoSelf, Day: "2026-12-12"},
				{Source: entry.SrcChat, Ref: "chats/lark-dm-eq", Role: "user", Who: entry.WhoSelf, Day: "2026-12-13"},
			},
			wantOK: true,
		},
		{
			name:   "non_noise_entry_with_more_s3_unchanged",
			domain: "work",
			evs: []entry.Evidence{
				{Source: entry.SrcAgent, Ref: "agents/host-a/sess-plain-1", Role: "user", Who: entry.WhoSelf, SessionClass: entry.SessionDirectHuman, Day: "2026-12-10"},
				{Source: entry.SrcAgent, Ref: "agents/host-a/sess-plain-2", Role: "user", Who: entry.WhoSelf, SessionClass: entry.SessionDirectHuman, Day: "2026-12-11"},
				{Source: entry.SrcAssistant, Ref: "chats/persona-plain", Role: "user", Who: entry.WhoSelf, Day: "2026-12-12"},
			},
			wantOK: true,
		},
		{
			name:   "s8_github_comment_even_with_direct_self_statement_rejected",
			domain: "work",
			evs: []entry.Evidence{
				noiseEv,
				{
					Source:    entry.SrcChat,
					Ref:       "chats/github-org-repo-42",
					Role:      "user",
					Who:       entry.WhoSelf,
					Authority: entry.AuthDirectSelfStatement,
					Day:       "2026-12-12",
				},
			},
			wantOK:     false,
			wantReason: "noise_session_class",
		},
		{
			name:   "s8_unknown_chat_channel_rejected",
			domain: "work",
			evs: []entry.Evidence{
				noiseEv,
				{Source: entry.SrcChat, Ref: "chats/custom-feed-1", Role: "user", Who: entry.WhoSelf, Day: "2026-12-12"},
			},
			wantOK:     false,
			wantReason: "noise_session_class",
		},
		{
			name:   "s12_ledger_row_rejected",
			domain: "work",
			evs: []entry.Evidence{
				noiseEv,
				{Source: entry.SrcLedger, Ref: "ledger/2026-12-12", Role: "user", Who: entry.WhoSelf, Day: "2026-12-12"},
			},
			wantOK:     false,
			wantReason: "noise_session_class",
		},
		{
			name:   "group_quote_block_with_cleared_who_rejected",
			domain: "work",
			evs: []entry.Evidence{
				noiseEv,
				{Source: entry.SrcChat, Ref: "chats/lark-grp-1", Role: "user", Who: "", Day: "2026-12-12"},
			},
			wantOK:     false,
			wantReason: "noise_session_class",
		},
		{
			name:   "reported_flag_excluded",
			domain: "work",
			evs: []entry.Evidence{
				noiseEv,
				{Source: entry.SrcChat, Ref: "chats/lark-grp-2", Role: "user", Who: entry.WhoSelf, Reported: true, Day: "2026-12-12"},
			},
			wantOK:     false,
			wantReason: "noise_session_class",
		},
		{
			name:   "reported_by_other_authority_excluded",
			domain: "work",
			evs: []entry.Evidence{
				noiseEv,
				{Source: entry.SrcChat, Ref: "chats/lark-grp-3", Role: "user", Who: entry.WhoSelf, Authority: entry.AuthReportedByOther, Day: "2026-12-12"},
			},
			wantOK:     false,
			wantReason: "noise_session_class",
		},
		{
			name:   "ai_inferred_authority_excluded",
			domain: "work",
			evs: []entry.Evidence{
				noiseEv,
				{Source: entry.SrcAssistant, Ref: "chats/persona-conv-2", Role: "user", Who: entry.WhoSelf, Authority: entry.AuthAIInferred, Day: "2026-12-12"},
			},
			wantOK:     false,
			wantReason: "noise_session_class",
		},
		{
			name:   "s1_scheduled_session_class_excluded",
			domain: "work",
			evs: []entry.Evidence{
				noiseEv,
				{Source: entry.SrcAssistant, Ref: "chats/persona-cron-1", Role: "user", Who: entry.WhoSelf, SessionClass: entry.SessionScheduled, Day: "2026-12-12"},
			},
			wantOK:     false,
			wantReason: "noise_session_class",
		},
		{
			name:   "s1_meta_dev_session_class_excluded",
			domain: "work",
			evs: []entry.Evidence{
				noiseEv,
				{Source: entry.SrcAssistant, Ref: "chats/persona-dev-1", Role: "user", Who: entry.WhoSelf, SessionClass: entry.SessionMetaDev, Day: "2026-12-12"},
			},
			wantOK:     false,
			wantReason: "noise_session_class",
		},
		{
			name:   "s1_automated_dispatch_authority_excluded",
			domain: "work",
			evs: []entry.Evidence{
				noiseEv,
				{Source: entry.SrcAssistant, Ref: "chats/persona-disp-1", Role: "user", Who: entry.WhoSelf, Authority: entry.AuthAutomatedDispatch, Day: "2026-12-12"},
			},
			wantOK:     false,
			wantReason: "noise_session_class",
		},
		{
			name:   "s1_assistant_role_excluded",
			domain: "work",
			evs: []entry.Evidence{
				noiseEv,
				{Source: entry.SrcAssistant, Ref: "chats/persona-conv-3", Role: "assistant", Day: "2026-12-12"},
			},
			wantOK:     false,
			wantReason: "noise_session_class",
		},
		{
			name:   "s1_non_user_role_even_with_self_who_excluded",
			domain: "work",
			evs: []entry.Evidence{
				noiseEv,
				{Source: entry.SrcAssistant, Ref: "chats/persona-conv-other", Role: "other", Who: entry.WhoSelf, Day: "2026-12-12"},
			},
			wantOK:     false,
			wantReason: "noise_session_class",
		},
		{
			name:   "s2_non_user_role_even_with_self_who_excluded",
			domain: "work",
			evs: []entry.Evidence{
				noiseEv,
				{Source: entry.SrcAsk, Ref: "asks/2026-12-12", Role: "other", Who: entry.WhoSelf, Day: "2026-12-12"},
			},
			wantOK:     false,
			wantReason: "noise_session_class",
		},
		{
			name:   "non_s3_noise_with_zero_owner_and_zero_s3_rejected",
			domain: "work",
			evs: []entry.Evidence{
				{Source: entry.SrcChat, Ref: "chats/github-org-repo-9", Role: "user", Who: entry.WhoSelf, SessionClass: entry.SessionMetaDev, Day: "2026-12-10"},
			},
			wantOK:     false,
			wantReason: "noise_session_class",
		},
		{
			name:   "non_s3_noise_with_s3_direct_human_rejected",
			domain: "work",
			evs: []entry.Evidence{
				{Source: entry.SrcChat, Ref: "chats/github-org-repo-10", Role: "user", Who: entry.WhoSelf, SessionClass: entry.SessionMetaDev, Day: "2026-12-10"},
				{
					Source:       entry.SrcAgent,
					Ref:          "agents/host-a/sess-s3-dh",
					Role:         "user",
					Who:          entry.WhoSelf,
					SessionClass: entry.SessionDirectHuman,
					Authority:    entry.AuthDirectSelfStatement,
					Day:          "2026-12-12",
				},
			},
			wantOK:     false,
			wantReason: "noise_session_class",
		},
		{
			name:   "seen_sessions_hint_meta_dev_wired_through_state_rejected",
			domain: "work",
			evs: []entry.Evidence{
				noiseEv,
				{Source: entry.SrcAssistant, Ref: "agents/host-a/sess-asst-meta", Role: "user", Who: entry.WhoSelf, Day: "2026-12-12"},
			},
			seen: map[string]*store.SeenSession{
				"host-a/sess-asst-meta": {SessionClass: entry.SessionMetaDev},
			},
			wantOK:     false,
			wantReason: "noise_session_class",
		},
		{
			name:   "seen_sessions_hint_dispatched_task_wired_through_state_rejected",
			domain: "work",
			evs: []entry.Evidence{
				noiseEv,
				{Source: entry.SrcAssistant, Ref: "agents/host-a/sess-asst-disp", Role: "user", Who: entry.WhoSelf, Day: "2026-12-12"},
			},
			seen: map[string]*store.SeenSession{
				"host-a/sess-asst-disp": {SessionClass: entry.SessionDispatchedTask},
			},
			wantOK:     false,
			wantReason: "noise_session_class",
		},
		{
			name:   "seen_sessions_hint_scheduled_wired_through_state_rejected",
			domain: "work",
			evs: []entry.Evidence{
				noiseEv,
				{Source: entry.SrcAssistant, Ref: "agents/host-a/sess-asst-sched", Role: "user", Who: entry.WhoSelf, Day: "2026-12-12"},
			},
			seen: map[string]*store.SeenSession{
				"host-a/sess-asst-sched": {SessionClass: entry.SessionScheduled},
			},
			wantOK:     false,
			wantReason: "noise_session_class",
		},
		{
			name:   "seen_sessions_hint_by_persona_wired_through_state_rejected",
			domain: "work",
			evs: []entry.Evidence{
				noiseEv,
				{Source: entry.SrcAssistant, Ref: "agents/host-a/sess-asst-persona", Role: "user", Who: entry.WhoSelf, Day: "2026-12-12"},
			},
			seen: map[string]*store.SeenSession{
				"host-a/sess-asst-persona": {ByPersona: true},
			},
			wantOK:     false,
			wantReason: "noise_session_class",
		},
		{
			name:   "mixed_health_domain_still_blocked",
			domain: "health",
			evs: []entry.Evidence{
				noiseEv,
				{Source: entry.SrcAssistant, Ref: "chats/persona-conv-4", Role: "user", Who: entry.WhoSelf, Day: "2026-12-12"},
			},
			wantOK:     false,
			wantReason: "domain_health",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := makeEntry("e-"+tc.name, tc.domain, tc.evs)
			st := &store.State{
				Entries:      map[string]*entry.Entry{e.ID: e},
				SeenSessions: tc.seen,
			}
			src := recallSourceFromEntry(st, e)
			_, reason, ok := memsrc.ProjectRecallSource(src, opts, opts.NowDay)
			if ok != tc.wantOK {
				t.Fatalf("ProjectRecallSource ok=%v reason=%q, want ok=%v reason=%q", ok, reason, tc.wantOK, tc.wantReason)
			}
			if !tc.wantOK && reason != tc.wantReason {
				t.Fatalf("reason=%q, want %q", reason, tc.wantReason)
			}
		})
	}
}

func TestLiveRecallDedupsEntitiesAndIgnoresToolScopes(t *testing.T) {
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-20"

	toolEntry := &entry.Entry{
		ID:         "t-deployctl",
		Facet:      entry.Tools,
		Status:     entry.Stable,
		Domain:     "work",
		Object:     "cli:deployctl",
		Pitfall:    "deployctl stalls without explicit region flag",
		Fix:        "pass --region us-east on every deployctl invocation",
		Text:       "deployctl stalls without explicit region flag",
		Sessions:   2,
		Count:      2,
		ActiveDays: []string{"2026-12-10", "2026-12-15"},
		Last:       "2026-12-18",
		Evidence: []entry.Evidence{
			{Source: entry.SrcAssistant, Ref: "chats/persona-1", Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"},
			{Source: entry.SrcAssistant, Ref: "chats/persona-2", Role: "user", Who: entry.WhoSelf, Day: "2026-12-15"},
		},
	}
	entEntry := &entry.Entry{
		ID:         "w-alpha",
		Facet:      entry.World,
		Status:     entry.Stable,
		Domain:     "work",
		Object:     "alpha-service",
		Text:       "alpha-service serves read-only staging snapshots on port 8081.",
		Sessions:   2,
		Count:      2,
		ActiveDays: []string{"2026-12-10", "2026-12-15"},
		Last:       "2026-12-18",
		Evidence: []entry.Evidence{
			{Source: entry.SrcAssistant, Ref: "chats/persona-1", Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"},
			{Source: entry.SrcAssistant, Ref: "chats/persona-2", Role: "user", Who: entry.WhoSelf, Day: "2026-12-15"},
		},
	}
	st := &store.State{Entries: map[string]*entry.Entry{
		toolEntry.ID: toolEntry,
		entEntry.ID:  entEntry,
	}}
	in := RecallProjectionInputs{State: st}

	// 1. Live lookup explicitly does not support ToolScopes (hot index only).
	toolItems, _ := QueryLiveRecallCandidatesFromInputs(in, memsrc.RecallRequest{
		Trigger:    memsrc.RecallTriggerTurnOpen,
		Domain:     memsrc.WireDomainWork,
		ToolScopes: []string{"cli:deployctl"},
	}, opts)
	if len(toolItems) != 0 {
		t.Fatalf("expected live lookup to ignore ToolScopes, got %+v", toolItems)
	}

	// 2. Duplicate entities in live recall must not double-score.
	idx := BuildRecallIndexFromState(st, nil, opts)
	singleLive, statsSingle := QueryLiveRecallCandidatesFromInputs(in, memsrc.RecallRequest{
		Trigger:  memsrc.RecallTriggerTurnOpen,
		Domain:   memsrc.WireDomainWork,
		Entities: []string{"alpha-service"},
	}, opts)
	dupLive, statsDup := QueryLiveRecallCandidatesFromInputs(in, memsrc.RecallRequest{
		Trigger:  memsrc.RecallTriggerTurnOpen,
		Domain:   memsrc.WireDomainWork,
		Entities: []string{"alpha-service", "ALPHA-SERVICE", "alpha-service"},
	}, opts)
	if len(singleLive) != 1 || len(dupLive) != 1 || singleLive[0].ID != dupLive[0].ID {
		t.Fatalf("unexpected live entity results: single=%+v dup=%+v", singleLive, dupLive)
	}
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	respSingle := memsrc.SelectRecallWithStats(memsrc.RecallRequest{
		Trigger:  memsrc.RecallTriggerTurnOpen,
		Domain:   memsrc.WireDomainWork,
		Entities: []string{"alpha-service"},
	}, idx, singleLive, statsSingle, nil, now)
	respDup := memsrc.SelectRecallWithStats(memsrc.RecallRequest{
		Trigger:  memsrc.RecallTriggerTurnOpen,
		Domain:   memsrc.WireDomainWork,
		Entities: []string{"alpha-service", "ALPHA-SERVICE", "alpha-service"},
	}, idx, dupLive, statsDup, nil, now)
	if len(respSingle.Items) != 1 || len(respDup.Items) != 1 || respSingle.Items[0].Score != respDup.Items[0].Score {
		t.Fatalf("duplicate entities changed score: single=%+v dup=%+v", respSingle.Items, respDup.Items)
	}

	// 3. Duplicate common entity on a >=500-doc corpus must not accumulate
	// multiple scores to clear the live relevance floor (820).
	largeEntries := make(map[string]*entry.Entry, 520)
	for i := 0; i < 520; i++ {
		id := "w-common-" + string(rune('a'+(i/26)%26)) + string(rune('a'+i%26)) + string(rune('0'+(i/676)%10))
		largeEntries[id] = &entry.Entry{
			ID:         id,
			Facet:      entry.World,
			Status:     entry.Stable,
			Domain:     "work",
			Object:     "common-host",
			Text:       "common-host runs routine background health checks.",
			Sessions:   2,
			Count:      2,
			ActiveDays: []string{"2026-12-10", "2026-12-15"},
			Last:       "2026-12-18",
			Evidence: []entry.Evidence{
				{Source: entry.SrcAssistant, Ref: "chats/persona-1", Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"},
				{Source: entry.SrcAssistant, Ref: "chats/persona-2", Role: "user", Who: entry.WhoSelf, Day: "2026-12-15"},
			},
		}
	}
	largeLive, _ := QueryLiveRecallCandidatesFromInputs(RecallProjectionInputs{State: &store.State{Entries: largeEntries}}, memsrc.RecallRequest{
		Trigger:  memsrc.RecallTriggerTurnOpen,
		Domain:   memsrc.WireDomainWork,
		Entities: []string{"common-host", "COMMON-HOST", "common-host", "common-host", "common-host", "common-host"},
	}, opts)
	if len(largeLive) != 0 {
		t.Fatalf("duplicate common entity must not bypass live floor via double scoring, got %d items", len(largeLive))
	}
}
