//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

func postQueuedAnswer(t *testing.T, h http.Handler, id, answer, action string, want int) string {
	t.Helper()
	raw, _ := json.Marshal(proto.Resolution{Action: action, Answers: map[string]string{"Color?": answer}})
	req := httptest.NewRequest("POST", "/api/v1/interactions/"+id+"/resolve", strings.NewReader(string(raw)))
	req.Header.Set("Prefer", "respond-async")
	out := httptest.NewRecorder()
	h.ServeHTTP(out, req)
	if out.Code != want {
		t.Fatalf("%s %s: %d %s", action, answer, out.Code, out.Body.String())
	}
	return out.Body.String()
}

func checkQueuedAnswers(t *testing.T, node *cardNode, wantInterrupts int) {
	t.Helper()
	node.mu.Lock()
	defer node.mu.Unlock()
	interrupts := 0
	for _, req := range node.answers {
		raw, _ := json.Marshal(req["resolution"])
		var r proto.Resolution
		if json.Unmarshal(raw, &r) != nil || r.Answers["Color?"] != "Green" || req["wait_until_idle"] != true || req["allow_native_question"] != true {
			t.Fatalf("changed queued answer: %v", req)
		}
		if r.Action == "interrupt_and_deliver" {
			interrupts++
		}
	}
	if interrupts != wantInterrupts {
		t.Fatalf("interrupts=%d want %d", interrupts, wantInterrupts)
	}
}

func TestSkipNativeCodexQuestionSurvivesRelisting(t *testing.T) {
	ft, node := newCardFleet(t, true)
	s := ft.s
	ix := proto.Interaction{
		ID: "cxq_skip", SessionID: "s1", Kind: proto.IxQuestion, Agent: "codex", CanQueueAnswer: true,
		ToolName: "request_user_input_async", ToolUseID: "call_example", NativeQuestionIndices: []int{0, 1},
		Questions: []proto.Question{{Question: "Color?"}, {Question: "Size?"}}, CreatedAt: time.Now().UTC(),
	}
	list := func(service *Service, item proto.Interaction, skippable bool) {
		t.Helper()
		sync := proto.CodexInteractions{Interactions: []proto.Interaction{item}, NativeEvidence: true}
		if skippable {
			sync.SkippableQuestions = []proto.CodexQuestionID{proto.CodexQuestionID(item.ID)}
		}
		raw, err := json.Marshal(sync)
		if err != nil {
			t.Fatal(err)
		}
		service.syncCodexInteractions("mac", raw)
	}
	list(s, ix, false)
	if pending, _ := s.pendingIx(ix.ID); pending.CanCancel {
		t.Fatal("an older node's card acquired Skip without a stable occurrence")
	}
	list(s, ix, true)
	if cards := s.pendingInteractions(); len(cards) != 1 || !cards[0].CanCancel {
		t.Fatalf("stable native question did not gain Skip: %+v", cards)
	}
	previous := ix
	previous.ID, previous.NativeQuestionIndices, previous.Questions = "cxq_previous", []int{0}, ix.Questions[:1]
	list(s, previous, true)
	list(s, ix, true)
	if _, ok := s.pendingIx(previous.ID); !ok {
		t.Fatal("fixture did not retain the older shape of the same call")
	}
	cancel := proto.Resolution{Cancel: true}
	mixed := proto.Resolution{Cancel: true, Answers: map[string]string{"Color?": "Green"}}
	if err := s.resolveAnswer(t.Context(), ix.ID, mixed, false, nil, nil); !errors.Is(err, errInvalidQuestionCancel) {
		t.Fatalf("mixed cancellation = %v", err)
	}
	injected := errors.New("could not save skip")
	s.setStore(func() Store {
		return &fleetOver{fleetMem: ft.st, finishOccurrence: func(context.Context, proto.Interaction, string, *proto.Resolution) (bool, bool, error) {
			return false, false, injected
		}}
	})
	if err := s.resolveAnswer(t.Context(), ix.ID, cancel, false, nil, nil); !errors.Is(err, injected) {
		t.Fatalf("failed cancellation = %v", err)
	}
	if _, ok := s.pendingIx(ix.ID); !ok {
		t.Fatal("a failed write removed the pending question")
	}
	s.setStore(func() Store { return ft.st })
	h := s.fleetHandler(http.NotFoundHandler())
	post := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/v1/interactions/"+ix.ID+"/resolve", strings.NewReader(`{"cancel":true}`))
		req.Header.Set("X-Persona-Interaction-Created-At", ix.CreatedAt.Format(time.RFC3339Nano))
		result := httptest.NewRecorder()
		h.ServeHTTP(result, req)
		return result
	}
	if got := post(); got.Code != http.StatusOK {
		t.Fatalf("skip request: %d %s", got.Code, got.Body.String())
	}
	if got := post(); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"already":true`) {
		t.Fatalf("retry: %d %s", got.Code, got.Body.String())
	}
	node.mu.Lock()
	calls := len(node.answers)
	node.mu.Unlock()
	if calls != 0 {
		t.Fatalf("skip sent %d answers to the node", calls)
	}
	status, kept, err := ft.st.InteractionOutcome(t.Context(), ix.ID)
	if err != nil || status != "cancelled" || kept == nil || !kept.IsQuestionCancel() {
		t.Fatalf("stored skip = %s %+v %v", status, kept, err)
	}
	list(s, ix, true)
	if cards := s.pendingInteractions(); len(cards) != 0 {
		t.Fatalf("the skipped question or its older shape is still pending: %+v", cards)
	}
	restarted, _ := newCardFleet(t, false)
	restarted.s.setStore(func() Store { return ft.st })
	list(restarted.s, ix, true)
	remaining := ix
	remaining.ID, remaining.NativeQuestionIndices, remaining.Questions = "cxq_remaining", []int{1}, ix.Questions[1:]
	list(restarted.s, remaining, false)
	if cards := restarted.s.pendingInteractions(); len(cards) != 0 {
		t.Fatalf("restarted manager republished the skipped call: %+v", cards)
	}
	remaining.CreatedAt = ix.CreatedAt.Add(time.Second)
	list(restarted.s, remaining, true)
	if cards := restarted.s.pendingInteractions(); len(cards) != 1 || cards[0].ID != remaining.ID {
		t.Fatalf("a new occurrence was suppressed: %+v", cards)
	}
}

func TestTerminalCodexAnswerQueue(t *testing.T) {
	for _, finish := range []string{"confirmed", "session ended", "unconfirmed", "interrupt"} {
		t.Run(finish, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { // retry timers use the bubble's clock
				ft, node := bubbleCardFleet(t)
				s := ft.s
				ix := proto.Interaction{
					ID: "cxq_queue", SessionID: "s1", Kind: proto.IxQuestion, Agent: "codex", CanQueueAnswer: true, CanAnswerWorking: true, CanInterruptAnswer: true,
					ToolName: "request_user_input_async", Questions: []proto.Question{{Question: "Color?"}},
					CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Minute),
				}
				node.err = &rpc.Error{Code: proto.CodexAnswerBusy, Data: json.RawMessage(`{"reason":"native_unavailable"}`)}
				listCodex(s, ix)
				h := s.fleetHandler(http.NotFoundHandler())
				for _, answer := range []string{"Green", "Red", "Green"} {
					if body := postQueuedAnswer(t, h, ix.ID, answer, "", http.StatusAccepted); !strings.Contains(body, `"status":"queued"`) {
						t.Fatalf("expected queued: %s", body)
					}
				}
				attempts := func() int { node.mu.Lock(); defer node.mu.Unlock(); return len(node.answers) }
				waitForCondition(t, 4*time.Second, "the busy answer attempt", func() bool { return attempts() >= 1 })
				if current, ok := s.pendingIx(ix.ID); !ok || !current.AnswerState.IsQueued() || current.AnswerState.QueuedAt().IsZero() {
					t.Fatalf("question should remain pending: %+v", current)
				}
				listCodex(s) // the inventory withdrawal can race the answer receipt
				synctest.Wait()
				if current, ok := s.pendingIx(ix.ID); !ok || !current.AnswerState.IsQueued() || attempts() != 2 {
					t.Errorf("inventory withdrawal must recheck the queued question immediately: pending=%v attempts=%d", ok, attempts())
				}
				if finish == "interrupt" {
					node.mu.Lock()
					for range 2 {
						postQueuedAnswer(t, h, ix.ID, "Red", "interrupt_and_deliver", http.StatusAccepted)
					}
					node.err = nil
					node.mu.Unlock()
				}
				node.mu.Lock()
				switch finish {
				case "confirmed":
					node.err = nil
				case "session ended":
					node.err = &rpc.Error{Code: proto.CodexAnswerGone}
				case "unconfirmed":
					node.err = &rpc.Error{Code: proto.AnswerUnconfirmed}
				}
				node.mu.Unlock()
				waitForCondition(t, 4*time.Second, "the queued answer delivery result", func() bool {
					current, ok := s.pendingIx(ix.ID)
					if finish == "unconfirmed" {
						return ok && current.AnswerState.IsUnconfirmed()
					}
					return !ok
				})
				if finish == "confirmed" {
					listCodex(s, ix)
					if _, ok := s.pendingIx(ix.ID); ok {
						t.Fatal("an in-flight inventory brought back a confirmed question")
					}
				}
				if finish == "unconfirmed" {
					if body := postQueuedAnswer(t, h, ix.ID, "Green", "", http.StatusConflict); !strings.Contains(body, "unconfirmed") {
						t.Fatal(body)
					}
				}
				if attempts() != 3 {
					t.Fatalf("expected a busy probe, recheck and delivery attempt, got %d", attempts())
				}
				want := 0
				if finish == "interrupt" {
					want = 1
				}
				checkQueuedAnswers(t, node, want)
			})
		})
	}
}

func TestCodexRequeuedAnswerRestoresInterruptRecovery(t *testing.T) {
	for _, parked := range []string{screen.InputDraft, screen.DialogOpen} {
		t.Run(parked, func(t *testing.T) {
			ft, node := newCardFleet(t, false)
			s := ft.s
			ix := proto.Interaction{ID: "cxq_retry", SessionID: "s1", Kind: proto.IxQuestion, Agent: "codex", CanQueueAnswer: true, CanAnswerWorking: true, CanInterruptAnswer: true,
				ToolName: "request_user_input_async", Questions: []proto.Question{{Question: "Color?"}}, CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Minute)}
			node.err = &rpc.Error{Code: proto.CodexAnswerBusy}
			listCodex(s, ix)
			h := s.fleetHandler(http.NotFoundHandler())
			post := func(action string) { postQueuedAnswer(t, h, ix.ID, "Green", action, http.StatusAccepted) }
			attempts := func() int { node.mu.Lock(); defer node.mu.Unlock(); return len(node.answers) }
			post("")
			waitForCondition(t, 4*time.Second, "first busy probe", func() bool { return attempts() >= 1 })
			node.mu.Lock()
			node.err = &rpc.Error{Code: parked}
			post("interrupt_and_deliver")
			node.mu.Unlock()
			waitForCondition(t, 4*time.Second, "parked interrupt", func() bool { current, ok := s.pendingIx(ix.ID); return ok && current.AnswerState.Code() == parked })
			node.mu.Lock()
			node.err = &rpc.Error{Code: proto.CodexAnswerBusy}
			node.mu.Unlock()
			before := attempts()
			post("")
			waitForCondition(t, 4*time.Second, "replacement busy probe", func() bool { return attempts() > before })
			current, ok := s.pendingIx(ix.ID)
			if !ok || !current.CanInterruptAnswer {
				t.Fatalf("replacement lost interrupt recovery: %+v", current)
			}
			node.mu.Lock()
			node.err = nil
			post("interrupt_and_deliver")
			post("interrupt_and_deliver")
			node.mu.Unlock()
			waitForCondition(t, 4*time.Second, "replacement delivered", func() bool { _, ok := s.pendingIx(ix.ID); return !ok })
			checkQueuedAnswers(t, node, 2)
		})
	}
}

func TestAttributedAnswerDelivery(t *testing.T) {
	dialog := &rpc.Error{Code: screen.DialogOpen, Data: json.RawMessage(`{"delivered":"none"}`)}
	for _, tc := range []struct {
		name  string
		first error
		want  int
	}{
		{"retry", dialog, 2}, {"timeout", context.DeadlineExceeded, 1}, {"unknown", &rpc.Error{Code: screen.DialogOpen, Data: json.RawMessage(`{"delivered":"unknown"}`)}, 1},
		{"other", &rpc.Error{Code: screen.InputDraft, Data: dialog.Data}, 1}, {"owner", nil, 0}, {"owner approval", nil, 0},
		{"queued", dialog, 2}, {"failed", nil, 0}, {"terminal", nil, 0}, {"native", nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ft, node := bubbleCardFleet(t)
				ft.f.setSessions("mac", proto.Session{MachineID: "mac", SessionID: "s1", Agent: "codex", Status: proto.StatusWorking})
				queued := tc.name == "queued" || tc.name == "failed"
				ix := proto.Interaction{ID: "cxq_receipt", MachineID: "mac", SessionID: "s1", Kind: proto.IxQuestion, Agent: "codex", CanQueueAnswer: queued, Questions: []proto.Question{{Question: "Color?"}}, ExpiresAt: time.Now().Add(time.Minute)}
				native := tc.name == "native" || tc.name == "terminal"
				if native {
					ix.ToolName, ix.ToolUseID, ix.NativeQuestionIndices = "request_user_input_async", "call", []int{0}
				}
				r := proto.Resolution{Answers: map[string]string{"Color?": "Green"}}
				if tc.name == "owner approval" {
					ix.Kind, ix.Questions = proto.IxPermission, nil
					r = proto.Resolution{Allow: new(true)}
				}
				p := &pending{ix: ix, codex: queued || native, resolved: make(chan struct{})}
				putPending(ft.s, p)
				ft.watchAttribution(ix.ID, tc.first, tc.want)
				if strings.HasPrefix(tc.name, "owner") {
					if err := ft.s.resolveApprovedAt(t.Context(), ix.ID, r, nil, nil); err != nil {
						t.Fatal(err)
					}
				} else {
					r.AnsweredBy, r.ReceiptMessage = proto.AnsweredByAssistant, "Delegated answer."
					switch tc.name {
					case "native", "terminal":
						by := db.EndedByAssistant
						if tc.name == "terminal" {
							by = db.EndedByTerminal
						}
						ft.s.settleNativeQuestion(nativeQuestionOutcome{p, codexq.Settled("resolved", by, &r)})
						ft.s.finishCodexAnswer(p, r, db.EndedByAssistant, "")
					default:
						if tc.name == "failed" {
							node.err = &rpc.Error{Code: proto.CodexAnswerGone}
						}
						sent, err := ft.s.resolveAttributed(t.Context(), ix, r, false, true)
						if queued && !errors.Is(err, errCodexAnswerQueued) || !queued && (err != nil || sent != (tc.want == 2)) {
							t.Fatalf("sent=%t err=%v", sent, err)
						}
					}
				}
				if queued {
					time.Sleep(time.Second) // sleep-ok: advance the bubble clock through the retry.
				}
				synctest.Wait()
			})
		})
	}
}
