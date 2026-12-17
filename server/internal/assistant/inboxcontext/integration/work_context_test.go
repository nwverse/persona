package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
)

type workContextHub struct {
	draftServiceHub
	mu        sync.Mutex
	cfgErr    error
	sendCalls int
}

func (h *workContextHub) AppCall(ctx context.Context, call assistant.AppCall) (json.RawMessage, error) {
	if call.Method == w.InboxConfigMethod {
		h.mu.Lock()
		err := h.cfgErr
		h.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return h.draftServiceHub.AppCall(ctx, call)
	}
	if strings.Contains(call.Method, "reply") || strings.Contains(call.Method, "send") {
		h.mu.Lock()
		h.sendCalls++
		h.mu.Unlock()
	}
	return h.draftServiceHub.AppCall(ctx, call)
}

func newWorkContextHarness(t *testing.T, reply string, cfg w.InboxConfig) (*assistant.Service, *draftServiceMemStore, *workContextHub, *capturedDraftLLM) {
	t.Helper()
	capLLM := &capturedDraftLLM{}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var req struct {
			MaxTokens int    `json:"max_tokens"`
			System    string `json:"system"`
			Messages  []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(rw, err.Error(), http.StatusBadRequest)
			return
		}
		capLLM.mu.Lock()
		capLLM.calls++
		capLLM.maxTokens = req.MaxTokens
		capLLM.system = req.System
		if len(req.Messages) > 0 {
			capLLM.user = req.Messages[0].Content
		}
		capLLM.mu.Unlock()
		rw.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(rw).Encode(map[string]any{
			"content": []map[string]any{{"type": "text", "text": reply}},
		})
	}))
	t.Cleanup(srv.Close)

	keyFile := filepath.Join(t.TempDir(), "api.key")
	if err := os.WriteFile(keyFile, []byte("synthetic-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	kbDir := t.TempDir()
	if _, err := kb.NewStore(kbDir); err != nil {
		t.Fatal(err)
	}
	st := newDraftServiceMemStore()
	hub := &workContextHub{
		draftServiceHub: draftServiceHub{
			hello: assistant.Hello{
				Owner:  "Owner",
				Locale: "en",
				KB:     &w.KBSettings{},
				Models: w.HubModels{AI: aiwire.Config{BaseURL: srv.URL, APIKeyFile: keyFile, Model: "synthetic-model"}},
			},
			cfg: cfg,
		},
	}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		KB:      &knowledge.Options{Dir: kbDir},
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	stopAssistant(t, svc)
	return svc, st, hub, capLLM
}

func callWorkContext(t *testing.T, svc *assistant.Service, method, path, body string, headers map[string]string) (int, map[string]any, string) {
	t.Helper()
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	raw := rec.Body.String()
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out, raw
}

func TestAIVisibleInboxListMatchesModelGate(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	svc, st, _, _ := newWorkContextHarness(t, "Draft text", w.InboxConfig{
		Visibility: &w.InboxVisibilityConfig{
			Sources: []string{"acme"},
			Chats:   []string{"synthetic-private"},
		},
	})

	hidden := &assistant.InboxItem{
		ID:        "acme:unsupported",
		Source:    "acme",
		Kind:      assistant.KindGroup,
		Account:   "acme",
		Title:     "SECRET-UNSUPPORTED-PROVIDER",
		Preview:   "SECRET-UNSUPPORTED-PROVIDER preview",
		Context:   "SECRET-UNSUPPORTED-PROVIDER body",
		Tier:      assistant.TierAction,
		StartedAt: now,
		UpdatedAt: now,
		Connector: &assistant.InboxConnector{
			Thread: "opaque",
			Tags:   []connector.Tag{{Key: connector.TagChat, Value: "synthetic-allowed"}},
		},
	}
	shown := &assistant.InboxItem{
		ID:        "lark:f1:visible",
		Source:    "lark",
		Kind:      assistant.KindDM,
		Account:   "feishu",
		Title:     "Visible DM",
		Tier:      assistant.TierAction,
		StartedAt: now,
		UpdatedAt: now,
		Lark:      &assistant.InboxLark{FeedID: "f1"},
	}
	doneAt := now
	done := &assistant.InboxItem{
		ID:        "lark:f1:done",
		Source:    "lark",
		Kind:      assistant.KindDM,
		Account:   "feishu",
		Title:     "Done DM",
		Tier:      assistant.TierAction,
		StartedAt: now.Add(-time.Hour),
		UpdatedAt: now,
		DoneAt:    &doneAt,
		DoneBy:    "user",
		Lark:      &assistant.InboxLark{FeedID: "f1"},
		Chain: []assistant.InboxChainEntry{
			{Kind: assistant.ChainConcluded, At: now.Add(-time.Minute), Text: "first"},
			{Kind: assistant.ChainConcluded, At: now, Text: "last"},
		},
	}
	seedInboxItem(t, st, hidden)
	seedInboxItem(t, st, shown)
	seedInboxItem(t, st, done)

	fullHeaders := map[string]string{assistant.RoleHeader: "full"}
	code, all, allRaw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox?sources=all&folded=omit&chain=last", "", fullHeaders)
	if code != http.StatusOK || !strings.Contains(allRaw, hidden.ID) || all["ai_visible"] != nil {
		t.Fatalf("owner list without ai_visible: code=%d ai_visible=%v raw=%s", code, all["ai_visible"], allRaw)
	}

	code, out, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox?sources=all&folded=omit&chain=last&ai_visible=1", "", fullHeaders)
	if code != http.StatusOK || out["ai_visible"] != true || !strings.Contains(raw, shown.ID) || !strings.Contains(raw, `"chain_count":2`) {
		t.Fatalf("ai_visible list mismatch: code=%d ai_visible=%v raw=%s", code, out["ai_visible"], raw)
	}
	if strings.Contains(raw, hidden.ID) || strings.Contains(raw, "SECRET-UNSUPPORTED-PROVIDER") {
		t.Fatalf("ai_visible list leaked unsupported-provider item: %s", raw)
	}
}

func TestExtensionInboxAlwaysEnforcesAIVisibleAndFailsClosed(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	svc, st, hub, _ := newWorkContextHarness(t, "Draft text", w.InboxConfig{
		Visibility: &w.InboxVisibilityConfig{
			Sources: []string{"acme", "lark"},
			Chats:   []string{"synthetic-private"},
		},
	})

	excluded := &assistant.InboxItem{
		ID:                 "lark:priv:excluded",
		Source:             "lark",
		Kind:               assistant.KindGroup,
		Account:            "feishu",
		Title:              "SECRET-PRIVATE-CHAT",
		Tier:               assistant.TierAction,
		StartedAt:          now,
		UpdatedAt:          now,
		VisibilityExcluded: true,
		Lark:               &assistant.InboxLark{FeedID: "synthetic-private", IsGroup: true},
	}
	unsupported := &assistant.InboxItem{
		ID:        "acme:unsupported",
		Source:    "acme",
		Kind:      assistant.KindGroup,
		Account:   "acme",
		Title:     "SECRET-ACME",
		Tier:      assistant.TierAction,
		StartedAt: now,
		UpdatedAt: now,
		Connector: &assistant.InboxConnector{Thread: "t1"},
	}
	allowed := &assistant.InboxItem{
		ID:        "lark:pub:ok",
		Source:    "lark",
		Kind:      assistant.KindGroup,
		Account:   "feishu",
		Title:     "Allowed Group",
		Tier:      assistant.TierAction,
		StartedAt: now,
		UpdatedAt: now,
		Lark:      &assistant.InboxLark{FeedID: "public-room", IsGroup: true},
	}
	seedInboxItem(t, st, excluded)
	seedInboxItem(t, st, unsupported)
	seedInboxItem(t, st, allowed)

	extHeaders := map[string]string{
		assistant.RoleHeader:      "extension",
		assistant.ExtensionHeader: "work-context",
	}

	// Extension tokens get ai_visible filtering unconditionally, even without ai_visible=1, with ai_visible=0, or with ?since=.
	for _, path := range []string{
		"/api/v1/inbox?sources=all",
		"/api/v1/inbox?sources=all&ai_visible=0",
		"/api/v1/inbox?sources=all&since=stale-cursor",
	} {
		code, out, raw := callWorkContext(t, svc, http.MethodGet, path, "", extHeaders)
		if code != http.StatusOK || out["ai_visible"] != true {
			t.Fatalf("%s as extension: code=%d ai_visible=%v raw=%s", path, code, out["ai_visible"], raw)
		}
		if !strings.Contains(raw, allowed.ID) || strings.Contains(raw, "SECRET-") {
			t.Fatalf("%s as extension leaked excluded items: %s", path, raw)
		}
	}

	// GET /api/v1/inbox/{id} also enforces ai_visible for extensions.
	if code, _, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/"+excluded.ID, "", extHeaders); code != http.StatusNotFound || strings.Contains(raw, "SECRET-") {
		t.Fatalf("GET excluded item as extension: code=%d raw=%s, want 404", code, raw)
	}
	if code, _, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/"+unsupported.ID, "", extHeaders); code != http.StatusNotFound || strings.Contains(raw, "SECRET-") {
		t.Fatalf("GET unsupported-provider item as extension: code=%d raw=%s, want 404", code, raw)
	}
	if code, _, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/"+allowed.ID, "", extHeaders); code != http.StatusOK || !strings.Contains(raw, allowed.ID) {
		t.Fatalf("GET allowed item as extension: code=%d raw=%s, want 200", code, raw)
	}

	// Config read error must fail closed (503) for extensions and explicit ai_visible=1 callers.
	hub.mu.Lock()
	hub.cfgErr = errors.New("inbox config unavailable")
	hub.mu.Unlock()

	for _, tc := range []struct {
		path    string
		headers map[string]string
	}{
		{"/api/v1/inbox?sources=all", extHeaders},
		{"/api/v1/inbox/" + allowed.ID, extHeaders},
		{"/api/v1/inbox?sources=all&ai_visible=1", map[string]string{assistant.RoleHeader: "full"}},
	} {
		code, _, raw := callWorkContext(t, svc, http.MethodGet, tc.path, "", tc.headers)
		if code != http.StatusServiceUnavailable || strings.Contains(raw, allowed.ID) || strings.Contains(raw, "SECRET-") {
			t.Fatalf("%s with unavailable config: code=%d raw=%s, want 503 fail-closed", tc.path, code, raw)
		}
	}
}

func TestInboxMentionedFieldExcludesAtAllOnlyNotices(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	svc, st, _, _ := newWorkContextHarness(t, "Draft text", w.InboxConfig{})

	items := []*assistant.InboxItem{
		{
			ID: "lark:at-all-only", Source: "lark", Kind: assistant.KindMention, Account: "feishu",
			Title: "Holiday notice", Tier: assistant.TierFYI, StartedAt: now, UpdatedAt: now,
			Lark: &assistant.InboxLark{FeedID: "g1", IsGroup: true, AtAll: true, MentionPosition: "12"},
		},
		{
			ID: "lark:at-all-and-me", Source: "lark", Kind: assistant.KindMention, Account: "feishu",
			Title: "Review please", Tier: assistant.TierAction, StartedAt: now, UpdatedAt: now,
			Lark: &assistant.InboxLark{FeedID: "g2", IsGroup: true, AtAll: true, AtMe: true, MentionPosition: "14"},
		},
		{
			ID: "lark:at-me", Source: "lark", Kind: assistant.KindMention, Account: "feishu",
			Title: "Direct ping", Tier: assistant.TierAction, StartedAt: now, UpdatedAt: now,
			Lark: &assistant.InboxLark{FeedID: "g3", IsGroup: true, AtMe: true},
		},
		{
			ID: "github:mention", Source: "github", Kind: assistant.KindMention, Account: "gh",
			Title: "PR review requested", Tier: assistant.TierAction, StartedAt: now, UpdatedAt: now,
			Connector: &assistant.InboxConnector{Thread: "org/repo#42"},
		},
		{
			ID: "github:group", Source: "github", Kind: assistant.KindGroup, Account: "gh",
			Title: "Issue activity", Tier: assistant.TierFYI, StartedAt: now, UpdatedAt: now,
			Connector: &assistant.InboxConnector{Thread: "org/repo#43"},
		},
	}
	for _, it := range items {
		seedInboxItem(t, st, it)
	}

	extHeaders := map[string]string{
		assistant.RoleHeader:      "extension",
		assistant.ExtensionHeader: "work-context",
	}
	code, _, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox?sources=all", "", extHeaders)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/inbox: %d %s", code, raw)
	}
	var resp struct {
		Items []struct {
			ID        string `json:"id"`
			Mentioned bool   `json:"mentioned"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, it := range resp.Items {
		got[it.ID] = it.Mentioned
	}
	want := map[string]bool{
		"lark:at-all-only":   false,
		"lark:at-all-and-me": true,
		"lark:at-me":         true,
		"github:mention":     true,
		"github:group":       false,
	}
	for id, wantMentioned := range want {
		if got[id] != wantMentioned {
			t.Errorf("item %s mentioned = %v, want %v", id, got[id], wantMentioned)
		}
	}
}

func TestDraftPublishSuggestionCreatesConfirmCardWithoutSending(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	svc, st, hub, capLLM := newWorkContextHarness(t, "Thanks, I will review the schema freeze before 3pm.", w.InboxConfig{})

	openItem := &assistant.InboxItem{
		ID:        "example:draft-card",
		Source:    "example",
		Kind:      assistant.KindDM,
		Account:   "example",
		Title:     "Schema freeze",
		Sender:    "Alex Example",
		Preview:   "Can you review before 3pm?",
		Context:   "Alex Example: Can you review before 3pm?",
		Tier:      assistant.TierAction,
		StartedAt: now,
		UpdatedAt: now,
		Connector: &assistant.InboxConnector{Thread: "example-org/example-repo#7", CanReply: true},
	}
	excludedItem := &assistant.InboxItem{
		ID:                 "example:draft-excluded",
		Source:             "example",
		Kind:               assistant.KindDM,
		Account:            "example",
		Title:              "Private thread",
		Sender:             "Private Sender",
		Tier:               assistant.TierAction,
		StartedAt:          now,
		UpdatedAt:          now,
		VisibilityExcluded: true,
		Connector:          &assistant.InboxConnector{Thread: "example-org/example-repo#8", CanReply: true},
	}
	seedInboxItem(t, st, openItem)
	seedInboxItem(t, st, excludedItem)

	storedOf := func(id string) *assistant.InboxItem {
		raw, ok, err := st.InboxItem(t.Context(), id)
		if err != nil || !ok {
			t.Fatalf("stored %s: ok=%v err=%v", id, ok, err)
		}
		var row assistant.InboxItem
		if err := json.Unmarshal(raw, &row); err != nil {
			t.Fatal(err)
		}
		return &row
	}

	extHeaders := map[string]string{
		assistant.RoleHeader:      "extension",
		assistant.ExtensionHeader: "work-context",
	}
	code, out, raw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+openItem.ID+"/draft",
		`{"instruction":"say I will review before 3pm","publish_suggestion":true}`, extHeaders)
	ver, _ := out["suggestion_version"].(float64)
	hub.mu.Lock()
	sentCalls := hub.sendCalls
	hub.mu.Unlock()
	stored := storedOf(openItem.ID)
	if code != http.StatusOK || out["text"] == "" || ver <= 0 || sentCalls != 0 ||
		stored.Suggestion == nil || stored.Suggestion.Kind != assistant.SuggestReply ||
		stored.Suggestion.Version != int(ver) || stored.Suggestion.ReplyPublicationPending ||
		stored.Suggestion.PublishedByExtension != "work-context" || stored.Suggestion.OnDemand ||
		!strings.Contains(stored.Suggestion.Text, "3pm") {
		t.Fatalf("publish draft mismatch: code=%d raw=%s sent=%d stored=%+v", code, raw, sentCalls, stored.Suggestion)
	}

	// Fallback text without instruction publishes directly without calling the model or sending.
	capLLM.mu.Lock()
	callsBefore := capLLM.calls
	capLLM.mu.Unlock()
	code2, out2, raw2 := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+openItem.ID+"/draft",
		`{"text":"I will review right after lunch.","publish_suggestion":true}`, extHeaders)
	capLLM.mu.Lock()
	callsAfter := capLLM.calls
	capLLM.mu.Unlock()
	ver2, _ := out2["suggestion_version"].(float64)
	stored2 := storedOf(openItem.ID)
	if code2 != http.StatusOK || callsAfter != callsBefore || ver2 <= ver || out2["text"] != "I will review right after lunch." ||
		stored2.Suggestion == nil || stored2.Suggestion.PublishedByExtension != "work-context" || stored2.Suggestion.OnDemand {
		t.Fatalf("fallback publish draft mismatch: code=%d raw=%s llmCalls=%d->%d stored=%+v", code2, raw2, callsBefore, callsAfter, stored2.Suggestion)
	}

	// An extension token must never confirm a reply suggestion card (403, nothing sent).
	confirmCode, _, confirmRaw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+openItem.ID+"/suggestion",
		fmt.Sprintf(`{"version":%d,"action":"confirm"}`, int(ver2)), extHeaders)
	hub.mu.Lock()
	sentAfterConfirm := hub.sendCalls
	hub.mu.Unlock()
	if confirmCode != http.StatusForbidden || sentAfterConfirm != 0 {
		t.Fatalf("extension confirm suggestion: code=%d sent=%d raw=%s, want 403 and 0 sends", confirmCode, sentAfterConfirm, confirmRaw)
	}

	// Visibility-excluded items must return 404 and never receive a draft or confirmation card.
	code3, _, raw3 := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+excludedItem.ID+"/draft",
		`{"instruction":"say yes","text":"Yes.","publish_suggestion":true}`, extHeaders)
	if code3 != http.StatusNotFound || storedOf(excludedItem.ID).Suggestion != nil {
		t.Fatalf("visibility-excluded item got draft/suggestion: code=%d raw=%s stored=%+v", code3, raw3, storedOf(excludedItem.ID).Suggestion)
	}
}

func TestExtensionSiblingInboxReadAndWriteRoutesEnforceAIVisible(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	doneAt := now.Add(-time.Hour)
	hiddenCfg := w.InboxConfig{
		Visibility: &w.InboxVisibilityConfig{
			Sources: []string{"lark"},
			Chats:   []string{"chat-hidden"},
		},
	}
	svc, st, hub, _ := newWorkContextHarness(t, "ok", hiddenCfg)

	visibleOpen := &assistant.InboxItem{
		ID: "lark:vis-open", Source: "lark", Kind: assistant.KindGroup, Account: "feishu",
		Title: "Public Thread", Preview: "Public open", Tier: assistant.TierAction,
		StartedAt: now, UpdatedAt: now, Lark: &assistant.InboxLark{FeedID: "chat-public", IsGroup: true},
	}
	hiddenOpen := &assistant.InboxItem{
		ID: "lark:hid-open", Source: "lark", Kind: assistant.KindGroup, Account: "feishu",
		Title: "SECRETOPEN", Preview: "SECRETOPEN preview", Tier: assistant.TierAction,
		StartedAt: now, UpdatedAt: now, Lark: &assistant.InboxLark{FeedID: "chat-hidden", IsGroup: true},
		Parent: &assistant.InboxParent{Kind: assistant.ParentInbox, ID: "lark:vis-open"},
	}
	visibleDone := &assistant.InboxItem{
		ID: "lark:vis-done", Source: "lark", Kind: assistant.KindGroup, Account: "feishu",
		Title: "Public Done", Preview: "Public done", Tier: assistant.TierAction,
		StartedAt: doneAt, UpdatedAt: doneAt, DoneAt: &doneAt, DoneBy: "user",
		Lark: &assistant.InboxLark{FeedID: "chat-public", IsGroup: true},
	}
	hiddenDone := &assistant.InboxItem{
		ID: "lark:hid-done", Source: "lark", Kind: assistant.KindGroup, Account: "feishu",
		Title: "SECRETDONE", Preview: "SECRETDONE preview", Tier: assistant.TierAction,
		StartedAt: doneAt, UpdatedAt: doneAt, DoneAt: &doneAt, DoneBy: "user",
		Lark: &assistant.InboxLark{FeedID: "chat-hidden", IsGroup: true},
	}
	for _, it := range []*assistant.InboxItem{visibleOpen, hiddenOpen, visibleDone, hiddenDone} {
		seedInboxItem(t, st, it)
	}

	extHeaders := map[string]string{
		assistant.RoleHeader:      "extension",
		assistant.ExtensionHeader: "work-context",
	}

	// Read routes filter out hidden items and return 404 on hidden tree targets.
	if code, _, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/done?sources=all", "", extHeaders); code != http.StatusOK || strings.Contains(raw, "SECRETDONE") || !strings.Contains(raw, "lark:vis-done") {
		t.Fatalf("GET /inbox/done leaked or dropped visible: %d %s", code, raw)
	}
	if code, out, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/done/days?tz=UTC&sources=all", "", extHeaders); code != http.StatusOK {
		t.Fatalf("GET /inbox/done/days: %d %s", code, raw)
	} else {
		days, _ := out["days"].([]any)
		if len(days) != 1 || days[0].(map[string]any)["count"] != float64(1) {
			t.Fatalf("GET /inbox/done/days counted hidden done item: %s", raw)
		}
	}
	if code, _, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/tree/inbox/"+hiddenOpen.ID, "", extHeaders); code != http.StatusNotFound || strings.Contains(raw, "SECRETOPEN") {
		t.Fatalf("GET /inbox/tree on hidden target: %d %s, want 404", code, raw)
	}
	if code, _, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/tree/inbox/"+visibleOpen.ID, "", extHeaders); code != http.StatusOK || strings.Contains(raw, "SECRETOPEN") {
		t.Fatalf("GET /inbox/tree on visible parent leaked hidden child: %d %s", code, raw)
	}
	if code, _, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/groups?sources=all", "", extHeaders); code != http.StatusOK || strings.Contains(raw, "SECRET") {
		t.Fatalf("GET /inbox/groups leaked hidden item: %d %s", code, raw)
	}

	// Item-returning inbox.write routes refuse hidden items with 404 and leave them unmodified.
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/v1/inbox/" + hiddenOpen.ID + "/done", `{"done":true}`},
		{http.MethodPut, "/api/v1/inbox/" + hiddenOpen.ID + "/folder", `{"folder":"work"}`},
		{http.MethodPut, "/api/v1/inbox/" + hiddenOpen.ID + "/parent", `null`},
		{http.MethodPost, "/api/v1/inbox/" + hiddenOpen.ID + "/retry", ``},
		{http.MethodPost, "/api/v1/inbox/" + hiddenOpen.ID + "/suggestion", `{"version":1,"action":"reject"}`},
		{http.MethodPost, "/api/v1/inbox/" + hiddenOpen.ID + "/doc/status", `{"ref":"r","field":"f","value":"v"}`},
	} {
		code, _, raw := callWorkContext(t, svc, tc.method, tc.path, tc.body, extHeaders)
		if code != http.StatusNotFound || strings.Contains(raw, "SECRETOPEN") {
			t.Errorf("%s %s on hidden item: %d %s, want 404", tc.method, tc.path, code, raw)
		}
	}
	rawHidden, ok, err := st.InboxItem(t.Context(), hiddenOpen.ID)
	if err != nil || !ok {
		t.Fatalf("load hidden item: ok=%v err=%v", ok, err)
	}
	var afterHidden assistant.InboxItem
	_ = json.Unmarshal(rawHidden, &afterHidden)
	if afterHidden.DoneAt != nil || afterHidden.Folder != "" || afterHidden.Parent == nil {
		t.Fatalf("hidden item was mutated by refused extension write: %+v", afterHidden)
	}

	// Unreadable visibility config fails closed (503) across all sibling read and write routes.
	hub.mu.Lock()
	hub.cfgErr = errors.New("config unavailable")
	hub.mu.Unlock()
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/v1/inbox/done?sources=all", ""},
		{http.MethodGet, "/api/v1/inbox/done/days?tz=UTC&sources=all", ""},
		{http.MethodGet, "/api/v1/inbox/tree/inbox/" + visibleOpen.ID, ""},
		{http.MethodGet, "/api/v1/inbox/groups?sources=all", ""},
		{http.MethodPost, "/api/v1/inbox/" + visibleOpen.ID + "/done", `{"done":true}`},
		{http.MethodPut, "/api/v1/inbox/" + visibleOpen.ID + "/folder", `{"folder":"work"}`},
		{http.MethodPut, "/api/v1/inbox/" + visibleOpen.ID + "/parent", `null`},
		{http.MethodPost, "/api/v1/inbox/" + visibleOpen.ID + "/retry", ""},
		{http.MethodPost, "/api/v1/inbox/" + visibleOpen.ID + "/suggestion", `{"version":1,"action":"reject"}`},
		{http.MethodPost, "/api/v1/inbox/" + visibleOpen.ID + "/doc/status", `{"ref":"r","field":"f","value":"v"}`},
	} {
		code, _, raw := callWorkContext(t, svc, tc.method, tc.path, tc.body, extHeaders)
		if code != http.StatusServiceUnavailable || strings.Contains(raw, "SECRET") || strings.Contains(raw, "Public") {
			t.Errorf("config outage %s %s: %d %s, want 503", tc.method, tc.path, code, raw)
		}
	}
}
