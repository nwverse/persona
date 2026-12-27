package sources

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/relay"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestSeenOfCopiesCwdAndStrongReason(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	se := hubapi.Session{
		ID:        "ses-1",
		Machine:   "host-a",
		Title:     "Synthetic worker run",
		Agent:     "agent-cli",
		Project:   "demo-repo",
		Cwd:       "/workspace/_worktrees/task-todo_0001",
		Updated:   now,
		ByPersona: true,
	}
	got := seenOf(se, time.UTC)
	if got.Cwd != se.Cwd {
		t.Fatalf("Cwd = %q, want %q", got.Cwd, se.Cwd)
	}
	if got.SessionClass != entry.SessionDispatchedTask || got.SessionClassReason != ReasonByPersona {
		t.Fatalf("SessionClass/Reason = (%q, %q), want (%q, %q)", got.SessionClass, got.SessionClassReason, entry.SessionDispatchedTask, ReasonByPersona)
	}
}

func TestClassifyAgentSessionDetailedStrongVsWeak(t *testing.T) {
	se := hubapi.Session{ID: "ses-weak", Machine: "host-a", Title: "Human review"}
	items := []hubapi.Item{
		{Seq: 1, Kind: hubapi.KindUser, Text: "Please check how report_to_supervisor handles done_when fields."},
		{Seq: 2, Kind: hubapi.KindAgent, Text: "Checking now."},
		{Seq: 3, Kind: hubapi.KindUser, Text: "Also make sure we keep the schema backward compatible across versions."},
	}
	det := ClassifyAgentSessionDetailed(se, items)
	if det.Class == entry.SessionDispatchedTask || det.Class == entry.SessionScheduled {
		t.Fatalf("weak relay wording must not classify session as dispatched/scheduled: %+v", det)
	}
	if det.FirstMsgOrigin != "user" || det.FirstMsgRelay != relay.RelayPersonaWeak {
		t.Fatalf("FirstMsgOrigin/Relay = (%q, %q), want (user, persona_weak)", det.FirstMsgOrigin, det.FirstMsgRelay)
	}

	// Strong envelope on first user message triggers dispatched_task with strong reason.
	itemsStrong := []hubapi.Item{
		{Seq: 1, Kind: hubapi.KindUser, Text: "<persona-context kind=\"task\">brief</persona-context>\nRun tests"},
	}
	detStrong := ClassifyAgentSessionDetailed(se, itemsStrong)
	if detStrong.Class != entry.SessionDispatchedTask || detStrong.Reason != ReasonFirstMsgRelayStrong || detStrong.FirstMsgRelay != relay.RelayPersonaStrong {
		t.Fatalf("strong first message classification = %+v", detStrong)
	}
}

func TestMergeSessionClassStickinessAndCorrectionExits(t *testing.T) {
	// 1. Strong sticky class survives incremental non-strong reads.
	prevStrong := store.SeenSession{
		SessionClass:       entry.SessionDispatchedTask,
		SessionClassReason: ReasonFirstMsgRelayStrong,
		FirstMsgOrigin:     "user",
		FirstMsgRelay:      relay.RelayPersonaStrong,
	}
	nextInc := store.SeenSession{
		SessionClass:       entry.SessionDirectHuman,
		SessionClassReason: ReasonDirectHuman,
	}
	merged, audit := MergeSessionClass(prevStrong, nextInc, SessionMergeMeta{SessionID: "host-a/ses-1", FromStart: false})
	if audit != nil {
		t.Fatalf("unexpected audit on sticky keep: %+v", audit)
	}
	if merged.SessionClass != entry.SessionDispatchedTask || merged.SessionClassReason != ReasonFirstMsgRelayStrong {
		t.Fatalf("strong sticky class was overwritten: %+v", merged)
	}

	// 2. Weak signal never sticks and never overwrites an existing class.
	prevHuman := store.SeenSession{
		SessionClass:       entry.SessionDirectHuman,
		SessionClassReason: ReasonDirectHuman,
	}
	nextWeak := store.SeenSession{
		SessionClass:       entry.SessionDispatchedTask,
		SessionClassReason: ReasonWeakRelay,
	}
	mergedWeak, audit := MergeSessionClass(prevHuman, nextWeak, SessionMergeMeta{SessionID: "host-a/ses-2", FromStart: true})
	if audit != nil || mergedWeak.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("weak signal overwrote existing class: merged=%+v audit=%+v", mergedWeak, audit)
	}
	mergedWeakEmpty, _ := MergeSessionClass(store.SeenSession{}, nextWeak, SessionMergeMeta{SessionID: "host-a/ses-2b", FromStart: true})
	if mergedWeakEmpty.SessionClass != "" {
		t.Fatalf("weak signal stuck on empty prev: %+v", mergedWeakEmpty)
	}

	// 3. Correction exit 1: explicit override revokes sticky dispatched/ByPersona with content-free audit.
	prevByPersona := store.SeenSession{
		ByPersona:          true,
		SessionClass:       entry.SessionDispatchedTask,
		SessionClassReason: ReasonByPersona,
	}
	overridden, audit := MergeSessionClass(prevByPersona, store.SeenSession{
		ByPersona:    false,
		SessionClass: entry.SessionDirectHuman,
	}, SessionMergeMeta{
		SessionID:        "host-a/ses-3",
		ExplicitOverride: true,
		ExplicitReason:   "operator_verified_human",
	})
	if audit == nil || overridden.ByPersona || overridden.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("explicit override failed: merged=%+v audit=%+v", overridden, audit)
	}
	if audit.OldClass != entry.SessionDispatchedTask || audit.NewClass != entry.SessionDirectHuman || !audit.OldByPersona || audit.NewByPersona {
		t.Fatalf("unexpected explicit override audit: %+v", audit)
	}

	// 4. Correction exit 2: authoritative platform origin started_by_persona=false + first_msg_origin=user.
	corrected, audit := MergeSessionClass(prevByPersona, store.SeenSession{
		SessionClass:   entry.SessionDirectHuman,
		FirstMsgOrigin: "user",
	}, SessionMergeMeta{
		SessionID:              "host-a/ses-4",
		HasAuthoritativeOrigin: true,
		StartedByPersona:       false,
		FirstMsgOrigin:         "user",
		FromStart:              true,
	})
	if audit == nil || corrected.ByPersona || corrected.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("authoritative platform correction failed: merged=%+v audit=%+v", corrected, audit)
	}
	if audit.Reason != ReasonPlatformAuthoritativeUser || strings.Contains(audit.Reason, "quote") {
		t.Fatalf("unexpected authoritative audit reason: %+v", audit)
	}
}

func TestMergeSessionClassProtectedCorrectionSurvivesResyncAndClearsStaleFields(t *testing.T) {
	polluted := store.SeenSession{
		ByPersona:          true,
		SessionClass:       entry.SessionDispatchedTask,
		SessionClassReason: ReasonFirstMsgRelayStrong,
		FirstMsgOrigin:     "notice",
		FirstMsgRelay:      relay.RelayPersonaStrong,
	}

	// Path A: Correction exit 1 (explicit override) clears stale automated first-message
	// markers and survives a subsequent sync carrying ByPersona=true.
	overridden, audit := MergeSessionClass(polluted, store.SeenSession{
		ByPersona:    false,
		SessionClass: entry.SessionDirectHuman,
	}, SessionMergeMeta{
		SessionID:        "host-a/ses-e2e-1",
		ExplicitOverride: true,
		ExplicitReason:   "operator_verified_human",
	})
	if audit == nil || overridden.ByPersona || overridden.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("exit 1 override failed: merged=%+v audit=%+v", overridden, audit)
	}
	if overridden.FirstMsgOrigin != "" || overridden.FirstMsgRelay != "" {
		t.Fatalf("exit 1 left stale automated first-message markers: origin=%q relay=%q", overridden.FirstMsgOrigin, overridden.FirstMsgRelay)
	}
	if !IsProtectedCorrectionReason(overridden.SessionClassReason) {
		t.Fatalf("exit 1 reason not protected: %q", overridden.SessionClassReason)
	}

	resynced1, audit1 := MergeSessionClass(overridden, store.SeenSession{
		ByPersona:          true,
		SessionClass:       entry.SessionDispatchedTask,
		SessionClassReason: ReasonByPersona,
		FirstMsgOrigin:     "notice",
		FirstMsgRelay:      relay.RelayPersonaStrong,
	}, SessionMergeMeta{
		SessionID: "host-a/ses-e2e-1",
		FromStart: false,
	})
	if audit1 != nil {
		t.Fatalf("subsequent non-override sync emitted unexpected audit: %+v", audit1)
	}
	if resynced1.ByPersona || resynced1.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("subsequent sync reverted exit 1 correction: %+v", resynced1)
	}
	if resynced1.FirstMsgOrigin != "" || resynced1.FirstMsgRelay != "" {
		t.Fatalf("subsequent sync re-injected stale automated markers: %+v", resynced1)
	}

	st1 := &store.State{
		SeenSessions: map[string]*store.SeenSession{"host-a/ses-e2e-1": &resynced1},
	}
	ev1 := entry.Evidence{
		Source:       entry.SrcAgent,
		Ref:          "agents/host-a/ses-e2e-1",
		Day:          "2026-12-12",
		Who:          entry.WhoSelf,
		Role:         "user",
		Authority:    entry.AuthDirectSelfStatement,
		SessionClass: entry.SessionDirectHuman,
		Quote:        "Keep migrations idempotent",
	}
	if got := entry.ClassifyOwnerQuote(ev1, st1.QuoteHint(ev1.Ref), entry.ProfileDefault); got != entry.OwnerQuoteDirect {
		t.Fatalf("ClassifyOwnerQuote(default) after exit 1 resync = %q, want %q", got, entry.OwnerQuoteDirect)
	}
	if got := entry.ClassifyOwnerQuote(ev1, st1.QuoteHint(ev1.Ref), entry.ProfileStrict); got != entry.OwnerQuoteDirect {
		t.Fatalf("ClassifyOwnerQuote(strict) after exit 1 resync = %q, want %q", got, entry.OwnerQuoteDirect)
	}

	// Path B: Correction exit 2 (authoritative started_by_persona=false + FromStart user message
	// with RelayNone) clears stale FirstMsgOrigin="notice" and FirstMsgRelay="persona_strong",
	// then survives a subsequent sync carrying ByPersona=true.
	corrected, audit2 := MergeSessionClass(polluted, store.SeenSession{
		SessionClass:   entry.SessionDirectHuman,
		FirstMsgOrigin: "user",
		FirstMsgRelay:  relay.RelayNone,
	}, SessionMergeMeta{
		SessionID:              "host-a/ses-e2e-2",
		HasAuthoritativeOrigin: true,
		StartedByPersona:       false,
		FirstMsgOrigin:         "user",
		FirstMsgRelay:          relay.RelayNone,
		FromStart:              true,
	})
	if audit2 == nil || corrected.ByPersona || corrected.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("exit 2 correction deadlocked or failed: merged=%+v audit=%+v", corrected, audit2)
	}
	if corrected.FirstMsgOrigin != "user" || corrected.FirstMsgRelay != "" {
		t.Fatalf("exit 2 failed to clear stale markers: origin=%q relay=%q", corrected.FirstMsgOrigin, corrected.FirstMsgRelay)
	}

	resynced2, audit2b := MergeSessionClass(corrected, store.SeenSession{
		ByPersona:          true,
		SessionClass:       entry.SessionDispatchedTask,
		SessionClassReason: ReasonByPersona,
	}, SessionMergeMeta{
		SessionID: "host-a/ses-e2e-2",
		FromStart: false,
	})
	if audit2b != nil || resynced2.ByPersona || resynced2.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("subsequent sync reverted exit 2 correction: merged=%+v audit=%+v", resynced2, audit2b)
	}

	st2 := &store.State{
		SeenSessions: map[string]*store.SeenSession{"host-a/ses-e2e-2": &resynced2},
	}
	ev2 := entry.Evidence{
		Source:       entry.SrcAgent,
		Ref:          "agents/host-a/ses-e2e-2",
		Day:          "2026-12-12",
		Who:          entry.WhoSelf,
		Role:         "user",
		Authority:    entry.AuthDirectSelfStatement,
		SessionClass: entry.SessionDirectHuman,
		Quote:        "Always verify backups before pruning",
	}
	if got := entry.ClassifyOwnerQuote(ev2, st2.QuoteHint(ev2.Ref), entry.ProfileDefault); got != entry.OwnerQuoteDirect {
		t.Fatalf("ClassifyOwnerQuote(default) after exit 2 resync = %q, want %q", got, entry.OwnerQuoteDirect)
	}
	if got := entry.ClassifyOwnerQuote(ev2, st2.QuoteHint(ev2.Ref), entry.ProfileStrict); got != entry.OwnerQuoteDirect {
		t.Fatalf("ClassifyOwnerQuote(strict) after exit 2 resync = %q, want %q", got, entry.OwnerQuoteDirect)
	}
}

func TestMergeSessionClassExplicitAutomatedOverrideNotRevertedByPlatformExit2(t *testing.T) {
	// Session explicitly overridden to an automated dispatched class by an operator/supervisor.
	prev, auditInit := MergeSessionClass(store.SeenSession{
		SessionClass: entry.SessionDirectHuman,
		ByPersona:    false,
	}, store.SeenSession{
		SessionClass: entry.SessionDispatchedTask,
		ByPersona:    true,
	}, SessionMergeMeta{
		SessionID:        "host-a/ses-explicit-auto",
		ExplicitOverride: true,
		ExplicitReason:   "operator_marked_automated",
	})
	if auditInit == nil || !IsExplicitOverrideReason(prev.SessionClassReason) {
		t.Fatalf("expected explicit override to record explicit_override reason, got prev=%+v audit=%+v", prev, auditInit)
	}

	// Subsequent ordinary platform sync claiming started_by_persona=false + user first message
	// must NOT overwrite an explicit automated override via correction exit 2.
	merged, audit := MergeSessionClass(prev, store.SeenSession{
		SessionClass:   entry.SessionDirectHuman,
		FirstMsgOrigin: "user",
		FirstMsgRelay:  relay.RelayNone,
	}, SessionMergeMeta{
		SessionID:              "host-a/ses-explicit-auto",
		HasAuthoritativeOrigin: true,
		StartedByPersona:       false,
		FirstMsgOrigin:         "user",
		FirstMsgRelay:          relay.RelayNone,
		FromStart:              true,
	})
	if audit != nil {
		t.Fatalf("platform exit 2 must not override explicit automated override: audit=%+v", audit)
	}
	if !merged.ByPersona || merged.SessionClass != entry.SessionDispatchedTask || !IsExplicitOverrideReason(merged.SessionClassReason) {
		t.Fatalf("explicit automated override was reverted by platform exit 2: %+v", merged)
	}
}

// M4 (#1-#5): cross-day managed session turn 2+ stays non-owner via s.seen; agentEntries preserves Cwd;
// CloneForFast preserves ProvenanceRules; IsStrongSessionReason covers new structural reasons;
// unknown live S3 persists revoked_unverified_legacy through MergeSessionClass.
func TestLiveCollectionManagedCrossDayCloneAndFailClosedM4(t *testing.T) {
	// M4.4: new structural reason codes are strong sticky reasons.
	for _, r := range []string{"scheduled_path", "worktree_ops_path", "worktree_meta_dev", "dispatch_title"} {
		if !IsStrongSessionReason(r) {
			t.Fatalf("M4.4: IsStrongSessionReason(%q) = false, want true", r)
		}
	}

	// M4.5: unknown live S3 session persists revoked_unverified_legacy through MergeSessionClass.
	initSeen := seenOfWithRules(hubapi.Session{Machine: "host-a", ID: "ses-unknown", Title: "Misc chat", Cwd: "/unmapped/dir"}, time.UTC, nil)
	if initSeen.SessionClass != "" || initSeen.SessionClassReason != entry.ReasonRevokedUnverifiedLegacy {
		t.Fatalf("M4.5: initial unknown seen = (%q, %q), want (\"\", %q)", initSeen.SessionClass, initSeen.SessionClassReason, entry.ReasonRevokedUnverifiedLegacy)
	}
	mergedUnknown, _ := MergeSessionClass(store.SeenSession{}, initSeen, SessionMergeMeta{SessionID: "host-a/ses-unknown"})
	if mergedUnknown.SessionClass != "" || mergedUnknown.SessionClassReason != entry.ReasonRevokedUnverifiedLegacy {
		t.Fatalf("M4.5: MergeSessionClass dropped unverified reason: %+v", mergedUnknown)
	}
	unknownEv := entry.Evidence{Source: entry.SrcAgent, Ref: "agents/host-a/ses-unknown", Day: "2026-12-21", Who: entry.WhoSelf, Role: "user", Quote: "Test line"}
	if got := entry.ClassifyOwnerQuote(unknownEv, entry.SessionQuoteHint{SessionClass: mergedUnknown.SessionClass, StickyBy: mergedUnknown.SessionClassReason}, entry.ProfileDefault); got != entry.OwnerQuoteNotOwner {
		t.Fatalf("M4.5: merged unknown live S3 classified as %q, want not_owner", got)
	}

	// M4.3: CloneForFast preserves ProvenanceRules.
	dir := t.TempDir()
	rulesFile := dir + "/" + entry.SessionProvenanceRulesFilename
	if err := os.WriteFile(rulesFile, []byte(`{"version":1,"worktree_ops_path_patterns":["/custom-ops/"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	loader := entry.NewSessionProvenanceRulesLoader(dir, nil)
	day2 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	hub := &diagHub{
		bySession: map[string]hubapi.ItemsPage{
			"host-a/ses-day2-relay": {Items: []hubapi.Item{{Seq: 1, At: day2, Kind: hubapi.KindUser, Text: "Plain follow-up instruction on day 2"}}},
			"host-a/ses-day2-cwd":   {Items: []hubapi.Item{{Seq: 1, At: day2, Kind: hubapi.KindUser, Text: "Follow-up in custom ops dir"}}},
		},
	}
	src := With(nil, hub, time.UTC)
	src.ProvenanceRules = loader
	fast := src.CloneForFast()
	if fast.ProvenanceRules != loader {
		t.Fatal("M4.3: CloneForFast dropped ProvenanceRules")
	}

	// M4.1 & M4.2: cross-day incremental reads recover managed status from s.seen (both persisted class and Cwd).
	fast.seen["host-a/ses-day2-relay"] = store.SeenSession{
		Last: "2026-12-21", SessionClass: entry.SessionDispatchedTask, SessionClassReason: ReasonFirstMsgRelayStrong,
		FirstMsgRelay: relay.RelayPersonaStrong, Updated: day2,
	}
	fast.seen["host-a/ses-day2-cwd"] = store.SeenSession{
		Last: "2026-12-21", Cwd: "/custom-ops/runner", Updated: day2,
	}
	entries := fast.agentEntries(context.Background(), day2.Add(-time.Hour), day2.Add(time.Hour))
	if len(entries) != 2 {
		t.Fatalf("M4.2: agentEntries = %d, want 2", len(entries))
	}
	if fast.sessions["host-a/ses-day2-cwd"].Cwd != "/custom-ops/runner" {
		t.Fatalf("M4.2: agentEntries dropped Cwd: got %q", fast.sessions["host-a/ses-day2-cwd"].Cwd)
	}
	for _, id := range []string{"host-a/ses-day2-relay", "host-a/ses-day2-cwd"} {
		lines, err := fast.agentDay(context.Background(), id, "2026-12-21")
		if err != nil || len(lines) != 1 {
			t.Fatalf("agentDay(%s) = %+v (err=%v)", id, lines, err)
		}
		if !strings.Contains(lines[0], "Persona:") || strings.Contains(lines[0], "我:") {
			t.Fatalf("M4.1/M4.2/M4.3: managed session %s attributed to owner: %q", id, lines[0])
		}
	}
}

type rewritePagedHub struct {
	hubapi.None
	sessions  []hubapi.Session
	bySession map[string]hubapi.ItemsPage
}

func (h *rewritePagedHub) Sessions(context.Context, time.Time) ([]hubapi.Session, error) {
	return h.sessions, nil
}

func (h *rewritePagedHub) Items(ctx context.Context, machine, session string, q hubapi.ItemsQuery) ([]hubapi.Item, error) {
	p, err := h.ItemsPaged(ctx, machine, session, q)
	return p.Items, err
}

func (h *rewritePagedHub) ItemsPaged(_ context.Context, machine, session string, q hubapi.ItemsQuery) (hubapi.ItemsPage, error) {
	p := h.bySession[machine+"/"+session]
	out := hubapi.ItemsPage{History: p.History, Truncated: p.Truncated}
	for _, it := range p.Items {
		if it.Seq > q.After {
			out.Items = append(out.Items, it)
		}
	}
	return out, nil
}

// Rewritten/shortened transcripts reread from seq 0 must reset cursors downward without dropping
// persisted provenance fields (SessionClass, reason, ByPersona, Cwd, FirstMsgOrigin, FirstMsgRelay)
// or attributing rewritten managed-session turns to the owner.
func TestTranscriptRewritePreservesProvenanceAndManagedTurns(t *testing.T) {
	day2 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	hub := &rewritePagedHub{
		sessions: []hubapi.Session{
			// Hub re-listing omits Cwd and ByPersona on ses-disp, and keeps generic dev Cwd on ses-meta.
			{Machine: "host-a", ID: "ses-disp", Title: "worker", Updated: day2},
			{Machine: "host-a", ID: "ses-meta", Title: "meta", Cwd: "/repos/app", Updated: day2},
			{Machine: "host-a", ID: "ses-unv", Title: "misc", Updated: day2},
		},
		bySession: map[string]hubapi.ItemsPage{
			"host-a/ses-disp": {
				History: "v2",
				Items: []hubapi.Item{
					{Seq: 1, At: day2, Kind: hubapi.KindUser, Text: "Compacted follow-up turn 1"},
					{Seq: 2, At: day2.Add(time.Minute), Kind: hubapi.KindUser, Text: "Compacted follow-up turn 2"},
				},
			},
			"host-a/ses-meta": {
				History: "v2",
				Items: []hubapi.Item{
					{Seq: 1, At: day2, Kind: hubapi.KindUser, Text: "Compacted meta-dev follow-up"},
				},
			},
			"host-a/ses-unv": {
				History: "v2",
				Items: []hubapi.Item{
					{Seq: 1, At: day2, Kind: hubapi.KindUser, Text: "Compacted unverified message"},
				},
			},
		},
	}
	st := &store.State{
		Cursors: map[string]string{
			cursorKey("host-a/ses-disp"): "10|2026-12-20",
			cursorKey("host-a/ses-meta"): "10|2026-12-20",
			cursorKey("host-a/ses-unv"):  "10|2026-12-20",
		},
		SeenSessions: map[string]*store.SeenSession{
			"host-a/ses-disp": {
				Last: "2026-12-20", Cwd: "/ops/runner", ByPersona: true,
				SessionClass: entry.SessionDispatchedTask, SessionClassReason: ReasonFirstMsgNotice,
				FirstMsgOrigin: "notice", FirstMsgRelay: relay.RelayPersonaStrong,
			},
			"host-a/ses-meta": {
				Last: "2026-12-20", Cwd: "/repos/app",
				SessionClass: entry.SessionMetaDev, SessionClassReason: ReasonMetaDev,
				FirstMsgOrigin: "notice", FirstMsgRelay: relay.RelayPersonaStrong,
			},
			"host-a/ses-unv": {
				Last: "2026-12-20", SessionClass: "", SessionClassReason: entry.ReasonRevokedUnverifiedLegacy,
			},
		},
	}

	src := With(nil, hub, time.UTC)
	src.Begin(st, "2026-12-21")
	_ = src.agentEntries(context.Background(), day2.Add(-time.Hour), day2.Add(time.Hour))

	for _, id := range []string{"host-a/ses-disp", "host-a/ses-meta"} {
		lines, err := src.agentDay(context.Background(), id, "2026-12-21")
		if err != nil || len(lines) == 0 {
			t.Fatalf("agentDay(%s) = %+v (err=%v)", id, lines, err)
		}
		for _, ln := range lines {
			if !strings.Contains(ln, "Persona:") || strings.Contains(ln, "我:") {
				t.Fatalf("rewritten managed session %s attributed turn to owner: %q", id, ln)
			}
		}
	}
	if _, err := src.agentDay(context.Background(), "host-a/ses-unv", "2026-12-21"); err != nil {
		t.Fatalf("agentDay(host-a/ses-unv): %v", err)
	}
	src.End(st, "2026-12-21", 3)

	if st.Cursors[cursorKey("host-a/ses-disp")] != "2|2026-12-21" ||
		st.Cursors[cursorKey("host-a/ses-meta")] != "1|2026-12-21" ||
		st.Cursors[cursorKey("host-a/ses-unv")] != "1|2026-12-21" {
		t.Fatalf("cursors did not reset downward on rewrite: %+v", st.Cursors)
	}
	disp := st.SeenSessions["host-a/ses-disp"]
	if disp.SessionClass != entry.SessionDispatchedTask || disp.SessionClassReason != ReasonFirstMsgNotice ||
		!disp.ByPersona || disp.Cwd != "/ops/runner" ||
		disp.FirstMsgOrigin != "notice" || disp.FirstMsgRelay != relay.RelayPersonaStrong {
		t.Fatalf("ses-disp lost provenance on rewrite: %+v", disp)
	}
	meta := st.SeenSessions["host-a/ses-meta"]
	if meta.SessionClass != entry.SessionMetaDev || meta.SessionClassReason != ReasonMetaDev ||
		meta.Cwd != "/repos/app" || meta.FirstMsgOrigin != "notice" || meta.FirstMsgRelay != relay.RelayPersonaStrong {
		t.Fatalf("ses-meta lost provenance on rewrite: %+v", meta)
	}
	metaEv := entry.Evidence{
		Source: entry.SrcAgent, Ref: "agents/host-a/ses-meta", Day: "2026-12-21",
		Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionMetaDev, Authority: entry.AuthDirectSelfCorrection,
	}
	if !entry.IsUntrustedAgentEvidenceWithHint(metaEv, st.QuoteHint(metaEv.Ref)) {
		t.Fatalf("dispatched meta_dev self-correction became trusted after rewrite: hint=%+v", st.QuoteHint(metaEv.Ref))
	}
	unv := st.SeenSessions["host-a/ses-unv"]
	if unv.SessionClass != "" || unv.SessionClassReason != entry.ReasonRevokedUnverifiedLegacy {
		t.Fatalf("ses-unv fell back from unverified on rewrite: %+v", unv)
	}
}
