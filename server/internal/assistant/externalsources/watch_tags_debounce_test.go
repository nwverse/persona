package externalsources

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	w "github.com/nwverse/persona/server/internal/assistantwire"
)

type listingWatchFakeStore struct {
	*watchFakeStore
}

func (s *listingWatchFakeStore) ListExternalWatches(_ context.Context, space string, status w.ExternalWatchStatus) ([]w.ExternalWatch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []w.ExternalWatch
	for _, watch := range s.watches {
		if watch.Space != space {
			continue
		}
		if status != "" && watch.Status != status {
			continue
		}
		out = append(out, watch)
	}
	return out, nil
}

func TestWatchSourceCreateListAndViewWithTagsAndDebounce(t *testing.T) {
	store := &listingWatchFakeStore{watchFakeStore: newWatchFakeStore()}
	h := newWatchHost(t, store.watchFakeStore)
	h.SetStore(store)
	h.ownerTexts = []string{"Watch Lark listen groups and coalesce for 90s"}
	h.fleetOK = true

	// 1) Create with explicit target_session_id + tags + debounce_seconds still requires owner card.
	args := `{"action":"create","title":"Listen triage","external_ref":{"provider":"lark"},"kinds":["group"],"tags":{"feed_group":["listen"]},"debounce_seconds":90,"on_match":"wake","target_session_id":"triage-sess","user_requested":true}`
	res := runWatchTool(t, h, args)
	if res.IsError {
		t.Fatalf("create failed: %+v", res)
	}
	if len(h.cards) != 1 {
		t.Fatalf("cards=%d, want 1", len(h.cards))
	}
	card := h.cards[0]
	for _, want := range []string{"Tags: feed_group=listen.", "Trailing debounce:", "90s", "Target session: triage-sess on server."} {
		if !strings.Contains(card.Summary, want) {
			t.Errorf("card summary lacks %q:\n%s", want, card.Summary)
		}
	}
	var shown struct {
		Action string               `json:"action"`
		Watch  w.ExternalWatchInput `json:"watch"`
	}
	if err := json.Unmarshal(card.ToolInput, &shown); err != nil {
		t.Fatalf("unmarshal card input: %v", err)
	}
	if !slices.Equal(shown.Watch.PreFilter.Tags["feed_group"], []string{"listen"}) || shown.Watch.DebounceSeconds != 90 {
		t.Fatalf("card payload lost tags/debounce: %+v", shown.Watch)
	}

	// 2) Create without target_session_id persists via owner consent and round-trips through list + HTTP view.
	args2 := `{"action":"create","title":"Listen notify","external_ref":{"provider":"lark"},"kinds":["group"],"tags":{"feed_group":["listen","vip"]},"debounce_seconds":90,"on_match":"notify","user_requested":true}`
	res2 := runWatchTool(t, h, args2)
	if res2.IsError || len(store.created) != 1 {
		t.Fatalf("create2 failed: %+v created=%d", res2, len(store.created))
	}
	listRes := runWatchTool(t, h, `{"action":"list"}`)
	if listRes.IsError {
		t.Fatalf("list failed: %+v", listRes)
	}
	var listed struct {
		Watches []w.ExternalWatch `json:"watches"`
	}
	if err := json.Unmarshal([]byte(listRes.Content[0].Text), &listed); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if len(listed.Watches) != 1 || listed.Watches[0].DebounceSeconds != 90 || !slices.Equal(listed.Watches[0].PreFilter.Tags["feed_group"], []string{"listen", "vip"}) {
		t.Fatalf("listed watch = %+v", listed.Watches)
	}

	// 3) HTTP view exposes Tags, DebounceSeconds, and formatted MatchSummary.
	c := New(h, h.options()...)
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, w.ExternalWatchesPath, nil)
	externalWatchRoutes{service: c}.list(rr, req, store)
	if rr.Code != http.StatusOK {
		t.Fatalf("HTTP list status = %d", rr.Code)
	}
	var viewResp w.ExternalWatchListResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &viewResp); err != nil {
		t.Fatalf("unmarshal HTTP list: %v", err)
	}
	if len(viewResp.Watches) != 1 {
		t.Fatalf("HTTP views = %+v", viewResp.Watches)
	}
	v := viewResp.Watches[0]
	if v.DebounceSeconds != 90 || !slices.Equal(v.Tags["feed_group"], []string{"listen", "vip"}) || !strings.Contains(v.MatchSummary, "Tags: feed_group=listen|vip") {
		t.Fatalf("unexpected view: %+v", v)
	}
}

func TestWatchSourceRejectsEmptyTagsAndWrongActionArguments(t *testing.T) {
	store := newWatchFakeStore()
	h := newWatchHost(t, store)
	for _, args := range []string{
		`{"action":"create","external_ref":{"provider":"lark"},"tags":{},"on_match":"notify"}`,
		`{"action":"create","external_ref":{"provider":"lark"},"tags":{"feed_group":[]},"on_match":"notify"}`,
		`{"action":"create","external_ref":{"provider":"lark"},"delay_seconds":30,"debounce_seconds":90,"on_match":"notify"}`,
		`{"action":"list","tags":{"feed_group":["listen"]}}`,
		`{"action":"list","debounce_seconds":90}`,
		`{"action":"pause","watch_id":"w1","tags":{"feed_group":["listen"]}}`,
		`{"action":"resume","watch_id":"w1","debounce_seconds":90}`,
		`{"action":"delete","watch_id":"w1","debounce_seconds":90}`,
	} {
		if res := runWatchTool(t, h, args); !res.IsError {
			t.Errorf("expected error for %s, got %+v", args, res)
		}
	}
}
