package integration_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// An item that moves while a suggestion is judged, its target is checked or its card is made is looked at again. The
// suggestion goes on only while everything it was judged by is as it was: an instruction the user gave meanwhile was not.
func TestSuggestionOfAnItemThatMovedIsNotTakenOnOldGrounds(t *testing.T) {
	policy := func(revision string) *w.InboxReplyPolicyConfig {
		return &w.InboxReplyPolicyConfig{Enabled: true, Revision: revision, Sources: []string{"chatconn"}, UnknownMode: "owner_only",
			Routes: map[string]string{
				"personal_transaction": "owner_only", "security_compliance": "owner_only", "approval_permission": "owner_only",
				"decision_delegation": "owner_only", "technical_qa": "bot", "research": "bot", "alert_triage": "bot", "ppe_deploy": "bot",
				"mr_precheck": "bot", "no_reply": "no_reply", "ordinary_coordination": "owner_draft", "logistical_followup": "owner_draft",
				"acknowledgement": "owner_draft", "other_owner_reply": "owner_draft", "unknown": "owner_only",
			}}
	}
	// The text is judged as a step of its own only under a policy of the newer kind.
	compiled := &w.InboxReplyPolicyConfig{Enabled: true, Revision: "test-v1", Sources: []string{"chatconn"},
		Categories: map[string]string{"ordinary_coordination": "owner_draft", "unknown": "owner_only"}}
	folder := func(t *testing.T, f *movedFixture) { f.user(t, http.MethodPut, "/folder", `{"folder":"work"}`) }
	instruct := func(t *testing.T, f *movedFixture) {
		f.user(t, http.MethodPost, "/suggestion", `{"version":1,"action":"instruct","text":"Say no instead"}`)
	}
	const judging, aiming, making = "(*suggesting).judged", "(*suggesting).target", "(*suggesting).card"
	reply := map[string]any{"kind": "reply"}
	agent := map[string]any{"kind": "agent", "readonly": true}
	for name, tc := range map[string]struct {
		during string // the function of the hand-in that waits while the item moves
		in     map[string]any
		move   func(*testing.T, *movedFixture)
		kept   bool
	}{
		"an instruction while the text is judged":    {judging, reply, instruct, false},
		"an instruction while the target is checked": {aiming, agent, instruct, false},
		"an instruction while the card is made":      {making, reply, instruct, false},
		"its folder while the text is judged":        {judging, reply, folder, true},
		"its folder while the target is checked":     {aiming, agent, folder, true},
		"another reply policy": {making, reply, func(t *testing.T, f *movedFixture) {
			f.hub.mu.Lock()
			f.hub.cfg.ReplyPolicy = policy("test-v2")
			f.hub.mu.Unlock()
			folder(t, f)
		}, false},
		"only its folder": {making, reply, folder, true},
	} {
		t.Run(name, func(t *testing.T) {
			under := policy("test-v1")
			if tc.during == judging {
				under = compiled
			}
			it := sampleAgentInboxItem(time.Now().UTC().Truncate(time.Minute))
			svc, _, st, hub := newDraftAgentServiceHarness(t, "Alex", "en", w.InboxConfig{ReplyPolicy: under}, `{"category":"ordinary_coordination"}`, it)
			f := &movedFixture{svc: svc, hub: hub, item: it.ID}
			rec := callDraftAgentHTTP(svc, "full", it.ID, `{"instruction":"Answer","launcher":"claude"}`)
			var started struct {
				Session assistant.SessionRef `json:"session"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil || rec.Code != http.StatusOK {
				t.Fatalf("draft-agent: %d %s", rec.Code, rec.Body)
			}
			suggest := func(in map[string]any, text string) string {
				in = maps.Clone(in)
				in["item"], in["text"] = it.ID, text
				args, _ := json.Marshal(in)
				out := svc.Tool(t.Context(), assistant.ToolCall{MachineID: started.Session.MachineID, SessionID: started.Session.SessionID, Name: "inbox_suggest", Arguments: args})
				if !out.IsError {
					return ""
				}
				return out.Content[0].Text
			}
			if refused := suggest(reply, "Friday works."); refused != "" {
				t.Fatalf("the first suggestion is refused: %s", refused)
			}
			var moved atomic.Bool
			hub.mu.Lock()
			hub.onHello = func() { // each of them reads the hub's settings after a look at the item
				if strings.Contains(string(debug.Stack()), tc.during) && !moved.Swap(true) {
					tc.move(t, f)
				}
			}
			hub.mu.Unlock()
			refused := suggest(tc.in, "Friday morning works.")
			raw, _, err := st.InboxItem(t.Context(), it.ID)
			if err != nil || !moved.Load() {
				t.Fatalf("moved %v: %v", moved.Load(), err)
			}
			if kept := strings.Contains(string(raw), "Friday morning works."); kept != tc.kept || (refused == "") != tc.kept ||
				!tc.kept && !strings.Contains(refused, "superseded") {
				t.Fatalf("kept %v, want %v; refused with %q", kept, tc.kept, refused)
			}
		})
	}
}

type movedFixture struct {
	svc  *assistant.Service
	hub  *draftAgentTestHub
	item string
}

func (f *movedFixture) user(t *testing.T, method, path, body string) {
	req := httptest.NewRequest(method, "/api/v1/inbox/"+f.item+path, strings.NewReader(body))
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	f.svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("%s %s = %d: %s", method, path, rec.Code, rec.Body)
	}
}
