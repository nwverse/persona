package integration_test

import (
	"context"
	"encoding/json"
	"errors"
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
	if code2 != http.StatusOK || callsAfter != callsBefore || ver2 <= ver || out2["text"] != "I will review right after lunch." {
		t.Fatalf("fallback publish draft mismatch: code=%d raw=%s llmCalls=%d->%d", code2, raw2, callsBefore, callsAfter)
	}

	// Visibility-excluded items must never receive a draft or confirmation card.
	code3, _, raw3 := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+excludedItem.ID+"/draft",
		`{"instruction":"say yes","text":"Yes.","publish_suggestion":true}`, extHeaders)
	if code3 == http.StatusOK || storedOf(excludedItem.ID).Suggestion != nil {
		t.Fatalf("visibility-excluded item got draft/suggestion: code=%d raw=%s stored=%+v", code3, raw3, storedOf(excludedItem.ID).Suggestion)
	}
}
