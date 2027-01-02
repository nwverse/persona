package bot

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/larkauth"
	"pgregory.net/rapid"
)

const testAppID = "cli_test_app"
const testBotOpenID = "ou_bot_1"
const testOwnerOpenID = "ou_owner_1"

type fakeHost struct {
	mu    sync.Mutex
	calls []wire.ChannelReceiveParams
	err   error
}

func (h *fakeHost) ChannelReceive(_ context.Context, contribution string, m wire.ChannelMessage) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, wire.ChannelReceiveParams{Contribution: contribution, Message: m})
	return h.err
}

func (h *fakeHost) snapshot() []wire.ChannelReceiveParams {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]wire.ChannelReceiveParams, len(h.calls))
	copy(out, h.calls)
	return out
}

func (h *fakeHost) ChannelPress(context.Context, wire.ChannelPressParams) (wire.ChannelPressResult, error) {
	return wire.ChannelPressResult{Status: wire.ChannelPressStatusOver, Text: "ok"}, nil
}

type fakeIdentity struct {
	owner     string
	ownerChat string
	groups    map[string]bool
}

func (f *fakeIdentity) read(context.Context, string) (policy, error) {
	p := policy{Owner: f.owner, Chat: f.ownerChat, Groups: map[string]bool{}, Visitors: f.groups}
	if p.Chat == "" {
		p.Chat = "oc_dm"
	}
	for id, on := range f.groups {
		if on {
			p.Groups[id] = true
		}
	}
	return p, nil
}

type denyHTTPTransport struct{}

func (denyHTTPTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusForbidden,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"code":99991672,"msg":"no permission"}`)),
	}, nil
}

func newTestService(h *fakeHost, id *fakeIdentity) *Service {
	return newService(config{
		appID:          testAppID,
		domain:         "https://open.feishu.cn",
		contribution:   "feishu",
		platform:       &fakePlatform{bot: testBotOpenID},
		host:           h,
		identity:       id.read,
		records:        newFakeRecords(),
		httpClient:     &http.Client{Transport: denyHTTPTransport{}},
		wait:           func(context.Context, time.Duration) error { return nil },
		receiveTimeout: time.Second,
		logf:           func(string, ...any) {},
	})
}

type fakePlatform struct {
	bot string
}

func (f *fakePlatform) Endpoint(context.Context) (larkauth.Endpoint, error) {
	return larkauth.Endpoint{}, nil
}
func (f *fakePlatform) TenantToken(context.Context) (string, int64, error) {
	return "t", 3600, nil
}
func (f *fakePlatform) BotInfo(context.Context) (larkauth.BotInfo, error) {
	return larkauth.BotInfo{OpenID: larkauth.OpenID(f.bot), AppName: "Test Bot"}, nil
}

func messageEnvelope(body string) []byte {
	return envelope(testAppID, body)
}

func envelope(appID, body string) []byte {
	return []byte(`{"schema":"2.0","header":{"event_id":"e1","event_type":"im.message.receive_v1","app_id":"` + appID +
		`"},"event":` + body + `}`)
}

const ownerDM = `{"sender":{"sender_id":{"open_id":"ou_owner_1"},"sender_type":"user"},"message":{
 "message_id":"om_owner_dm","chat_id":"oc_dm","chat_type":"p2p","message_type":"text",
 "content":"{\"text\":\"hello bot\"}"}}`

const guestGroupMention = `{"sender":{"sender_id":{"open_id":"ou_guest_9"},"sender_type":"user"},"message":{
 "message_id":"om_guest_1","chat_id":"oc_group_1","chat_type":"group","message_type":"text",
 "content":"{\"text\":\"@_user_1 解释一下\"}",
 "mentions":[{"key":"@_user_1","name":"Bot","id":{"open_id":"ou_bot_1"}}]}}`

const guestTopicMention = `{"sender":{"sender_id":{"open_id":"ou_guest_9"},"sender_type":"user"},"message":{
 "message_id":"om_topic_2","root_id":"om_root_7","parent_id":"om_root_7","thread_id":"ot_topic_3",
 "chat_id":"oc_group_1","chat_type":"group","message_type":"text",
 "content":"{\"text\":\"@_user_1 话题里的问题\"}",
 "mentions":[{"key":"@_user_1","name":"Bot","id":{"open_id":"ou_bot_1"}}]}}`

const groupNoMention = `{"sender":{"sender_id":{"open_id":"ou_guest_9"},"sender_type":"user"},"message":{
 "message_id":"om_nomen","chat_id":"oc_group_1","chat_type":"group","message_type":"text",
 "content":"{\"text\":\"普通聊天\"}"}}`

const wrongApp = `{"sender":{"sender_id":{"open_id":"ou_guest_9"},"sender_type":"user"},"message":{
 "message_id":"om_wrongapp","chat_id":"oc_group_1","chat_type":"group","message_type":"text",
 "content":"{\"text\":\"@_user_1 hi\"}",
 "mentions":[{"key":"@_user_1","id":{"open_id":"ou_bot_1"}}]}}`

const botSender = `{"sender":{"sender_id":{"open_id":"ou_otherbot"},"sender_type":"app"},"message":{
 "message_id":"om_botsender","chat_id":"oc_group_1","chat_type":"group","message_type":"text",
 "content":"{\"text\":\"@_user_1 hi\"}",
 "mentions":[{"key":"@_user_1","id":{"open_id":"ou_bot_1"}}]}}`

const otherDM = `{"sender":{"sender_id":{"open_id":"ou_stranger"},"sender_type":"user"},"message":{
 "message_id":"om_stranger","chat_id":"oc_dm","chat_type":"p2p","message_type":"text",
 "content":"{\"text\":\"hi\"}"}}`

const forwarded = `{"sender":{"sender_id":{"open_id":"ou_guest_9"},"sender_type":"user"},"message":{
 "message_id":"om_forward","chat_id":"oc_group_1","chat_type":"group","message_type":"merge_forward",
 "content":"{\"title\":\"聊天记录\"}"}}`

const postMention = `{"sender":{"sender_id":{"open_id":"ou_guest_9"},"sender_type":"user"},"message":{
 "message_id":"om_post","chat_id":"oc_group_1","chat_type":"group","message_type":"post",
 "content":"{\"zh_cn\":{\"title\":\"标题\",\"content\":[[{\"tag\":\"at\",\"user_id\":\"ou_bot_1\",\"user_name\":\"Bot\"},{\"tag\":\"text\",\"text\":\" 富文本问题\"}]]}}",
 "mentions":[{"key":"@_user_1","name":"Bot","id":{"open_id":"ou_bot_1"}}]}}`

func TestAcceptOwnerDM(t *testing.T) {
	h := &fakeHost{}
	s := newTestService(h, &fakeIdentity{owner: testOwnerOpenID})
	if _, err := s.handlePayload(context.Background(), messageEnvelope(ownerDM)); err != nil {
		t.Fatal(err)
	}
	if len(h.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(h.calls))
	}
	m := h.calls[0].Message
	if m.Owner == nil || !*m.Owner {
		t.Fatalf("owner must be explicit true, got %v", m.Owner)
	}
	if m.Guest != nil {
		t.Fatal("owner message must not carry guest")
	}
	if m.ChatKind != "direct" || m.ChatID != "oc_dm" || m.ID != "om_owner_dm" {
		t.Fatalf("unexpected message: %+v", m)
	}
	if h.calls[0].Contribution != "feishu" {
		t.Fatalf("contribution %q", h.calls[0].Contribution)
	}
}

func TestGuestGroupCarriesExplicitFalseAndGuest(t *testing.T) {
	h := &fakeHost{}
	s := newTestService(h, &fakeIdentity{owner: testOwnerOpenID, groups: map[string]bool{"oc_group_1": true}})
	if _, err := s.handlePayload(context.Background(), messageEnvelope(guestGroupMention)); err != nil {
		t.Fatal(err)
	}
	if len(h.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(h.calls))
	}
	m := h.calls[0].Message
	if m.Owner == nil {
		t.Fatal("owner pointer must be set")
	}
	if *m.Owner {
		t.Fatal("group colleague message must attest owner=false")
	}
	g := m.Guest
	if g == nil {
		t.Fatal("guest descriptor missing")
	}
	if g.Version != 2 || g.SenderID != "ou_guest_9" || g.ChatID != "oc_group_1" ||
		g.Trigger != "mention" || g.RequestID != "om_guest_1" {
		t.Fatalf("bad guest: %+v", g)
	}
	if m.ChatKind != "group" || m.TopicRoot != "om_guest_1" {
		t.Fatalf("group routing: kind=%q root=%q", m.ChatKind, m.TopicRoot)
	}
	if m.Text == "" || strings.Contains(m.Text, "@_user_1") {
		t.Fatalf("mention placeholder not resolved: %q", m.Text)
	}
}

func TestGuestTopicRouting(t *testing.T) {
	h := &fakeHost{}
	s := newTestService(h, &fakeIdentity{owner: testOwnerOpenID, groups: map[string]bool{"oc_group_1": true}})
	if _, err := s.handlePayload(context.Background(), messageEnvelope(guestTopicMention)); err != nil {
		t.Fatal(err)
	}
	m := h.calls[0].Message
	if m.ChatKind != "topic" || m.TopicID != "ot_topic_3" || m.TopicRoot != "om_root_7" {
		t.Fatalf("topic routing: %+v", m)
	}
}

func TestPostRichText(t *testing.T) {
	h := &fakeHost{}
	s := newTestService(h, &fakeIdentity{owner: testOwnerOpenID, groups: map[string]bool{"oc_group_1": true}})
	if _, err := s.handlePayload(context.Background(), messageEnvelope(postMention)); err != nil {
		t.Fatal(err)
	}
	m := h.calls[0].Message
	if m.Text != "标题\n@Bot 富文本问题" {
		t.Fatalf("text = %q", m.Text)
	}
}

func TestIdentityNegativesAreIgnored(t *testing.T) {
	cases := []struct {
		name string
		app  string
		body string
		id   *fakeIdentity
	}{
		{"no mention in group", testAppID, groupNoMention, &fakeIdentity{owner: testOwnerOpenID, groups: map[string]bool{"oc_group_1": true}}},
		{"wrong app", "cli_other", wrongApp, &fakeIdentity{owner: testOwnerOpenID, groups: map[string]bool{"oc_group_1": true}}},
		{"bot sender", testAppID, botSender, &fakeIdentity{owner: testOwnerOpenID, groups: map[string]bool{"oc_group_1": true}}},
		{"other person DM", testAppID, otherDM, &fakeIdentity{owner: testOwnerOpenID}},
		{"forwarded merge forward", testAppID, forwarded, &fakeIdentity{owner: testOwnerOpenID, groups: map[string]bool{"oc_group_1": true}}},
		{"group not enabled", testAppID, guestGroupMention, &fakeIdentity{owner: testOwnerOpenID, groups: map[string]bool{"other": true}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := &fakeHost{}
			s := newTestService(h, tc.id)
			if _, err := s.handlePayload(context.Background(), envelope(tc.app, tc.body)); err != nil {
				t.Fatalf("permanent ignore must ack, got err: %v", err)
			}
			if len(h.calls) != 0 {
				t.Fatalf("host called %d times for %s", len(h.calls), tc.name)
			}
		})
	}
}

func TestOwnerInEnabledGroupIsOwner(t *testing.T) {
	body := `{"sender":{"sender_id":{"open_id":"ou_owner_1"},"sender_type":"user"},"message":{
 "message_id":"om_owner_group","chat_id":"oc_group_1","chat_type":"group","message_type":"text",
 "content":"{\"text\":\"@_user_1 安排\"}",
 "mentions":[{"key":"@_user_1","name":"Bot","id":{"open_id":"ou_bot_1"}}]}}`
	h := &fakeHost{}
	s := newTestService(h, &fakeIdentity{owner: testOwnerOpenID, groups: map[string]bool{"oc_group_1": true}})
	if _, err := s.handlePayload(context.Background(), messageEnvelope(body)); err != nil {
		t.Fatal(err)
	}
	m := h.calls[0].Message
	if m.Owner == nil || !*m.Owner || m.Guest != nil {
		t.Fatalf("owner group message misclassified: owner=%v guest=%v", m.Owner, m.Guest)
	}
}

func TestHostFailureMeansNoSuccessAck(t *testing.T) {
	h := &fakeHost{err: errors.New("database down")}
	s := newTestService(h, &fakeIdentity{owner: testOwnerOpenID, groups: map[string]bool{"oc_group_1": true}})
	_, err := s.handlePayload(context.Background(), messageEnvelope(guestGroupMention))
	if err == nil {
		t.Fatal("host failure must surface as handler error so the frame is answered with failure")
	}
}

func TestHostTimeoutBounded(t *testing.T) {
	s := newService(config{
		appID:          testAppID,
		contribution:   "feishu",
		platform:       &fakePlatform{bot: testBotOpenID},
		host:           &blockingHost{},
		identity:       (&fakeIdentity{owner: testOwnerOpenID}).read,
		receiveTimeout: 20 * time.Millisecond,
		logf:           func(string, ...any) {},
	})
	start := time.Now()
	_, err := s.handlePayload(context.Background(), messageEnvelope(ownerDM))
	if err == nil {
		t.Fatal("timeout expected")
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("receive budget not bounded: %s", d)
	}
}

type blockingHost struct{}

func (b *blockingHost) ChannelReceive(ctx context.Context, _ string, _ wire.ChannelMessage) error {
	<-ctx.Done()
	return ctx.Err()
}

func (b *blockingHost) ChannelPress(context.Context, wire.ChannelPressParams) (wire.ChannelPressResult, error) {
	return wire.ChannelPressResult{}, nil
}

func TestGuestSerializationKeepsOwnerFalse(t *testing.T) {
	h := &fakeHost{}
	s := newTestService(h, &fakeIdentity{owner: testOwnerOpenID, groups: map[string]bool{"oc_group_1": true}})
	if _, err := s.handlePayload(context.Background(), messageEnvelope(guestGroupMention)); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(h.calls[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"owner":false`) {
		t.Fatalf("owner:false missing from wire JSON: %s", raw)
	}
	if !strings.Contains(string(raw), `"guest":{`) {
		t.Fatalf("guest missing: %s", raw)
	}
}

// oldPeer decodes the message with an old schema that has no guest field at all.
type oldPeer struct {
	Owner *bool `json:"owner"`
}

func pick[T any](t *rapid.T, values ...T) T {
	return values[rapid.IntRange(0, len(values)-1).Draw(t, "pick")]
}

func TestT7OldDecoderStillRejectsGuest(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		chat := pick(t, "oc_g1", "oc_g2")
		threaded := rapid.Bool().Draw(t, "threaded")
		sender := pick(t, "ou_a", "ou_b")
		id := rapid.StringMatching(`om_[a-z0-9]+`).Draw(t, "id")
		root := rapid.StringMatching(`om_root_[a-z0-9]+`).Draw(t, "root")

		topicFields := ""
		if threaded {
			topicFields = `"thread_id":"ot_x","root_id":"` + root + `",`
		}
		body := `{"sender":{"sender_id":{"open_id":"` + sender + `"},"sender_type":"user"},"message":{
 "message_id":"` + id + `",` + topicFields + `"chat_id":"` + chat + `","chat_type":"group","message_type":"text",
 "content":"{\"text\":\"@_user_1 q\"}",
 "mentions":[{"key":"@_user_1","id":{"open_id":"ou_bot_1"}}]}}`

		h := &fakeHost{}
		s := newTestService(h, &fakeIdentity{owner: testOwnerOpenID, groups: map[string]bool{chat: true}})
		if _, err := s.handlePayload(context.Background(), messageEnvelope(body)); err != nil {
			t.Fatal(err)
		}
		if len(h.calls) != 1 {
			t.Fatalf("expected one receive, got %d", len(h.calls))
		}
		raw, _ := json.Marshal(h.calls[0].Message)

		// The old decoder ignores guest but still sees explicit owner:false.
		var old oldPeer
		if err := json.Unmarshal(raw, &old); err != nil {
			t.Fatal(err)
		}
		if old.Owner == nil || *old.Owner {
			t.Fatalf("old decoder must see owner false, got %v (json %s)", old.Owner, raw)
		}
		// The old admission rule refuses anything that is not explicitly owner true.
		if old.Owner != nil && !*old.Owner {
			return // refused: the invariant holds
		}
		t.Fatal("guest message reached owner admission")
	})
}

func TestClassificationProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		chatType := pick(t, "p2p", "group")
		sender := pick(t, testOwnerOpenID, "ou_guest", "ou_bot")
		senderType := pick(t, "user", "app")
		mentioned := rapid.Bool().Draw(t, "mentioned")
		enabled := rapid.Bool().Draw(t, "enabled")
		msgType := pick(t, "text", "post", "image", "file", "merge_forward", "sticker", "audio", "media")

		mentions := ""
		if mentioned {
			mentions = `,"mentions":[{"key":"@_u1","name":"Bot","id":{"open_id":"` + testBotOpenID + `"}}]`
		}
		content := `{"text":"hi"}`
		switch msgType {
		case "post":
			content = `{"zh_cn":{"content":[[{"tag":"text","text":"hi"}]]}}`
		case "image":
			content = `{"image_key":"img_1"}`
		case "file":
			content = `{"file_key":"file_1","file_name":"a.txt"}`
		case "merge_forward":
			content = `{"content":"Merged and Forwarded Message"}`
		case "sticker", "audio", "media":
			content = `{"file_key":"f_1"}`
		}
		body := `{"sender":{"sender_id":{"open_id":"` + sender + `"},"sender_type":"` + senderType + `"},"message":{
 "message_id":"om_p","chat_id":"oc_x","chat_type":"` + chatType + `","message_type":"` + msgType +
			`","content":"` + strings.ReplaceAll(content, `"`, `\"`) + `"` + mentions + `}}`

		h := &fakeHost{}
		id := &fakeIdentity{owner: testOwnerOpenID, ownerChat: "oc_x", groups: map[string]bool{"oc_x": enabled}}
		s := newTestService(h, id)
		_, err := s.handlePayload(context.Background(), messageEnvelope(body))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.waitInbound(context.Background()); err != nil {
			t.Fatal(err)
		}

		human := senderType == "user"
		isOwner := sender == testOwnerOpenID
		want := false
		if human {
			if chatType == "p2p" {
				want = isOwner
			} else if enabled && mentioned {
				if isOwner {
					want = true
				} else {
					want = msgType == "text" || msgType == "post"
				}
			}
		}
		if (len(h.calls) == 1) != want {
			t.Fatalf("calls=%d want=%v for %s/%s/%s/mention=%v/enabled=%v/type=%s",
				len(h.calls), want, chatType, sender, senderType, mentioned, enabled, msgType)
		}
		if len(h.calls) == 1 {
			m := h.calls[0].Message
			if m.Owner == nil {
				t.Fatal("owner pointer always set")
			}
			if chatType == "group" && sender != testOwnerOpenID {
				if *m.Owner || m.Guest == nil {
					t.Fatal("group guest must be explicit false with guest descriptor")
				}
			}
		}
	})
}

func TestGuestLeadingMentionAndGroupReply(t *testing.T) {
	h := &fakeHost{}
	s := newTestService(h, &fakeIdentity{owner: testOwnerOpenID, groups: map[string]bool{"oc_group_1": true}})
	body := strings.Replace(guestGroupMention, `"message_id":`, `"root_id":"root","message_id":`, 1)
	if _, err := s.handlePayload(t.Context(), messageEnvelope(body)); err != nil {
		t.Fatal(err)
	}
	if len(h.calls) != 1 || h.calls[0].Message.TopicRoot != "root" || strings.HasPrefix(h.calls[0].Message.Text, "@") {
		t.Fatalf("guest routing: %+v", h.calls)
	}
}

func newEventFeishuService(t *testing.T, feishu *feishuFake, h *fakeHost) (*Service, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var logs []string
	id := &fakeIdentity{owner: testOwnerOpenID, ownerChat: "oc_dm", groups: map[string]bool{"oc_group_1": true}}
	s := newService(config{
		appID: testAppID, domain: feishu.server.URL, contribution: "feishu",
		platform: &fakePlatform{bot: testBotOpenID}, host: h, identity: id.read,
		records: newFakeRecords(), httpClient: feishu.server.Client(),
		wait:           func(context.Context, time.Duration) error { return nil },
		receiveTimeout: time.Second, resourceTimeout: 2 * time.Second,
		logf: func(format string, args ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			mu.Unlock()
		},
	})
	return s, &logs
}

func ownerDMEvent(msgID, parentID, msgType, content string) []byte {
	msg := map[string]any{"message_id": msgID, "chat_id": "oc_dm", "chat_type": "p2p", "message_type": msgType, "content": content}
	if parentID != "" {
		msg["parent_id"] = parentID
	}
	b, _ := json.Marshal(map[string]any{
		"schema": "2.0",
		"header": map[string]any{"event_id": "ev_" + msgID, "event_type": eventMessageReceive, "app_id": testAppID},
		"event": map[string]any{
			"sender":  map[string]any{"sender_id": map[string]any{"open_id": testOwnerOpenID}, "sender_type": "user"},
			"message": msg,
		},
	})
	return b
}

func TestInboundImageAndFileOwnerDM(t *testing.T) {
	feishu := newFeishuFake(t)
	pngBytes := []byte("\x89PNG\r\n\x1a\nfake-png-bytes")
	pdfBytes := []byte("%PDF-1.7 sample document")
	feishu.setResource("om_img_1", "image", "img_k1", fakeResource{contentType: "image/png", body: pngBytes})
	feishu.setResource("om_file_1", "file", "file_k1", fakeResource{contentType: "application/pdf", body: pdfBytes})

	h := &fakeHost{}
	s, _ := newEventFeishuService(t, feishu, h)

	if _, err := s.handlePayload(context.Background(), ownerDMEvent("om_img_1", "", "image", `{"image_key":"img_k1"}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.waitInbound(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.handlePayload(context.Background(), ownerDMEvent("om_file_1", "", "file", `{"file_key":"file_k1","file_name":"../dir/report.pdf"}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.waitInbound(context.Background()); err != nil {
		t.Fatal(err)
	}
	calls := h.snapshot()
	if len(calls) != 2 {
		t.Fatalf("calls = %d, want 2", len(calls))
	}

	imgMsg := calls[0].Message
	if len(imgMsg.Images) != 1 || imgMsg.Images[0].Mime != "image/png" || len(imgMsg.Unsupported) != 0 {
		t.Fatalf("unexpected image msg: %+v", imgMsg)
	}
	gotImg, err := base64.StdEncoding.DecodeString(imgMsg.Images[0].Data)
	if err != nil || !bytes.Equal(gotImg, pngBytes) {
		t.Fatalf("decoded image mismatch: err=%v len=%d", err, len(gotImg))
	}

	fileMsg := calls[1].Message
	if len(fileMsg.Files) != 1 || fileMsg.Files[0].Name != "report.pdf" || fileMsg.Files[0].Mime != "application/pdf" || len(fileMsg.Unsupported) != 0 {
		t.Fatalf("unexpected file msg: %+v", fileMsg)
	}
	gotFile, err := base64.StdEncoding.DecodeString(fileMsg.Files[0].Data)
	if err != nil || !bytes.Equal(gotFile, pdfBytes) {
		t.Fatalf("decoded file mismatch: err=%v len=%d", err, len(gotFile))
	}
}

func TestInboundPostEmbeddedImagesAndMaxImageCap(t *testing.T) {
	feishu := newFeishuFake(t)
	for i := 1; i <= 6; i++ {
		feishu.setResource("om_post_many", "image", fmt.Sprintf("img_%d", i), fakeResource{
			contentType: "image/jpeg",
			body:        []byte(fmt.Sprintf("JPEG_%d", i)),
		})
	}
	feishu.setResource("om_post_only_img", "image", "img_only", fakeResource{
		contentType: "image/png",
		body:        []byte("\x89PNG\r\n\x1a\nonly"),
	})

	h := &fakeHost{}
	s, _ := newEventFeishuService(t, feishu, h)

	// 6 embedded images + 1 embedded video in one post: keeps first 4 images, never fetches 5th/6th, notes extra images & video.
	postContent := `{"zh_cn":{"title":"Screenshots","content":[[{"tag":"text","text":"Check these"},{"tag":"img","image_key":"img_1"},{"tag":"img","image_key":"img_2"},{"tag":"img","image_key":"img_3"},{"tag":"img","image_key":"img_4"},{"tag":"img","image_key":"img_5"},{"tag":"img","image_key":"img_6"},{"tag":"media","file_key":"vid_1"}]]},"en_us":{"title":"Alt","content":[[{"tag":"img","image_key":"img_alt_should_not_fetch"}]]}}`
	if _, err := s.handlePayload(context.Background(), ownerDMEvent("om_post_many", "", "post", postContent)); err != nil {
		t.Fatal(err)
	}
	if err := s.waitInbound(context.Background()); err != nil {
		t.Fatal(err)
	}
	if feishu.resourceCallCount() != maxImagesPerMessage {
		t.Fatalf("resource calls = %d, want %d (must not fetch beyond 4 images or other locale)", feishu.resourceCallCount(), maxImagesPerMessage)
	}
	m := h.snapshot()[0].Message
	if m.Text != "Screenshots\nCheck these" {
		t.Fatalf("post text = %q", m.Text)
	}
	if len(m.Images) != maxImagesPerMessage {
		t.Fatalf("images = %d, want %d", len(m.Images), maxImagesPerMessage)
	}
	joinedUnsupported := strings.Join(m.Unsupported, "; ")
	if !strings.Contains(joinedUnsupported, "4") || !strings.Contains(joinedUnsupported, "video") {
		t.Fatalf("unsupported = %v, want extra-images and video notices", m.Unsupported)
	}

	// Post with only an embedded image (no text) is still delivered.
	onlyImg := `{"zh_cn":{"content":[[{"tag":"img","image_key":"img_only"}]]}}`
	if _, err := s.handlePayload(context.Background(), ownerDMEvent("om_post_only_img", "", "post", onlyImg)); err != nil {
		t.Fatal(err)
	}
	if err := s.waitInbound(context.Background()); err != nil {
		t.Fatal(err)
	}
	calls := h.snapshot()
	if len(calls) != 2 || len(calls[1].Message.Images) != 1 || calls[1].Message.Text != "" {
		t.Fatalf("image-only post = %+v", calls[1].Message)
	}
}

func TestInboundQuotedTextImageFileAndMergeForward(t *testing.T) {
	feishu := newFeishuFake(t)
	feishu.setMessageData("om_q_img", false, `{"items":[{"message_id":"om_q_img","msg_type":"image","sender":{"id":"ou_a","sender_type":"user"},"body":{"content":"{\"image_key\":\"img_quoted\"}"}}]}`)
	feishu.setResource("om_q_img", "image", "img_quoted", fakeResource{contentType: "image/png", body: []byte("\x89PNG\r\n\x1a\nQ")})

	feishu.setMessageData("om_q_file", false, `{"items":[{"message_id":"om_q_file","msg_type":"file","sender":{"id":"ou_a","sender_type":"user"},"body":{"content":"{\"file_key\":\"file_quoted\",\"file_name\":\"spec.pdf\"}"}}]}`)
	feishu.setResource("om_q_file", "file", "file_quoted", fakeResource{contentType: "application/pdf", body: []byte("%PDF-quoted")})

	feishu.setMessageData("om_q_post", false, `{"items":[{"message_id":"om_q_post","msg_type":"post","sender":{"id":"ou_a","sender_type":"user"},"body":{"content":"{\"title\":\"Chart\",\"content\":[[{\"tag\":\"text\",\"text\":\"See metric\"},{\"tag\":\"img\",\"image_key\":\"img_qpost\"}]]}"}}]}`)
	feishu.setResource("om_q_post", "image", "img_qpost", fakeResource{contentType: "image/jpeg", body: []byte("JPEG-QPOST")})

	feishu.setMessageData("om_q_fwd", false, `{"items":[
		{"message_id":"om_q_fwd","msg_type":"merge_forward","sender":{"id":"ou_a","sender_type":"user"},"body":{"content":"{}"}},
		{"message_id":"om_q_fwd_c1","upper_message_id":"om_q_fwd","msg_type":"text","create_time":"1700000000000","sender":{"id":"ou_a","sender_type":"user"},"body":{"content":"{\"text\":\"Quoted forward line\"}"}},
		{"message_id":"om_q_fwd_c2","upper_message_id":"om_q_fwd","msg_type":"image","create_time":"1700000001000","sender":{"id":"ou_a","sender_type":"user"},"body":{"content":"{\"image_key\":\"img_never_fetch\"}"}}
	]}`)

	h := &fakeHost{}
	s, _ := newEventFeishuService(t, feishu, h)

	for _, ev := range [][]byte{
		ownerDMEvent("om_r1", "om_q_img", "text", `{"text":"what is in this screenshot?"}`),
		ownerDMEvent("om_r2", "om_q_file", "text", `{"text":"summarize this file"}`),
		ownerDMEvent("om_r3", "om_q_post", "text", `{"text":"explain the chart"}`),
	} {
		if _, err := s.handlePayload(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
		if err := s.waitInbound(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	beforeFwdRes := feishu.resourceCallCount()
	if _, err := s.handlePayload(context.Background(), ownerDMEvent("om_r4", "om_q_fwd", "text", `{"text":"summarize thread"}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.waitInbound(context.Background()); err != nil {
		t.Fatal(err)
	}
	if feishu.resourceCallCount() != beforeFwdRes {
		t.Fatalf("quoted merge_forward must not recursively download attachments: calls %d -> %d", beforeFwdRes, feishu.resourceCallCount())
	}
	// Missing read permission for parent_id must still deliver the owner's message.
	if _, err := s.handlePayload(context.Background(), ownerDMEvent("om_r5", "om_q_denied", "text", `{"text":"still works"}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.waitInbound(context.Background()); err != nil {
		t.Fatal(err)
	}

	calls := h.snapshot()
	if len(calls) != 5 {
		t.Fatalf("calls = %d, want 5", len(calls))
	}
	if len(calls[0].Message.Images) != 1 || calls[0].Message.Quote != "[image]" {
		t.Fatalf("quoted image msg: %+v", calls[0].Message)
	}
	if len(calls[1].Message.Files) != 1 || calls[1].Message.Files[0].Name != "spec.pdf" || calls[1].Message.Quote != "[file: spec.pdf]" {
		t.Fatalf("quoted file msg: %+v", calls[1].Message)
	}
	if len(calls[2].Message.Images) != 1 || !strings.Contains(calls[2].Message.Quote, "See metric") {
		t.Fatalf("quoted post msg: %+v", calls[2].Message)
	}
	if !strings.Contains(calls[3].Message.Forward, "Quoted forward line") || !strings.Contains(calls[3].Message.Forward, "[image]") {
		t.Fatalf("quoted merge_forward msg: %+v", calls[3].Message)
	}
	if calls[4].Message.Text != "still works" || calls[4].Message.Quote != "" {
		t.Fatalf("denied quote msg: %+v", calls[4].Message)
	}
}

func TestInboundMergeForwardPlainTextAndFailureFallback(t *testing.T) {
	feishu := newFeishuFake(t)
	feishu.setMessageData("om_fwd_ok", true, `{"items":[
		{"message_id":"om_fwd_ok","msg_type":"merge_forward","sender":{"id":"ou_owner","sender_type":"user"},"body":{"content":"{}"}},
		{"message_id":"om_c1","upper_message_id":"om_fwd_ok","msg_type":"text","create_time":"1700000000000","sender":{"id":"ou_alice","sender_type":"user"},"body":{"content":"{\"text\":\"First line\"}"}},
		{"message_id":"om_c2","upper_message_id":"om_fwd_ok","msg_type":"image","create_time":"1700000001000","sender":{"id":"ou_bob","sender_type":"user"},"body":{"content":"{\"image_key\":\"img_child\"}"}},
		{"message_id":"om_c3","upper_message_id":"om_fwd_ok","msg_type":"file","create_time":"1700000002000","sender":{"id":"ou_bob","sender_type":"user"},"body":{"content":"{\"file_key\":\"file_child\",\"file_name\":\"notes.txt\"}"}},
		{"message_id":"om_c4","upper_message_id":"om_fwd_ok","msg_type":"interactive","create_time":"1700000003000","sender":{"id":"cli_app","sender_type":"app"},"body":{"content":"{\"user_dsl\":\"{\\\"schema\\\":\\\"2.0\\\",\\\"header\\\":{\\\"title\\\":{\\\"tag\\\":\\\"plain_text\\\",\\\"content\\\":\\\"Alert\\\"}},\\\"body\\\":{\\\"elements\\\":[{\\\"tag\\\":\\\"markdown\\\",\\\"content\\\":\\\"Disk 90%\\\"}]}}\"}"}}
	]}`)
	feishu.setMessageData("om_fwd_ok", false, `{"items":[
		{"message_id":"om_fwd_ok","msg_type":"merge_forward","sender":{"id":"ou_owner","sender_type":"user"},"body":{"content":"{}"}},
		{"message_id":"om_c4","upper_message_id":"om_fwd_ok","msg_type":"interactive","create_time":"1700000003000","sender":{"id":"cli_app","sender_type":"app"},"body":{"content":"{\"title\":\"Alert\",\"card_link\":{\"url\":\"https://alerts.example.com/1\"}}"}}
	]}`)

	h := &fakeHost{}
	s, _ := newEventFeishuService(t, feishu, h)

	if _, err := s.handlePayload(context.Background(), ownerDMEvent("om_fwd_ok", "", "merge_forward", `{"content":"Merged and Forwarded Message"}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.waitInbound(context.Background()); err != nil {
		t.Fatal(err)
	}
	if feishu.resourceCallCount() != 0 {
		t.Fatalf("merge_forward must not recursively download attachments, got %d resource calls", feishu.resourceCallCount())
	}
	calls := h.snapshot()
	if len(calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(calls))
	}
	fwd := calls[0].Message
	for _, want := range []string{"First line", "[image]", "[file: notes.txt]", "Alert", "Disk 90%", "https://alerts.example.com/1"} {
		if !strings.Contains(fwd.Forward, want) {
			t.Fatalf("Forward missing %q:\n%s", want, fwd.Forward)
		}
	}
	if len(fwd.Images) != 0 || len(fwd.Files) != 0 || len(fwd.Unsupported) != 0 {
		t.Fatalf("unexpected media/unsupported on merge_forward: %+v", fwd)
	}

	// Unreadable merge_forward writes Unsupported instead of dropping the message.
	if _, err := s.handlePayload(context.Background(), ownerDMEvent("om_fwd_denied", "", "merge_forward", `{}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.waitInbound(context.Background()); err != nil {
		t.Fatal(err)
	}
	calls = h.snapshot()
	if len(calls) != 2 || len(calls[1].Message.Unsupported) != 1 || calls[1].Message.Forward != "" {
		t.Fatalf("denied merge_forward = %+v", calls[1].Message)
	}
}

func TestInboundRefusalsOversizedUnsupportedAndNoTokenLeak(t *testing.T) {
	const secretTok = "t-secret-event-token-abc123"
	feishu := newFeishuFake(t)
	feishu.setResource("om_big_img", "image", "img_big", fakeResource{contentType: "image/png", body: bytes.Repeat([]byte("x"), maxImageBytes+1)})
	feishu.setResource("om_big_file", "file", "file_big", fakeResource{status: http.StatusBadRequest, contentType: "application/json", body: []byte(`{"code":234037,"msg":"too large"}`)})
	feishu.setResource("om_234009", "image", "img_234009", fakeResource{status: http.StatusForbidden, contentType: "application/json", body: []byte(`{"code":234009,"msg":"external group Bearer ` + secretTok + `"}`)})
	feishu.setResource("om_234038", "file", "file_234038", fakeResource{status: http.StatusBadRequest, contentType: "application/json", body: []byte(`{"code":234038,"msg":"restricted ` + secretTok + `"}`)})
	feishu.setResource("om_err_leak", "file", "file_err", fakeResource{status: http.StatusForbidden, contentType: "application/json", body: []byte(`{"code":99991672,"msg":"denied token=` + secretTok + ` https://open.feishu.cn/a?ticket=xyz"}`)})

	h := &fakeHost{}
	s, logs := newEventFeishuService(t, feishu, h)
	s.cfg.platform = &rotatingTokenPlatform{tokens: []string{secretTok}}

	events := [][]byte{
		ownerDMEvent("om_big_img", "", "image", `{"image_key":"img_big"}`),
		ownerDMEvent("om_big_file", "", "file", `{"file_key":"file_big","file_name":"huge.zip"}`),
		ownerDMEvent("om_234009", "", "image", `{"image_key":"img_234009"}`),
		ownerDMEvent("om_234038", "", "file", `{"file_key":"file_234038","file_name":"secret.docx"}`),
		ownerDMEvent("om_err_leak", "", "file", `{"file_key":"file_err","file_name":"doc.txt"}`),
		ownerDMEvent("om_audio", "", "audio", `{"file_key":"aud_1"}`),
		ownerDMEvent("om_video", "", "media", `{"file_key":"vid_1"}`),
		ownerDMEvent("om_sticker", "", "sticker", `{"file_key":"stk_1"}`),
		ownerDMEvent("om_share", "", "share_chat", `{"chat_id":"oc_other"}`),
	}
	for _, ev := range events {
		if _, err := s.handlePayload(context.Background(), ev); err != nil {
			t.Fatalf("event must not return error: %v", err)
		}
		if err := s.waitInbound(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	calls := h.snapshot()
	if len(calls) != len(events) {
		t.Fatalf("calls = %d, want %d (must not silently drop)", len(calls), len(events))
	}
	if feishu.resourceCallCount() != 5 {
		t.Fatalf("resource calls = %d, want 5", feishu.resourceCallCount())
	}

	wants := []string{"3 MB", "huge.zip", "restricted", "secret.docx", "doc.txt", "audio", "video", "sticker", "share_chat"}
	for idx, want := range wants {
		m := calls[idx].Message
		if len(m.Images) != 0 || len(m.Files) != 0 {
			t.Fatalf("case %d unexpectedly attached media: %+v", idx, m)
		}
		joined := strings.Join(m.Unsupported, "; ")
		if !strings.Contains(joined, want) {
			t.Fatalf("case %d unsupported = %v, want substring %q", idx, m.Unsupported, want)
		}
		if strings.Contains(joined, secretTok) {
			t.Fatalf("case %d unsupported leaked token: %v", idx, m.Unsupported)
		}
	}
	for _, line := range *logs {
		if strings.Contains(line, secretTok) || strings.Contains(line, "ticket=xyz") {
			t.Fatalf("log line leaked secret: %q", line)
		}
	}
}

func ownerGroupEvent(msgID, threadID, rootID, parentID, msgType, content string) []byte {
	msg := map[string]any{
		"message_id": msgID, "chat_id": "oc_group_1", "chat_type": "group",
		"message_type": msgType, "content": content,
		"mentions": []map[string]any{{"key": "@_user_1", "name": "Bot", "id": map[string]any{"open_id": testBotOpenID}}},
	}
	if threadID != "" {
		msg["thread_id"] = threadID
	}
	if rootID != "" {
		msg["root_id"] = rootID
	}
	if parentID != "" {
		msg["parent_id"] = parentID
	}
	b, _ := json.Marshal(map[string]any{
		"schema": "2.0",
		"header": map[string]any{"event_id": "ev_" + msgID, "event_type": eventMessageReceive, "app_id": testAppID},
		"event": map[string]any{
			"sender":  map[string]any{"sender_id": map[string]any{"open_id": testOwnerOpenID}, "sender_type": "user"},
			"message": msg,
		},
	})
	return b
}

// TestSlowDownloadDoesNotBlockAckAndDeduplicatesRedelivery verifies P1: slow resource downloads run off the
// long-connection ACK path, never block later events, deduplicate in-flight and post-completion redeliveries
// by message_id, and drain cleanly when Service.Run is canceled.
func TestSlowDownloadDoesNotBlockAckAndDeduplicatesRedelivery(t *testing.T) {
	wsSrv := newWSServer(t, nil)
	downloadStarted := make(chan struct{}, 4)
	releaseDownload := make(chan struct{})
	var downloadHits atomic.Int32

	resSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downloadHits.Add(1)
		downloadStarted <- struct{}{}
		select {
		case <-releaseDownload:
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("\x89PNG\r\n\x1a\nslow-image"))
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(resSrv.Close)

	host := &fakeHost{}
	id := &fakeIdentity{owner: testOwnerOpenID, ownerChat: "oc_dm"}
	// Combine wsServer for endpoint/ws and resSrv for REST resource download.
	wsClient := larkauth.NewClient(wsSrv.server.Client(), time.Now, larkauth.App{
		AppID: testAppID, AppSecret: "secret", Open: wsSrv.server.URL,
	}, nil)
	plat := &wsResourcePlatform{wsClient: wsClient}
	s := newService(config{
		appID: testAppID, domain: resSrv.URL, contribution: "feishu",
		platform: plat, host: host, identity: id.read, records: newFakeRecords(),
		httpClient: resSrv.Client(), pingInterval: 50 * time.Millisecond,
		receiveTimeout: time.Second, resourceTimeout: 5 * time.Second,
		wait: func(context.Context, time.Duration) error { return nil },
		logf: func(string, ...any) {},
	})
	// validateEndpoint checks the ws URL host against cfg.domain; both servers bind 127.0.0.1.
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- s.Run(ctx) }()

	peer := wsSrv.waitConn(t)

	slowImgEv := ownerDMEvent("om_slow_img", "", "image", `{"image_key":"img_slow"}`)
	wsSrv.push(peer, slowImgEv, 0, 0)

	// ACK must arrive immediately even though the image download is still blocked.
	if ack := wsSrv.waitAck(t, peer); ack.code != 200 {
		t.Fatalf("slow image ack = %d, want 200", ack.code)
	}
	select {
	case <-downloadStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("background image download never started")
	}

	// While the slow download is still blocked, a subsequent fast text event is ACKed and delivered.
	wsSrv.push(peer, ownerDMEvent("om_fast_txt", "", "text", `{"text":"ping while downloading"}`), 0, 0)
	if ack := wsSrv.waitAck(t, peer); ack.code != 200 {
		t.Fatalf("fast text ack = %d, want 200", ack.code)
	}
	waitFor(t, func() bool { return len(host.snapshot()) == 1 }, "fast text not delivered while slow download blocked")
	if got := host.snapshot()[0].Message.ID; got != "om_fast_txt" {
		t.Fatalf("first delivered = %q, want om_fast_txt", got)
	}

	// Redelivering the same message_id while in-flight ACKs 200 without duplicating download or delivery.
	wsSrv.push(peer, slowImgEv, 0, 0)
	if ack := wsSrv.waitAck(t, peer); ack.code != 200 {
		t.Fatalf("in-flight duplicate ack = %d, want 200", ack.code)
	}
	if hits := downloadHits.Load(); hits != 1 {
		t.Fatalf("download hits during in-flight duplicate = %d, want 1", hits)
	}

	// Release download and verify single delivery.
	close(releaseDownload)
	waitFor(t, func() bool { return len(host.snapshot()) == 2 }, "slow image not delivered after unblock")
	if calls := host.snapshot(); calls[1].Message.ID != "om_slow_img" || len(calls[1].Message.Images) != 1 {
		t.Fatalf("slow image delivery = %+v", calls[1].Message)
	}

	// Redelivering after completion still deduplicates without extra download or delivery.
	wsSrv.push(peer, slowImgEv, 0, 0)
	if ack := wsSrv.waitAck(t, peer); ack.code != 200 {
		t.Fatalf("post-completion duplicate ack = %d, want 200", ack.code)
	}
	if err := s.waitInbound(context.Background()); err != nil {
		t.Fatal(err)
	}
	if hits := downloadHits.Load(); hits != 1 || len(host.snapshot()) != 2 {
		t.Fatalf("post-completion duplicate leaked: hits=%d calls=%d", hits, len(host.snapshot()))
	}

	cancel()
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("Service.Run exit err: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Service.Run did not drain and exit cleanly")
	}
}

type wsResourcePlatform struct {
	wsClient *larkauth.Client
}

func (p *wsResourcePlatform) Endpoint(ctx context.Context) (larkauth.Endpoint, error) {
	return p.wsClient.Endpoint(ctx)
}
func (p *wsResourcePlatform) TenantToken(context.Context) (string, int64, error) {
	return "t-ws-test", 3600, nil
}
func (p *wsResourcePlatform) BotInfo(context.Context) (larkauth.BotInfo, error) {
	return larkauth.BotInfo{OpenID: testBotOpenID, AppName: "Test Bot"}, nil
}

// TestTopicMessagesSkipQuoteAndMergeForwardExpansion verifies P2: messages inside a topic (thread_id != "")
// never read parent_id or expand merge_forward, leaving Quote and Forward empty with zero external fetches.
func TestTopicMessagesSkipQuoteAndMergeForwardExpansion(t *testing.T) {
	feishu := newFeishuFake(t)
	feishu.setMessageData("om_topic_parent", false, `{"items":[{"message_id":"om_topic_parent","msg_type":"image","sender":{"id":"ou_other","sender_type":"user"},"body":{"content":"{\"image_key\":\"img_parent\"}"}}]}`)
	feishu.setResource("om_topic_parent", "image", "img_parent", fakeResource{contentType: "image/png", body: []byte("\x89PNG\r\n\x1a\nP")})
	feishu.setMessageData("om_topic_fwd", false, `{"items":[
		{"message_id":"om_topic_fwd","msg_type":"merge_forward","body":{"content":"{}"}},
		{"message_id":"om_topic_fwd_c1","upper_message_id":"om_topic_fwd","msg_type":"text","create_time":"1700000000000","body":{"content":"{\"text\":\"Leaked history\"}"}}
	]}`)
	feishu.setResource("om_topic_post", "image", "img_own", fakeResource{contentType: "image/png", body: []byte("\x89PNG\r\n\x1a\nOWN")})

	h := &fakeHost{}
	s, _ := newEventFeishuService(t, feishu, h)

	// 1. Topic text reply with parent_id: zero reads, Quote & Forward empty.
	if _, err := s.handlePayload(context.Background(), ownerGroupEvent("om_t_txt", "ot_1", "om_topic_parent", "om_topic_parent", "text", `{"text":"@_user_1 check this"}`)); err != nil {
		t.Fatal(err)
	}
	// 2. Topic merge_forward: zero reads, not expanded.
	if _, err := s.handlePayload(context.Background(), ownerGroupEvent("om_topic_fwd", "ot_1", "om_topic_parent", "", "merge_forward", `{}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.waitInbound(context.Background()); err != nil {
		t.Fatal(err)
	}
	if feishu.messageReadCalls() != 0 || feishu.resourceCallCount() != 0 {
		t.Fatalf("topic events made external calls: reads=%d resources=%d", feishu.messageReadCalls(), feishu.resourceCallCount())
	}
	calls := h.snapshot()
	if len(calls) != 1 || calls[0].Message.Quote != "" || calls[0].Message.Forward != "" || len(calls[0].Message.Images) != 0 {
		t.Fatalf("unexpected topic calls: %+v", calls)
	}

	// 3. Topic post with owner's own embedded image + parent_id: downloads only owner's image, skips parent quote.
	postBody := `{"zh_cn":{"content":[[{"tag":"at","user_id":"ou_bot_1","user_name":"Bot"},{"tag":"text","text":"own image"},{"tag":"img","image_key":"img_own"}]]}}`
	if _, err := s.handlePayload(context.Background(), ownerGroupEvent("om_topic_post", "ot_1", "om_topic_parent", "om_topic_parent", "post", postBody)); err != nil {
		t.Fatal(err)
	}
	if err := s.waitInbound(context.Background()); err != nil {
		t.Fatal(err)
	}
	if feishu.messageReadCalls() != 0 || feishu.resourceCallCount() != 1 {
		t.Fatalf("topic post calls: reads=%d resources=%d, want 0/1", feishu.messageReadCalls(), feishu.resourceCallCount())
	}
	calls = h.snapshot()
	if len(calls) != 2 || calls[1].Message.Quote != "" || calls[1].Message.Forward != "" || len(calls[1].Message.Images) != 1 {
		t.Fatalf("topic post msg: %+v", calls[1].Message)
	}

	// 4. Control: regular group message (thread_id == "") with parent_id still expands quote & quoted media.
	if _, err := s.handlePayload(context.Background(), ownerGroupEvent("om_grp_reply", "", "", "om_topic_parent", "text", `{"text":"@_user_1 explain"}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.waitInbound(context.Background()); err != nil {
		t.Fatal(err)
	}
	calls = h.snapshot()
	if len(calls) != 3 || calls[2].Message.Quote != "[image]" || len(calls[2].Message.Images) != 1 {
		t.Fatalf("non-topic group reply must still expand quote: %+v", calls[2].Message)
	}
}

// TestPrivateForwardWithNoteCoalescing verifies P2: private merge_forward + note events are coalesced into
// a single delivery across normal order, reversed order, standalone timeout, unrelated message release, and cancel.
func TestPrivateForwardWithNoteCoalescing(t *testing.T) {
	const fwdHistory = `{"items":[
		{"message_id":"om_fwd","msg_type":"merge_forward","body":{"content":"{}"}},
		{"message_id":"om_fwd_1","upper_message_id":"om_fwd","msg_type":"text","create_time":"1700000000000","sender":{"id":"ou_a","sender_type":"user"},"body":{"content":"{\"text\":\"Book the room\"}"}},
		{"message_id":"om_fwd_2","upper_message_id":"om_fwd","msg_type":"text","create_time":"1700000001000","sender":{"id":"ou_b","sender_type":"user"},"body":{"content":"{\"text\":\"Send the agenda\"}"}}
	]}`

	newControlled := func(t *testing.T) (*feishuFake, *fakeHost, *Service, chan time.Duration, chan struct{}) {
		t.Helper()
		feishu := newFeishuFake(t)
		feishu.setMessageData("om_fwd", false, fwdHistory)
		feishu.setMessageData("om_fwd", true, fwdHistory)
		h := &fakeHost{}
		s, _ := newEventFeishuService(t, feishu, h)
		now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
		s.cfg.now = func() time.Time { return now }
		s.cfg.forwardNoteWait = 3 * time.Second
		waitStarted := make(chan time.Duration, 4)
		releaseWait := make(chan struct{})
		s.cfg.wait = func(wctx context.Context, d time.Duration) error {
			waitStarted <- d
			select {
			case <-wctx.Done():
				return wctx.Err()
			case <-releaseWait:
				return nil
			}
		}
		return feishu, h, s, waitStarted, releaseWait
	}

	t.Run("normal_order_forward_then_note", func(t *testing.T) {
		feishu, h, s, waitStarted, _ := newControlled(t)
		if _, err := s.handlePayload(context.Background(), ownerDMEvent("om_fwd", "", "merge_forward", `{}`)); err != nil {
			t.Fatal(err)
		}
		if d := <-waitStarted; d != 3*time.Second {
			t.Fatalf("forward wait = %v, want 3s", d)
		}
		if len(h.snapshot()) != 0 || feishu.messageReadCalls() != 0 {
			t.Fatalf("forward must stay silent while waiting: calls=%d reads=%d", len(h.snapshot()), feishu.messageReadCalls())
		}

		if _, err := s.handlePayload(context.Background(), ownerDMEvent("om_note", "om_fwd", "text", `{"text":"<p>Please summarize</p><p>and list todos</p>"}`)); err != nil {
			t.Fatal(err)
		}
		if err := s.waitInbound(context.Background()); err != nil {
			t.Fatal(err)
		}
		calls := h.snapshot()
		if len(calls) != 1 {
			t.Fatalf("calls = %d, want 1 coalesced delivery: %+v", len(calls), calls)
		}
		m := calls[0].Message
		if m.ID != "om_note" || m.Text != "Please summarize\nand list todos" || strings.Contains(m.Text, "<p>") {
			t.Fatalf("note message = %+v", m)
		}
		if !strings.Contains(m.Forward, "Book the room") || !strings.Contains(m.Forward, "Send the agenda") {
			t.Fatalf("missing forward history: %q", m.Forward)
		}
		if feishu.messageReadCalls() != 1 {
			t.Fatalf("message reads = %d, want 1", feishu.messageReadCalls())
		}
	})

	t.Run("reversed_order_note_then_forward", func(t *testing.T) {
		feishu, h, s, _, _ := newControlled(t)
		if _, err := s.handlePayload(context.Background(), ownerDMEvent("om_note", "om_fwd", "text", `{"text":"<p>Summary first</p>"}`)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.handlePayload(context.Background(), ownerDMEvent("om_fwd", "", "merge_forward", `{}`)); err != nil {
			t.Fatal(err)
		}
		if err := s.waitInbound(context.Background()); err != nil {
			t.Fatal(err)
		}
		calls := h.snapshot()
		if len(calls) != 1 || calls[0].Message.ID != "om_note" || calls[0].Message.Text != "Summary first" {
			t.Fatalf("reversed order calls = %+v", calls)
		}
		if !strings.Contains(calls[0].Message.Forward, "Book the room") {
			t.Fatalf("missing forward history: %q", calls[0].Message.Forward)
		}
		if feishu.messageReadCalls() != 1 {
			t.Fatalf("message reads = %d, want 1 (suppressed forward must not re-fetch)", feishu.messageReadCalls())
		}
	})

	t.Run("standalone_forward_timeout_delivers_once", func(t *testing.T) {
		_, h, s, waitStarted, releaseWait := newControlled(t)
		if _, err := s.handlePayload(context.Background(), ownerDMEvent("om_fwd", "", "merge_forward", `{}`)); err != nil {
			t.Fatal(err)
		}
		<-waitStarted
		close(releaseWait)
		if err := s.waitInbound(context.Background()); err != nil {
			t.Fatal(err)
		}
		calls := h.snapshot()
		if len(calls) != 1 || calls[0].Message.ID != "om_fwd" || !strings.Contains(calls[0].Message.Forward, "Book the room") {
			t.Fatalf("standalone forward calls = %+v", calls)
		}
	})

	t.Run("unrelated_dm_releases_waiting_forward_immediately", func(t *testing.T) {
		_, h, s, waitStarted, _ := newControlled(t)
		if _, err := s.handlePayload(context.Background(), ownerDMEvent("om_fwd", "", "merge_forward", `{}`)); err != nil {
			t.Fatal(err)
		}
		<-waitStarted
		// A bot command or ordinary text ends the wait immediately without closing releaseWait.
		if _, err := s.handlePayload(context.Background(), ownerDMEvent("om_cmd", "om_fwd", "text", `{"text":"/help"}`)); err != nil {
			t.Fatal(err)
		}
		if err := s.waitInbound(context.Background()); err != nil {
			t.Fatal(err)
		}
		calls := h.snapshot()
		if len(calls) != 2 {
			t.Fatalf("calls = %d, want 2 (forward released + command): %+v", len(calls), calls)
		}
		sawForward := false
		for _, c := range calls {
			if c.Message.ID == "om_fwd" && strings.Contains(c.Message.Forward, "Book the room") {
				sawForward = true
			}
		}
		if !sawForward {
			t.Fatalf("waiting forward was not released on its own: %+v", calls)
		}
	})

	t.Run("cancel_during_wait_cleans_up_without_delivery", func(t *testing.T) {
		_, h, s, waitStarted, _ := newControlled(t)
		ctx, cancel := context.WithCancel(context.Background())
		if _, err := s.handlePayload(ctx, ownerDMEvent("om_fwd", "", "merge_forward", `{}`)); err != nil {
			t.Fatal(err)
		}
		<-waitStarted
		cancel()
		if err := s.waitInbound(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(h.snapshot()) != 0 {
			t.Fatalf("canceled forward must not deliver: %+v", h.snapshot())
		}
		s.inboundMu.Lock()
		remaining := len(s.pendingForwards)
		s.inboundMu.Unlock()
		if remaining != 0 {
			t.Fatalf("pendingForwards not cleaned up: %d", remaining)
		}
	})
}
