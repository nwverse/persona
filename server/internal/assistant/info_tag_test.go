package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// infoCategoryMemStore is a registry store that keeps information categories as assistant_info_categories does: a
// tagger only adds, and a category the user took away comes back only when the user adds it.
type infoCategoryMemStore struct {
	*trackRegistryStore
	mu      sync.Mutex
	rows    map[string]map[string]db.InfoCategory // ref → category → row
	readErr error
}

func (st *infoCategoryMemStore) AddInfoCategories(_ context.Context, kind, ref string, cats []string, by, model string) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.rows == nil {
		st.rows = map[string]map[string]db.InfoCategory{}
	}
	if st.rows[kind+"/"+ref] == nil {
		st.rows[kind+"/"+ref] = map[string]db.InfoCategory{}
	}
	for _, c := range cats {
		was, ok := st.rows[kind+"/"+ref][c]
		if ok && !(was.RemovedByUser && by == db.InfoCategoryByUser) {
			continue
		}
		st.rows[kind+"/"+ref][c] = db.InfoCategory{Ref: ref, Category: c, By: by, Model: model}
	}
	return nil
}

func (st *infoCategoryMemStore) RemoveInfoCategories(_ context.Context, kind, ref string, cats []string) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.rows == nil {
		st.rows = map[string]map[string]db.InfoCategory{}
	}
	if st.rows[kind+"/"+ref] == nil {
		st.rows[kind+"/"+ref] = map[string]db.InfoCategory{}
	}
	for _, c := range cats {
		st.rows[kind+"/"+ref][c] = db.InfoCategory{Ref: ref, Category: c, By: db.InfoCategoryByUser, RemovedByUser: true}
	}
	return nil
}

func (st *infoCategoryMemStore) InfoCategories(_ context.Context, kind string, refs []string) (map[string][]db.InfoCategory, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.readErr != nil {
		return nil, st.readErr
	}
	out := map[string][]db.InfoCategory{}
	for _, ref := range refs {
		for _, c := range st.rows[kind+"/"+ref] {
			out[ref] = append(out[ref], c)
		}
	}
	return out, nil
}

// infoTagModel answers a tagging call as told, keeping what it was asked.
type infoTagModel struct {
	answer string
	err    error
	system []string
	user   []string
}

func (m *infoTagModel) JSON(_ context.Context, system, user string, out any) error {
	m.system, m.user = append(m.system, system), append(m.user, user)
	if m.err != nil {
		return m.err
	}
	return json.Unmarshal([]byte(m.answer), out)
}

// The tagging prompt (#13246), byte for byte, with and without a track's focus; the text goes as the user message
// as it is; an answer keeps only the categories the manager knows, each once, in order.
func TestInfoTagPrompt(t *testing.T) {
	ctx := context.Background()
	m := &infoTagModel{answer: `{"categories":["Finance","someday","emotion","finance"," legal_id "]}`}
	got, err := tagInfoWith(ctx, m, "qa: a placeholder turn about a monthly budget", nil)
	if err != nil || !slices.Equal(got, []string{categoryEmotion, categoryFinance, categoryLegalID}) {
		t.Fatalf("tagged %v, %v", got, err)
	}
	if _, err := tagInfoWith(ctx, m, "qa: another placeholder", []string{categoryHealth, categoryFinance}); err != nil {
		t.Fatal(err)
	}
	golden(t, "info_tag", m.system[0])
	golden(t, "info_tag.focus", m.system[1])
	if m.user[0] != "qa: a placeholder turn about a monthly budget" {
		t.Errorf("user message = %q", m.user[0])
	}
	m.answer = `{"categories":[]}`
	if got, err := tagInfoWith(ctx, m, "qa: general", nil); err != nil || len(got) != 0 {
		t.Errorf("general text = %v, %v", got, err)
	}
	m.err = errors.New("qa: model down")
	if _, err := tagInfoWith(ctx, m, "qa: general", nil); err == nil {
		t.Error("a failed call tags nothing and says so")
	}
}

// A conversation's categories (#13246): its track's default categories, which nobody takes away, and what was tagged
// since; a tagger only adds, the user takes one away for good unless they add it back; a store that cannot be read
// says the categories are not all known.
func TestConversationCategories(t *testing.T) {
	ctx := context.Background()
	st := &infoCategoryMemStore{trackRegistryStore: &trackRegistryStore{memStore: &memStore{}, rows: []db.Track{
		{Slug: "qa-finance", Kind: trackKindSpace, Template: trackTemplateSpace, DefaultCategories: []string{categoryFinance}},
		{Slug: "qa-plain", Kind: trackKindSpace, Template: trackTemplateSpace},
	}}}
	s := newServiceOn(t, newFakeHub(), st)
	s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: "qa-machine", SessionID: "qa-main", Space: ""},
		{MachineID: "qa-machine", SessionID: "qa-plain-1", Space: "qa-plain"},
		{MachineID: "qa-machine", SessionID: "qa-finance-1", Space: "qa-finance"},
		{MachineID: "qa-machine", SessionID: "qa-health-1", Space: SpaceHealth}})
	cats := func(sid string) []string {
		t.Helper()
		got, ok := s.conversationCategories(ctx, sid)
		if !ok {
			t.Fatalf("%s: categories not known", sid)
		}
		return got
	}
	for sid, want := range map[string][]string{"qa-main": nil, "qa-plain-1": nil, "qa-finance-1": {categoryFinance},
		"qa-health-1": {categoryHealth}} {
		if got := cats(sid); !slices.Equal(got, want) {
			t.Errorf("%s = %v, want %v", sid, got, want)
		}
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.tagConversation(ctx, "qa-plain-1", []string{categoryFinance, "someday"}, infoTaggedByModel, ""))
	must(s.tagConversation(ctx, "qa-health-1", []string{categoryEmotion}, infoTaggedByAgent, ""))
	if got := cats("qa-plain-1"); !slices.Equal(got, []string{categoryFinance}) {
		t.Errorf("tagged plain = %v", got)
	}
	if got := cats("qa-health-1"); !slices.Equal(got, []string{categoryEmotion, categoryHealth}) {
		t.Errorf("tagged health = %v", got)
	}
	// The user takes finance away from the plain conversation and health from the health one: the first stays away
	// whatever the model tags again; the second is the track's floor and stays.
	must(st.RemoveInfoCategories(ctx, db.InfoCategoryConversation, "qa-plain-1", []string{categoryFinance}))
	must(st.RemoveInfoCategories(ctx, db.InfoCategoryConversation, "qa-health-1", []string{categoryHealth}))
	must(s.tagConversation(ctx, "qa-plain-1", []string{categoryFinance}, infoTaggedByModel, ""))
	if got := cats("qa-plain-1"); len(got) != 0 {
		t.Errorf("a category the user took away came back: %v", got)
	}
	if got := cats("qa-health-1"); !slices.Contains(got, categoryHealth) {
		t.Errorf("the health space's floor went away: %v", got)
	}
	must(s.tagConversation(ctx, "qa-plain-1", []string{categoryFinance}, infoTaggedByUser, ""))
	if got := cats("qa-plain-1"); !slices.Equal(got, []string{categoryFinance}) {
		t.Errorf("the user added it back: %v", got)
	}
	st.readErr = errors.New("qa: store down")
	if got, ok := s.conversationCategories(ctx, "qa-finance-1"); ok || !slices.Equal(got, []string{categoryFinance}) {
		t.Errorf("unreadable store = %v (%v), want the floor and not known", got, ok)
	}
}

// The text tagged of a turn: what the user said, then the reply, at most infoTagTurnText runes.
func TestInfoTagTurn(t *testing.T) {
	if got := infoTagTurn("  ask ", " reply  "); got != "ask\n\nreply" {
		t.Errorf("turn = %q", got)
	}
	if got := infoTagTurn("", ""); got != "" {
		t.Errorf("empty turn = %q", got)
	}
	long := infoTagTurn("q", string(make([]rune, 2000)))
	if n := len([]rune(long)); n != infoTagTurnText {
		t.Errorf("long turn has %d runes", n)
	}
}

// A completed turn may be tagged by a slow Responses stream after the old 30-second deadline.
func TestInfoTagSettledTurnWaitsForSlowResponse(t *testing.T) {
	testInfoTagSettledResponse(t, 45*time.Second, true)
}

func TestInfoTagSettledTurnHonorsParentDeadline(t *testing.T) {
	testInfoTagSettledResponse(t, 500*time.Millisecond, false)
}

func testInfoTagSettledResponse(t *testing.T, parentBudget time.Duration, wantTag bool) {
	t.Helper()
	started := make(chan struct{}, 1)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"type\":\"response.created\"}\n\n")
		w.(http.Flusher).Flush()
		started <- struct{}{}
		ready := time.NewTimer(31 * time.Second)
		defer ready.Stop()
		select {
		case <-r.Context().Done():
			return
		case <-ready.C:
		}
		_, _ = fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"{\\\"categories\\\":[\\\"finance\\\"]}\"}\n\ndata: {\"type\":\"response.completed\"}\n\n")
	}))
	t.Cleanup(model.Close)

	f := newFakeHub()
	f.infoTagModel, f.ownModels = true, true
	f.hello.Models.TriageAI = &ai.Config{BaseURL: model.URL, APIKey: "fixture-key", API: "responses", Model: "sorting"}
	f.sessions["qa-machine"] = []proto.Session{{SessionID: "qa-main", Assistant: true, Status: proto.StatusIdle}}
	f.items = []proto.Item{{Seq: 1, Role: "user", Kind: proto.KindText, Text: "Tag this monthly budget."}}
	st := &infoCategoryMemStore{trackRegistryStore: &trackRegistryStore{memStore: &memStore{}}}
	s := newServiceOn(t, f, st)
	s.noteConversationSpaces(t.Context(), []db.ConversationSpace{{MachineID: "qa-machine", SessionID: "qa-main"}})
	ctx, cancel := context.WithTimeout(t.Context(), parentBudget)
	defer cancel()
	s.infoTagTurnEnded(ctx, "qa-main")
	s.infoTagTurnSettled(ctx, "qa-machine", "qa-main")
	select {
	case <-started:
	default:
		t.Fatal("the model stream never began")
	}
	if !wantTag && !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatal("the parent deadline did not expire")
	}
	cats, _ := s.conversationCategories(t.Context(), "qa-main")
	if slices.Contains(cats, categoryFinance) != wantTag || s.infoTagWaiting.has("qa-main") == wantTag {
		t.Fatalf("settled categories = %v, pending = %t, want saved tag = %t", cats, s.infoTagWaiting.has("qa-main"), wantTag)
	}
}
