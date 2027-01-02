package meetingcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

type stubAPIErr struct {
	code int
	msg  string
}

func (e *stubAPIErr) Error() string { return fmt.Sprintf("code %d: %s", e.code, e.msg) }

func stubErrInfo(err error) (int, string, bool, bool) {
	var ae *stubAPIErr
	if errors.As(err, &ae) {
		return ae.code, ae.msg, true, false
	}
	return 0, "", false, false
}

func writeOut(v any, out any) error {
	if out == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func TestBotJoinRetries121005AndByNumberAsksOnce(t *testing.T) {
	var waits []time.Duration
	attempts := 0
	var lastBody map[string]any
	c := NewClient(func(_ context.Context, _, method, path string, in, out any) error {
		if method != http.MethodPost || path != "/open-apis/vc/v1/bots/join" {
			t.Fatalf("unexpected %s %s", method, path)
		}
		attempts++
		lastBody, _ = in.(map[string]any)
		if attempts < 4 {
			return &stubAPIErr{code: CodeMeetingNotExist, msg: "meeting not exist"}
		}
		return writeOut(map[string]any{"meeting": map[string]any{"id": "7000444"}}, out)
	}, nil, stubErrInfo).WithSleep(func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		return nil
	})

	id, err := c.BotJoin(t.Context(), "123456789", "call_1")
	if err != nil || id != "7000444" || attempts != 4 || len(waits) != 3 || waits[0] != JoinRetryWait {
		t.Fatalf("BotJoin = %q, %v (attempts=%d waits=%v)", id, err, attempts, waits)
	}
	if lastBody["call_id"] != "call_1" {
		t.Fatalf("body = %v", lastBody)
	}

	// Non-121005 fails fast; BotJoinByNumber never retries 121005.
	attempts, waits = 0, nil
	c2 := NewClient(func(_ context.Context, _, _, _ string, in, _ any) error {
		attempts++
		lastBody, _ = in.(map[string]any)
		return &stubAPIErr{code: CodeMeetingNotExist, msg: "not found"}
	}, nil, stubErrInfo).WithSleep(func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		return nil
	})
	if _, err := c2.BotJoinByNumber(t.Context(), "123456789", "2468"); err == nil || attempts != 1 || len(waits) != 0 {
		t.Fatalf("BotJoinByNumber err=%v attempts=%d waits=%v", err, attempts, waits)
	}
	if lastBody["password"] != "2468" {
		t.Fatalf("password missing: %v", lastBody)
	}
}

func TestBotLeaveMessageEventsMeetingGetAndRealtimeEndpoint(t *testing.T) {
	c := NewClient(func(_ context.Context, op, method, path string, in, out any) error {
		switch {
		case path == "/open-apis/vc/v1/bots/leave":
			m := in.(map[string]string)["meeting_id"]
			if m == "benign" {
				return &stubAPIErr{code: CodeBotNotInMeeting, msg: "not in meeting"}
			}
			return &stubAPIErr{code: CodeAppScopeMissing, msg: "missing scope"}
		case path == "/open-apis/vc/v1/bots/message":
			return nil
		case strings.HasPrefix(path, "/open-apis/vc/v1/bots/events"):
			if strings.Contains(path, "meeting_id=ended") {
				return &stubAPIErr{code: CodeMeetingEnded, msg: "meeting has ended"}
			}
			return writeOut(map[string]any{
				"page_token": "p2", "has_more": true,
				"events": []any{
					map[string]any{"event_type": "transcript_received", "payload": map[string]any{
						"transcript_received_items": []any{map[string]any{
							"speaker": map[string]any{"id": "ou_a", "user_name": "Alice"}, "text": "Hello", "start_time_ms": "1000", "end_time_ms": 2000, "sentence_id": "s1",
						}},
					}},
					map[string]any{"event_type": "chat_received", "payload": map[string]any{
						"chat_received_items": []any{
							map[string]any{"message_type": 3, "content": "thumbs_up"},
							map[string]any{"item_id": "om_1", "message_type": "post", "content": `{"title":"T","content":[[{"tag":"a","text":"Doc","href":"https://example.com/a"}]]}`, "sender": map[string]any{"open_id": "ou_b", "user_name": "Bob"}},
						},
					}},
					map[string]any{"payload": map[string]any{"activity_event_type": "magic_share_started", "magic_share_started_items": []any{
						map[string]any{"share_id": "sh1", "share_doc": map[string]any{"url": "https://tenant.feishu.cn/docx/d1", "title": "Spec", "obj_type": "docx", "file_token": "d1"}},
					}}},
					map[string]any{"event_id": "ev_1", "event_type": "participant_joined", "payload": map[string]any{
						"participant_joined_items": []any{map[string]any{"participant": map[string]any{"id": "ou_b", "user_name": "Bob"}}},
					}},
				},
			}, out)
		case strings.HasPrefix(path, "/open-apis/vc/v1/meetings/"):
			return writeOut(map[string]any{
				"meeting":           map[string]any{"id": "7000555", "meeting_no": "111222333", "topic": "Sync", "status": 3},
				"participant_count": "1",
				"participants":      []any{map[string]any{"id": map[string]any{"open_id": "ou_a"}, "user_name": "Alice", "status": 4, "first_join_time": "10", "final_leave_time": "20"}},
			}, out)
		case strings.HasPrefix(path, "/open-apis/vc/v1/realtime/endpoint"):
			if strings.Contains(path, "missing") {
				return writeOut(map[string]any{"extra": "secret", "status": "pending", "wss://bad": "x"}, out)
			}
			return writeOut(map[string]any{"websocket_url": "wss://rt.example.com/ws?token=secret123"}, out)
		default:
			return fmt.Errorf("unexpected %s %s %s", op, method, path)
		}
	}, func(_ context.Context, userToken, _, _, _ string, _, out any) error {
		if userToken != "u-tok" {
			return &stubAPIErr{code: 99991663, msg: "bad user token"}
		}
		return writeOut(map[string]any{"ws_url": "wss://rt.example.com/user?t=u"}, out)
	}, stubErrInfo)

	if err := c.BotLeave(t.Context(), "benign"); err != nil {
		t.Fatalf("benign leave = %v", err)
	}
	if err := c.BotLeave(t.Context(), "denied"); err == nil {
		t.Fatal("expected denied leave error")
	}
	if err := c.BotMessage(t.Context(), "m1", "hi", "u1"); err != nil {
		t.Fatalf("BotMessage = %v", err)
	}
	page, err := c.BotEvents(t.Context(), "m1", "", 50)
	if err != nil || page.PageToken() != "p2" || !page.HasMore() || len(page.Transcripts()) != 1 ||
		len(page.Chats()) != 1 || len(page.Shares()) != 1 || len(page.Participants()) != 1 {
		t.Fatalf("BotEvents = %+v, %v", page, err)
	}
	if endPage, err := c.BotEvents(t.Context(), "ended", "", 0); !errors.Is(err, ErrMeetingEnded) || !endPage.Ended() {
		t.Fatalf("ended BotEvents = %+v, %v", endPage, err)
	}
	info, err := c.MeetingGet(t.Context(), "7000555")
	if err != nil || info.Status() != 3 || info.ParticipantCount() != 1 || len(info.Participants()) != 1 || info.Participants()[0].OpenID() != "ou_a" {
		t.Fatalf("MeetingGet = %+v, %v", info, err)
	}
	ep, err := c.RealtimeEndpoint(t.Context(), "7000555")
	if err != nil || ep.WebSocketURL() != "wss://rt.example.com/ws?token=secret123" || strings.Contains(ep.String()+ep.GoString(), "secret123") {
		t.Fatalf("RealtimeEndpoint = %v, %v", ep, err)
	}
	if _, err := c.RealtimeEndpoint(t.Context(), "missing"); err == nil {
		t.Fatal("expected MissingRealtimeEndpointError")
	} else {
		var mErr *MissingRealtimeEndpointError
		if !errors.As(err, &mErr) || !slices.Equal(mErr.ResponseKeys(), []string{"extra", "status"}) {
			t.Fatalf("missing err = %v", err)
		}
	}
	uep, err := c.RealtimeEndpointAsUser(t.Context(), "7000555", "u-tok")
	if err != nil || uep.WebSocketURL() != "wss://rt.example.com/user?t=u" {
		t.Fatalf("RealtimeEndpointAsUser = %v, %v", uep, err)
	}
	if !IsEndedStatus("3") || !IsEndedStatus("meeting_ended") || IsEndedStatus("not_ended") || IsEndedStatus("ongoing") {
		t.Fatal("IsEndedStatus mismatch")
	}
}
