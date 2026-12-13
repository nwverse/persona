package lark

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

const replyExample = `persona-card-v1 {"audience":"dm","card":{"schema":"2.0","body":{"elements":[{"tag":"button","behaviors":[{"type":"callback","value":{"action":"refresh"}}]}]}}}`

func TestRenderedReplyBoundary(t *testing.T) {
	run := &channel.Run{ReplyTo: "parent", SessionID: "session"}
	for _, text := range []string{
		"plain", "example: " + replyExample, `{"schema":"2.0"}`,
		replyExample + "\nThis is an example.",
		"persona-card-v1 example\r\n```json\r\n{}\r\n```",
		"persona-card-v1 example\rMore text",
		strings.Replace(replyExample, "{", "{\n", 1),
	} {
		if _, marked := parseRenderedReply(text, run); marked {
			t.Fatalf("ordinary answer intercepted: %q", text)
		}
	}
	if reply, marked := parseRenderedReply("\n "+replyExample+" \r\n", run); !marked || reply == nil {
		t.Fatal("surrounding whitespace prevented a single-line card")
	}
	for _, text := range []string{
		replyExample + " trailing", strings.Replace(replyExample, "dm", "topic", 1),
		strings.Replace(replyExample, "2.0", "1.0", 1),
		strings.Replace(replyExample, `"action":"refresh"`, `"a":"ix"`, 1),
		strings.Replace(replyExample, `"button"`, `"input","name":"a"`, 1),
	} {
		if reply, marked := parseRenderedReply(text, run); !marked || reply != nil {
			t.Fatalf("unsafe card accepted: %s", text)
		}
	}
	run.Ext = map[string]string{readChatKey: "group"}
	if reply, _ := parseRenderedReply(replyExample, run); reply != nil {
		t.Fatal("read gate bypassed")
	}
}

func TestRenderedReplyRoundTrip(t *testing.T) {
	for _, scope := range []string{"dm", "topic"} {
		t.Run(scope, func(t *testing.T) {
			service, posts, _ := cotHub(t, false)
			service.hub.(*fakeHub).answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
				return FeishuStatus{Ready: true, Owner: "owner", Chats: []string{"private", testChat},
					Features: FeishuFeatures{Main: true}}, nil
			})
			run, _ := cotRun(service)
			run.Ext = map[string]string{"card": "progress"}
			chat := "private"
			if scope == "topic" {
				chat = testChat
				run.Ext["chat"], run.Ext["thread"] = chat, testThread
			}
			answer := strings.Replace(replyExample, "dm", scope, 1)
			checkRenderedReply(t, service, run, posts, answer, chat)
		})
	}
}

func TestRenderedReplyNeedsReceipt(t *testing.T) {
	service, posts, _ := cotHub(t, false)
	run, _ := cotRun(service)
	run.Ext = map[string]string{"card": "progress"}
	for _, failure := range []error{nil, errors.New("reply refused")} {
		service.hub.(*fakeHub).answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) {
			return map[string]string{}, failure
		})
		delivery := assistantwire.FeishuAnswerDelivery{AllRefused: true}
		err := service.sink().answer(context.Background(), run, replyExample, "", time.Second, true, false, channel.EndDone, false, &delivery)
		if err == nil || delivery.Complete || len(*posts) != 1 || (*posts)[0]["message_id"] != "progress" {
			t.Fatalf("expected a closed progress card without a receipt: %v %v %v", err, delivery, *posts)
		}
		*posts = nil
	}
}

type replyStartHost struct {
	Host
	calls atomic.Int32
	first func() error
}

func (host *replyStartHost) StartRun(context.Context, assistantwire.ChatResolved, assistantwire.ChatTarget, string, string, []proto.Image, string, string, map[string]string) error {
	if host.calls.Add(1) == 1 {
		return host.first()
	}
	return nil
}

func boundReply(t *testing.T, first func() error) (*replyStartHost, func() bool) {
	t.Helper()
	service, _, _ := cotHub(t, false)
	run, _ := cotRun(service)
	handler := service.sink().s
	host := &replyStartHost{Host: handler.h, first: first}
	handler.h = host
	status := FeishuStatus{Chats: []string{"private"}, Features: FeishuFeatures{Main: true}}
	var press botcard.CardAction
	press.Context.ChatID, press.Context.MessageID = "private", "om_card"
	value := map[string]any{"action": "refresh"}
	handler.bindRenderedReply(t.Context(), run, press.Context.MessageID, []string{replyActionKey(value)})
	return host, func() bool {
		return handler.resumeRenderedReply(t.Context(), status, &press, value)
	}
}

func TestRenderedReplyConcurrentPress(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	host, resume := boundReply(t, func() error {
		close(entered)
		<-release
		return nil
	})
	result := make(chan bool, 1)
	go func() { result <- resume() }()
	select {
	case <-entered:
	case <-result:
		t.Fatal("first press did not reach StartRun")
	}
	duplicate := resume()
	close(release)
	if !<-result || duplicate || host.calls.Load() != 1 {
		t.Fatalf("duplicate accepted = %v, StartRun calls = %d", duplicate, host.calls.Load())
	}
}

func TestRenderedReplyRetryAfterStartFailure(t *testing.T) {
	host, resume := boundReply(t, func() error { return errors.New("start failed") })
	if resume() || !resume() || resume() || host.calls.Load() != 2 {
		t.Fatalf("expected failure, success, then rejection, StartRun calls = %d", host.calls.Load())
	}
}

func checkRenderedReply(t *testing.T, service *Service, run *channel.Run, posts *[]map[string]any, answer, chat string) {
	t.Helper()
	ctx := context.Background()
	delivery := assistantwire.FeishuAnswerDelivery{AllRefused: true}
	err := service.sink().answer(ctx, run, answer, "", time.Second, true, false, channel.EndDone, false, &delivery)
	if err != nil || !delivery.Complete || delivery.AllRefused || len(*posts) != 2 {
		t.Fatalf("delivery %v %v posts %v", delivery, err, *posts)
	}
	post := (*posts)[0]
	if post["reply_to"] != run.ReplyTo || post["no_detour"] != true || post["uuid"] == "" ||
		(*posts)[1]["message_id"] != "progress" || !strings.Contains(post["card"].(string), `"a":"card_reply"`) {
		t.Fatalf("bad reply: %v", *posts)
	}
	if chat == testChat && (post["chat_id"] != chat || post["in_thread"] != true) || chat == "private" && post["chat_id"] != nil {
		t.Fatalf("bad destination: %v", post)
	}
	press := func(owner, target, message, action string) string {
		var event botcard.CardAction
		event.Context.ChatID, event.Context.MessageID, event.Operator.OpenID = target, message, owner
		event.Token = "excluded"
		event.Action.Value = map[string]any{"a": "card_reply", "data": map[string]any{"action": action}}
		event.Action.FormValue = map[string]any{"note": "edited"}
		raw, _ := json.Marshal(event)
		response, err := service.sink().s.FeishuAction(ctx, FeishuAction{Event: raw})
		if err != nil || response == nil || response.Toast == nil {
			t.Fatalf("missing toast: %v", err)
		}
		return response.Toast.Type
	}
	other := testChat
	if chat == testChat {
		other = "private"
	}
	if press("stranger", chat, "om_card", "refresh") != "error" || press("owner", other, "om_card", "refresh") != "error" ||
		press("owner", chat, "unknown", "refresh") != "error" || press("owner", chat, "om_card", "changed") != "error" ||
		press("owner", chat, "om_card", "refresh") != "success" || press("owner", chat, "om_card", "refresh") != "error" {
		t.Fatal("unexpected button result")
	}
	started := service.ch().started
	if len(started) != 1 || started[0].t.SessionID != run.SessionID || started[0].messageID != "om_card" ||
		started[0].ext["thread"] != run.Ext["thread"] || started[0].ext["chat"] != run.Ext["chat"] ||
		!strings.Contains(started[0].text, "edited") || strings.Contains(started[0].text, "excluded") {
		t.Fatalf("unexpected follow-up: %+v", started)
	}
}
