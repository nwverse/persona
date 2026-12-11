package uiplacementshttp

import (
	"bytes"
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func placementsOn(buckets []assistantwire.UIPlacementBucket, scope assistantwire.UIPlacementScope, region assistantwire.UIPlacementRegionID, host string) []string {
	var entries []string
	for _, bucket := range buckets {
		if bucket.Scope == scope && bucket.RegionID == region {
			for _, entry := range bucket.Entries {
				if entry.Binding != nil && slices.Contains(entry.Binding.Hosts, host) {
					entries = append(entries, entry.ID.String()+"="+string(entry.Visibility))
				}
			}
		}
	}
	return entries
}

func TestPublicRecommendationInitializesWebCatalog(t *testing.T) {
	store := &platformtest.MemStore{}
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, nil, nil)
	state := response[assistantwire.UIPlacementState](t,
		uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPath, "example-hub", "full", nil), http.StatusOK)
	for _, tc := range []struct {
		region assistantwire.UIPlacementRegionID
		want   string
	}{
		{ConversationHeader, `
			core/conversation.tasks=pinned core/conversation.locate-in-sidebar=pinned core/conversation.session-overview=pinned
			core/conversation.files=pinned core/conversation.new-chat=pinned core/conversation.share=more core/conversation.find=more
			core/conversation.knowledge=more core/conversation.ask-on-side=more core/conversation.rename=more
			core/conversation.export=more core/conversation.archive=more`},
		{"core/message.footer", `
			core/message.copy=pinned core/message.fork=pinned core/message.quote=pinned core/message.translate=pinned core/message.turn-usage=pinned
			core/message.pin=more core/message.forward=more core/message.share-image=more core/message.star=more core/message.save-as-prompt=more`},
		{"core/message.selection-toolbar", `
			core/message.selection-copy=pinned core/message.selection-share=pinned core/message.selection-translate=pinned
			core/message.selection-ask-on-side=pinned core/message.selection-add-image=pinned`},
		{"core/composer.actions", `
			core/composer.open-attachments=pinned core/composer.model=pinned module/voice/dictation=pinned core/composer.context-meter=pinned
			core/composer.attach-local=more core/composer.attach-plan=more core/composer.reference-file=more
			core/composer.reference-session=more core/composer.reference-skill=more`},
		{"core/files.preview-toolbar", `
			core/files.view-mode=pinned core/files.edit=pinned core/files.review-comments=pinned
			core/files.publish-review=more core/files.preview-reload=more core/files.preview-history=more`},
		{"core/navigation.sidebar-header", `
			core/navigation.search-chats=pinned core/navigation.open-split=pinned core/navigation.theme=pinned core/navigation.fullscreen=hidden`},
		{"core/navigation.sidebar-conversations", "core/navigation.conversation-display=pinned core/navigation.conversation-create=pinned"},
		{"core/navigation.mobile-tab-bar", "core/navigation.phone-messages=hidden core/navigation.phone-external-chats=pinned"},
		{"core/inbox.list-toolbar", "core/inbox.filters=pinned core/inbox.search=pinned core/inbox.folders=pinned core/inbox.source-scopes=pinned"},
	} {
		t.Run(tc.region.String(), func(t *testing.T) {
			want := strings.Fields(tc.want)
			if got := placementsOn(state.Effective, "regular", tc.region, "web"); !slices.Equal(got, want) {
				t.Fatalf("regular Web placements = %v, want %v", got, want)
			}
			if tc.region == ConversationHeader {
				for i, entry := range want {
					if id, pinned := strings.CutSuffix(entry, "=pinned"); pinned {
						want[i] = id + "=more"
					}
				}
			}
			if got := placementsOn(state.Effective, "compact", tc.region, "web"); !slices.Equal(got, want) {
				t.Fatalf("compact Web placements = %v, want %v", got, want)
			}
		})
	}
	row, _ := store.Raw(settingKey(state.Layout.Owner))
	t.Logf("initialized public layout is %d bytes", len(row))
}

func TestPublicRecommendationPreservesNativeHeaderDefaults(t *testing.T) {
	rec := publicRecommendation()
	owner := assistantwire.UIPlacementOwnerRef{Kind: assistantwire.UIPlacementOwnerKindHubPublic, HubScope: "example-hub", ManagerID: "carrier"}
	row, err := uiplacementsadapt.Initialize(uiplacementsadapt.Record{}, owner, "initial", rec.Baseline)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		scope assistantwire.UIPlacementScope
		want  string
	}{
		{"android:compact", `
			core/conversation.session-overview=more core/conversation.files=more core/conversation.new-chat=pinned core/conversation.share=more
			core/conversation.find=more core/conversation.knowledge=more core/conversation.rename=more
			core/conversation.topics=pinned core/conversation.terminal=more`},
		{"android:regular", `
			core/conversation.session-overview=more core/conversation.files=more core/conversation.new-chat=pinned core/conversation.share=more
			core/conversation.find=more core/conversation.knowledge=more core/conversation.rename=more
			core/conversation.topics=pinned core/conversation.terminal=more`},
		{"harmony:compact", `
			core/conversation.files=more core/conversation.new-chat=pinned core/conversation.share=more core/conversation.ask-on-side=more
			core/conversation.export=more core/conversation.topics=more core/conversation.terminal=more`},
		{"harmony:regular", `
			core/conversation.new-chat=pinned core/conversation.share=more core/conversation.ask-on-side=more
			core/conversation.export=more core/conversation.topics=more`},
		{"ios:compact", `
			core/conversation.session-overview=pinned core/conversation.files=more core/conversation.new-chat=pinned
			core/conversation.share=more core/conversation.knowledge=more core/conversation.rename=more core/conversation.terminal=more`},
		{"ios:regular", `
			core/conversation.session-overview=pinned core/conversation.files=more core/conversation.share=pinned
			core/conversation.knowledge=more core/conversation.rename=more core/conversation.terminal=more`},
		{"macos:regular", "core/conversation.terminal=pinned"},
	} {
		t.Run(string(tc.scope), func(t *testing.T) {
			view, err := uiplacementsadapt.Project(row, rec, tc.scope)
			if err != nil {
				t.Fatal(err)
			}
			host, _, _ := strings.Cut(string(tc.scope), ":")
			if got, want := placementsOn(view, tc.scope, ConversationHeader, host), strings.Fields(tc.want); !slices.Equal(got, want) {
				t.Fatalf("native header placements = %v, want %v", got, want)
			}
		})
	}
}

func TestPublicRecommendationKeepsAcceptedLayoutUntilAdoption(t *testing.T) {
	store := &platformtest.MemStore{}
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {}, nil)
	const hub = "example-hub"
	const footer assistantwire.UIPlacementRegionID = "core/message.footer"
	const scope assistantwire.UIPlacementScope = "web:regular"
	// This owner had already accepted the previous recommendation, including Android Find and Apple Terminal.
	legacy := assistantwire.UIPlacementLayout{
		Owner:    assistantwire.UIPlacementOwnerRef{Kind: assistantwire.UIPlacementOwnerKindHubPublic, HubScope: hub, ManagerID: "carrier"},
		Revision: "accepted-before-upgrade",
		Baseline: []assistantwire.UIPlacementBucket{
			{Scope: "global", RegionID: ConversationHeader, Entries: []assistantwire.UIPlacementEntry{
				{ID: ConversationTasks, Binding: &assistantwire.UIPlacementBinding{Hosts: []string{"web"}}, Visibility: "pinned"},
				{ID: conversationTopics, Binding: &assistantwire.UIPlacementBinding{Hosts: []string{"harmony"}}, Visibility: "more"},
				{ID: conversationFind, Binding: &assistantwire.UIPlacementBinding{Hosts: []string{"android"}}, Visibility: "more"},
				{ID: conversationTerminal, Binding: &assistantwire.UIPlacementBinding{Hosts: []string{"ios", "macos"}}, Visibility: "more"},
			}},
			{Scope: "compact", RegionID: ConversationHeader, Entries: []assistantwire.UIPlacementEntry{{ID: ConversationTasks, Visibility: "more"}}},
			{Scope: "macos:regular", RegionID: ConversationHeader, Entries: []assistantwire.UIPlacementEntry{{ID: conversationTerminal, Visibility: "pinned"}}},
		},
		Overrides: []assistantwire.UIPlacementBucket{
			{Scope: scope, RegionID: ConversationHeader, Entries: []assistantwire.UIPlacementEntry{{ID: ConversationTasks, Visibility: "hidden"}}},
		},
	}
	key := settingKey(legacy.Owner)
	original := encode(t, legacy)
	store.SetRaw(key, original)
	get := func() assistantwire.UIPlacementState {
		return response[assistantwire.UIPlacementState](t,
			uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPath, hub, "full", nil), http.StatusOK)
	}
	before := get()
	if current, _ := store.Raw(key); !bytes.Equal(current, original) || before.Layout.Revision != legacy.Revision {
		t.Fatal("the new recommendation rewrote the accepted public layout")
	}
	oldRecommendation := recommendation(legacy.Baseline)
	if before.Recommendation.Digest == oldRecommendation.Digest {
		t.Fatal("the recommendation digest did not change")
	}
	for _, tc := range []struct {
		scope assistantwire.UIPlacementScope
		host  string
	}{
		{"web:compact", "web"}, {scope, "web"}, {"android:compact", "android"},
		{"harmony:compact", "harmony"}, {"ios:compact", "ios"}, {"macos:regular", "macos"},
	} {
		record := uiplacementsadapt.Record{Stored: original}
		oldView, err := uiplacementsadapt.Project(record, oldRecommendation, tc.scope)
		if err != nil {
			t.Fatal(err)
		}
		newView, err := uiplacementsadapt.Project(record, before.Recommendation, tc.scope)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := placementsOn(newView, tc.scope, ConversationHeader, tc.host), placementsOn(oldView, tc.scope, ConversationHeader, tc.host); !slices.Equal(got, want) {
			t.Errorf("%s changed across the upgrade: %v, want %v", tc.scope, got, want)
		}
	}
	if got := placementsOn(before.Effective, scope, footer, "web"); len(got) != 0 {
		t.Fatalf("new footer became effective before adoption: %v", got)
	}

	copyMessage := assistantwire.UIPlacementTarget{Scope: scope, RegionID: footer, ID: "core/message.copy"}
	quoteMessage := assistantwire.UIPlacementTarget{Scope: scope, RegionID: footer, ID: "core/message.quote"}
	patch := func(revision assistantwire.UIPlacementRevision, status int, ops ...assistantwire.UIPlacementOp) {
		t.Helper()
		req := assistantwire.UIPlacementPatch{Owner: legacy.Owner, Revision: revision, Operations: ops}
		recorded := uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath, hub, "full", encode(t, req))
		if recorded.Code != status {
			t.Fatalf("PATCH returned %d, want %d: %s", recorded.Code, status, recorded.Body)
		}
	}
	hide := assistantwire.UIPlacementOp{Op: assistantwire.UIPlacementOpSetVisibility, Target: &quoteMessage, Visibility: "hidden"}
	patch(before.Layout.Revision, http.StatusBadRequest, hide)
	patch(before.Layout.Revision, http.StatusOK, assistantwire.UIPlacementOp{
		Op: assistantwire.UIPlacementOpAdoptRecommendation, Revision: before.Layout.Revision, RecommendationDigest: before.Recommendation.Digest,
		Confirmed: []assistantwire.UIPlacementConfirmation{
			{Target: copyMessage, Leaf: assistantwire.UIPlacementLeafBinding},
			{Target: quoteMessage, Leaf: assistantwire.UIPlacementLeafBinding},
		},
	})
	requireFooter := func(want ...string) assistantwire.UIPlacementRevision {
		t.Helper()
		state := get()
		if got := placementsOn(state.Effective, scope, footer, "web"); !slices.Equal(got, want) {
			t.Fatalf("footer = %v, want %v", got, want)
		}
		if got := placementsOn(state.Effective, "web:compact", footer, "web"); len(got) != 0 {
			t.Fatalf("web:regular adoption reached web:compact: %v", got)
		}
		return state.Layout.Revision
	}
	revision := requireFooter("core/message.copy=pinned", "core/message.quote=pinned")
	patch(revision, http.StatusOK, hide,
		assistantwire.UIPlacementOp{Op: assistantwire.UIPlacementOpMoveBefore, Target: &quoteMessage, BeforeID: copyMessage.ID})
	revision = requireFooter("core/message.quote=hidden", "core/message.copy=pinned")
	patch(revision, http.StatusOK,
		assistantwire.UIPlacementOp{Op: assistantwire.UIPlacementOpClearOverride, Target: &quoteMessage, Leaf: assistantwire.UIPlacementLeafVisibility},
		assistantwire.UIPlacementOp{Op: assistantwire.UIPlacementOpClearOverride, Target: &quoteMessage, Leaf: assistantwire.UIPlacementLeafOrder})
	requireFooter("core/message.copy=pinned", "core/message.quote=pinned")
}
