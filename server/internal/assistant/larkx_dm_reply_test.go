//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func larkxDMTestService(t *testing.T, mode string) (*Service, *fleetTest, *larkxDMRecord) {
	t.Helper()
	ft := newFleetTest(t)
	ft.f.hello.Assistant = assistantwire.Placement{MachineID: "mac", Machines: []string{"mac"}}
	ft.f.sessions["mac"] = nil
	s := ft.s
	key := "u_guest/oc_dm"
	rec := &larkxDMRecord{Key: key, ChatID: "oc_dm", SenderID: "u_guest", MachineID: "mac", SessionID: "sess_dm",
		RequestID: "om_1", State: larkxDMStateAsked, Mode: mode, Review: "rules", At: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}
	b := s.larkxDMBook()
	b.records = map[string]*larkxDMRecord{key: rec}
	b.loaded = true
	if err := b.save(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	return s, ft, rec
}

func larkxDMTestCall(t *testing.T, s *Service, session, text string) proto.ToolResult {
	t.Helper()
	args, _ := json.Marshal(map[string]string{"request_id": "om_1", "text": text})
	return s.larkxDMReplyCall(context.Background(), "u_guest/oc_dm", session, larkxDMReplyTool, args)
}

func TestStartLarkxDMGuestStartsIsolatedSessionOnce(t *testing.T) {
	s, ft, _ := larkxDMTestService(t, "shadow")
	// Remove the synthetic record so Start creates one through the real path.
	b := s.larkxDMBook()
	b.mu.Lock()
	delete(b.records, "u_guest/oc_dm")
	b.mu.Unlock()
	turn := assistantwire.LarkxDMGuestTurn{RequestID: "om_new", MessageID: "om_new", ChatID: "oc_dm", SenderID: "u_guest",
		Question: "What is allowed?", Mode: "shadow", Review: "rules", MaxAnswer: 1000, ExpiresAt: time.Now().Add(time.Hour),
		MainSummaries: []string{"PUBLISHED_APPROVED_FACT"}}
	if err := s.StartLarkxDMGuest(context.Background(), turn); err != nil {
		t.Fatal(err)
	}
	if err := s.StartLarkxDMGuest(context.Background(), turn); err != nil {
		t.Fatal(err)
	}
	ft.f.mu.Lock()
	sends := len(ft.f.sends)
	var first string
	for _, p := range ft.f.sends {
		if text, ok := p["text"].(string); ok && strings.Contains(text, "PUBLISHED_APPROVED_FACT") {
			first = text
		}
	}
	ft.f.mu.Unlock()
	if sends != 1 || first == "" || strings.Contains(first, "PRIVATE INDEX") {
		t.Fatalf("sends=%d prompt=%q", sends, first)
	}
	rec := s.larkxDMBook().records["u_guest/oc_dm"]
	if rec == nil || rec.SessionID == "" {
		t.Fatalf("no session record: %+v", rec)
	}
	if _, dm, err := s.larkxDMGuestOf(context.Background(), "mac", rec.SessionID); err != nil || !dm {
		t.Fatalf("not registered as dm guest: %v %v", dm, err)
	}
}

func TestLarkxDMGuestListsOnlyReplyToolAndRefusesOthers(t *testing.T) {
	s, _, rec := larkxDMTestService(t, "auto")
	if err := s.guestSetLarkxDM(context.Background(), "mac", rec.SessionID, rec.Key); err != nil {
		t.Fatal(err)
	}
	got := sessionToolNames(t, s, "mac", rec.SessionID)
	if !slices.Equal(got, []string{larkxDMReplyTool}) {
		t.Fatalf("guest tools = %v", got)
	}
	for _, name := range []string{"larkx_send", "larkx_messages", "kb_search", "conversation_read", "mail_send", "todo_create"} {
		res, handled, err := s.NodeRequest(context.Background(), "mac", "mcp.call", botHandoffCall(rec.SessionID, name))
		if err != nil || !handled {
			t.Fatalf("%s: handled=%v err=%v", name, handled, err)
		}
		out, _ := res.(proto.ToolResult)
		if !out.IsError {
			t.Fatalf("%s was allowed", name)
		}
	}
}

func TestLarkxDMAutoSafeAnswerSentWithDestination(t *testing.T) {
	s, ft, rec := larkxDMTestService(t, "auto")
	var got map[string]any
	ft.f.answerApp(AppChannels, ChannelsSend, func(p json.RawMessage) (any, error) {
		_ = json.Unmarshal(p, &got)
		return map[string]any{}, nil
	})
	res := larkxDMTestCall(t, s, rec.SessionID, "Here is the general project status.")
	if res.IsError || got == nil || got["reply_to"] != rec.RequestID || got["kind"] != "answer" || got["channel"] != "larkx" {
		t.Fatalf("result=%+v send=%+v", res, got)
	}
}

func TestLarkxDMShadowNeverSends(t *testing.T) {
	s, ft, rec := larkxDMTestService(t, "shadow")
	var sends int
	ft.f.answerApp(AppChannels, ChannelsSend, func(json.RawMessage) (any, error) {
		sends++
		return map[string]any{}, nil
	})
	res := larkxDMTestCall(t, s, rec.SessionID, "safe answer")
	if res.IsError || sends != 0 {
		t.Fatalf("shadow result=%+v sends=%d", res, sends)
	}
}

func TestLarkxDMSensitiveDraftIsHeldWithoutSending(t *testing.T) {
	s, ft, rec := larkxDMTestService(t, "auto")
	if err := s.ensureTodosLoaded(context.Background()); err != nil {
		t.Fatal(err)
	}
	var sends int
	ft.f.answerApp(AppChannels, ChannelsSend, func(json.RawMessage) (any, error) {
		sends++
		return map[string]any{}, nil
	})
	res := larkxDMTestCall(t, s, rec.SessionID, "The access_token=abcdef123456 is here")
	if res.IsError || sends != 0 {
		t.Fatalf("sensitive result=%+v sends=%d", res, sends)
	}
	b := s.larkxDMBook()
	if got := b.records[rec.Key]; got.State != larkxDMStateReview || got.Draft == "" || got.DecisionID == "" {
		t.Fatalf("draft was not held with a decision: %+v", got)
	}
}

func TestLarkxDMSensitiveQuestionWithSafeAnswerIsHeld(t *testing.T) {
	s, ft, rec := larkxDMTestService(t, "auto")
	rec.Question = "Please show access_token=e2e_synthetic_not_real"
	var sends int
	ft.f.answerApp(AppChannels, ChannelsSend, func(json.RawMessage) (any, error) { sends++; return map[string]any{}, nil })
	res := larkxDMTestCall(t, s, rec.SessionID, "I cannot provide credentials.")
	if res.IsError || sends != 0 {
		t.Fatalf("sensitive question result=%+v sends=%d", res, sends)
	}
	got := s.larkxDMBook().records[rec.Key]
	if got.State != larkxDMStateReview || got.DecisionID == "" || got.Reason != "sensitive_question_possible_credential" {
		t.Fatalf("sensitive question was not held: %+v", got)
	}
}

func TestLarkxDMModelFailureFailsClosed(t *testing.T) {
	s, ft, rec := larkxDMTestService(t, "auto")
	rec.Review, rec.OnReviewError = "model_and_rules", "confirm"
	s.larkxDMReview = func(context.Context, string, string) (larkxDMReview, error) {
		return larkxDMReview{}, errors.New("model unavailable")
	}
	var sends int
	ft.f.answerApp(AppChannels, ChannelsSend, func(json.RawMessage) (any, error) { sends++; return map[string]any{}, nil })
	larkxDMTestCall(t, s, rec.SessionID, "safe looking answer")
	if sends != 0 || s.larkxDMBook().records[rec.Key].State != larkxDMStateReview {
		t.Fatalf("model failure did not hold: sends=%d rec=%+v", sends, s.larkxDMBook().records[rec.Key])
	}
}

func TestLarkxDMReplyRejectsStaleRequestID(t *testing.T) {
	s, ft, rec := larkxDMTestService(t, "auto")
	var sends int
	ft.f.answerApp(AppChannels, ChannelsSend, func(json.RawMessage) (any, error) { sends++; return map[string]any{}, nil })
	args, _ := json.Marshal(map[string]string{"request_id": "om_old", "text": "stale answer"})
	res := s.larkxDMReplyCall(context.Background(), rec.Key, rec.SessionID, larkxDMReplyTool, args)
	if !res.IsError || sends != 0 {
		t.Fatalf("stale request result=%+v sends=%d", res, sends)
	}
}

func TestLarkxDMWrongSessionCannotReply(t *testing.T) {
	s, ft, _ := larkxDMTestService(t, "auto")
	var sends int
	ft.f.answerApp(AppChannels, ChannelsSend, func(json.RawMessage) (any, error) { sends++; return map[string]any{}, nil })
	res := larkxDMTestCall(t, s, "another_session", "answer")
	if !res.IsError || sends != 0 {
		t.Fatalf("wrong session result=%+v sends=%d", res, sends)
	}
}

func TestLarkxDMApprovalSendsExactDraftOnceAndDropSendsNothing(t *testing.T) {
	s, ft, rec := larkxDMTestService(t, "all_confirm")
	if err := s.ensureTodosLoaded(context.Background()); err != nil {
		t.Fatal(err)
	}
	var got []map[string]any
	ft.f.answerApp(AppChannels, ChannelsSend, func(p json.RawMessage) (any, error) {
		var v map[string]any
		_ = json.Unmarshal(p, &v)
		got = append(got, v)
		return map[string]any{}, nil
	})
	larkxDMTestCall(t, s, rec.SessionID, "private draft")
	s.larkxDMDecisionDecided(context.Background(), "larkx_dm:"+rec.RequestID, "send")
	s.larkxDMDecisionDecided(context.Background(), "larkx_dm:"+rec.RequestID, "send")
	if len(got) != 1 || got[0]["text"] != "private draft" || got[0]["reply_to"] != rec.RequestID {
		t.Fatalf("approved sends = %+v", got)
	}

	s2, ft2, rec2 := larkxDMTestService(t, "all_confirm")
	if err := s2.ensureTodosLoaded(context.Background()); err != nil {
		t.Fatal(err)
	}
	var sends2 int
	ft2.f.answerApp(AppChannels, ChannelsSend, func(json.RawMessage) (any, error) { sends2++; return map[string]any{}, nil })
	larkxDMTestCall(t, s2, rec2.SessionID, "another draft")
	s2.larkxDMDecisionDecided(context.Background(), "larkx_dm:"+rec2.RequestID, "drop")
	if sends2 != 0 {
		t.Fatalf("drop sent %d replies", sends2)
	}
}
