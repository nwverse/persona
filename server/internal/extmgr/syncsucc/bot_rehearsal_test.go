package syncsucc_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	larkext "github.com/nwverse/persona/server/extensions/lark"
	"github.com/nwverse/persona/server/extensions/lark/botcodec"
	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	channelbook "github.com/nwverse/persona/server/internal/assistant/conversation/channels"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/secretkey"
)

// The manager, both channel writers, admission queue and storage are real.
// The test ends the assistant turn locally before any model or device is involved.
type rehearsalHost struct {
	channelbook.Host
	ctx      context.Context
	store    *botStore
	t        *testing.T
	executed atomic.Int32
}

func (h *rehearsalHost) ChannelStore() channelbook.Store { return h.store }
func (h *rehearsalHost) Logf(format string, args ...any) { h.t.Logf(format, args...) }
func (h *rehearsalHost) RunCtx() context.Context         { return h.ctx }
func (h *rehearsalHost) AdmittedChannel(_ context.Context, id string) (channel.View, error) {
	return channel.View{ID: id, Kind: channel.KindIM, Source: channel.SourcePlugin, Installed: true, Enabled: true, State: channel.StateConnected}, nil
}
func (*rehearsalHost) LegacyRuns(context.Context) []*channel.Run { return nil }
func (*rehearsalHost) DefaultTags() channelbook.Tags             { return nil }
func (*rehearsalHost) Changed()                                  {}
func (*rehearsalHost) RepliesChanged()                           {}
func (h *rehearsalHost) Execute(_ context.Context, _ channelpace.Binding, d *channelbook.Delivery) (*channel.Run, error) {
	m, _, err := d.Message()
	if err != nil || m.ID != "om_new" {
		h.t.Errorf("unexpected admission %q: %v", m.ID, err)
	}
	h.executed.Add(1)
	return nil, nil
}

func TestBotRehearsal(t *testing.T) {
	store := &botStore{}
	store.DB, store.url = openStoreAt(t)
	if err := store.PutSetting(t.Context(), "extension_sandbox", json.RawMessage(`{"seeded":true,"on":{"lark":false}}`)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
	defer cancel()
	var live, sent atomic.Int32
	sockets := make(chan *websocket.Conn, 8)
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/callback/ws/endpoint":
			fmt.Fprintf(w, `{"code":0,"data":{"URL":"ws://%s/ws?service_id=42","ClientConfig":{"PingInterval":30}}}`, r.Host)
		case "/open-apis/auth/v3/tenant_access_token/internal":
			fmt.Fprint(w, `{"code":0,"tenant_access_token":"example","expire":7200}`)
		case "/open-apis/bot/v3/info":
			fmt.Fprint(w, `{"code":0,"bot":{"open_id":"ou_robot","app_name":"Demo"}}`)
		case "/ws":
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow()
			if live.Add(1) != 1 {
				t.Error("overlapping connections")
			}
			defer live.Add(-1)
			sockets <- c
			for {
				_, b, err := c.Read(ctx)
				if err != nil {
					return
				}
				f, err := botcodec.UnmarshalFrame(b)
				if err != nil {
					t.Error(err)
					return
				}
				if f.Method == botcodec.FrameControl {
					pong := &botcodec.Frame{Service: 42, Method: botcodec.FrameControl, Headers: []botcodec.Header{{Key: "type", Value: "pong"}}}
					if c.Write(ctx, websocket.MessageBinary, pong.Marshal()) != nil {
						return
					}
				}
			}
		case "/open-apis/im/v1/messages":
			var body struct {
				ID string `json:"receive_id"`
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || (body.ID != "ou_owner" && body.ID != "oc_owner") {
				t.Errorf("wrong target: %q", body.ID)
			}
			fmt.Fprintf(w, `{"code":0,"data":{"message_id":"om_sent_%d"}}`, sent.Add(1))
		default:
			t.Log("other request", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer platform.Close()
	home := t.TempDir()
	key := filepath.Join(home, "secret.key")
	sealed, err := secretkey.NewWithFallback(key).Seal("synthetic")
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]json.RawMessage
	if err := json.Unmarshal(larkext.Manifest, &manifest); err != nil {
		t.Fatal(err)
	}
	manifest["runtime"] = json.RawMessage(fmt.Sprintf(`{"command":{%q:"bin/run"},"rpc":"stdio"}`, runtime.GOOS+"-"+runtime.GOARCH))
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := extension.ParseMarket(extension.Official.Spec)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	row := extension.Record{ID: "lark", Source: extension.SourceInstalled, Origin: extension.MarketOrigin(extension.MarketID(spec), "lark"), MarketKey: extension.Official.SigningKey, Version: "0.1.0", Manifest: raw, Enabled: true, InstalledAt: now, UpdatedAt: now, Config: json.RawMessage(fmt.Sprintf(`{"app_id":"cli_example","domain":%q}`, platform.URL)), PutSecrets: map[string]string{"app_secret": sealed}}
	if err := json.Unmarshal(manifest["permissions"], &row.Granted); err != nil {
		t.Fatal(err)
	}
	files := packageFiles(t, "lark", row.Version, "")
	files["bin/run"] = strings.Replace(files["bin/run"], "SYNCSUCC_TEST_PLUGIN=1", "SYNCSUCC_TEST_PLUGIN=1 SYNCSUCC_TEST_LARK=1", 1)
	files[extension.ManifestFile] = string(raw)
	for name, body := range files {
		path := filepath.Join(home, "extensions", "installed", row.StorageKey(), row.Version, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.PutExtension(ctx, row); err != nil {
		t.Fatal(err)
	}
	settings := strings.NewReplacer("example/tokens", "lark/app", "http://127.0.0.1:1", platform.URL).Replace(groupBot)
	if err := store.PutSettings(ctx, map[string]any{"bots.feishu": json.RawMessage(settings), "bots.feishu.state": json.RawMessage(`{"current":{"kind":"main"},"seen":["once"]}`)}); err != nil {
		t.Fatal(err)
	}
	initial := store.hand(t)
	if !botport.InBuild() {
		store.hand(t, capabilitywire.OwnerExtension)
	}
	inbound := make(chan assistantwire.ChannelReceive, 4)
	visitors := make(chan assistantwire.FeishuGuestTurn, 2)
	presses := make(chan assistantwire.ChannelPress, 2)
	host := &rehearsalHost{ctx: ctx, store: store, t: t}
	book := channelbook.New(host, time.Now)
	layer, _ := larkhost.New(moduleswitch.Set{}, nil, larkhost.Start{ChatNow: time.Now, Now: time.Now, PostNow: time.Now, Logf: t.Logf})
	manager := extmgr.New(extmgr.Options{Dir: home,
		ChannelTransfer: func(ctx context.Context, change func(context.Context) error) error {
			return channelbook.WithTransfer(book, func() error { return change(larkhost.WithLayer(ctx, func() larkhost.Layer { return layer })) })
		}, SecretKey: key, Store: store, Lang: func() i18n.Lang { return i18n.En }, Config: &extmgr.Config{Listen: ":18660", Token: "synthetic", PublicURL: "http://hub.example:18660"}, Logf: t.Logf, Assistant: func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
			switch method {
			case assistantwire.MethodFeishuGuest:
				var in assistantwire.FeishuGuestTurn
				if err := json.Unmarshal(params, &in); err != nil {
					return nil, err
				}
				visitors <- in
			case assistantwire.MethodChannelPress:
				var in assistantwire.ChannelPress
				if err := json.Unmarshal(params, &in); err != nil {
					return nil, err
				}
				presses <- in
			case assistantwire.MethodChannelReceive:
				var in assistantwire.ChannelReceive
				if err := json.Unmarshal(params, &in); err != nil {
					return nil, err
				}
				message, err := channelpace.ReceiveMessage(in.Message)
				if err != nil {
					return nil, err
				}
				ticket, err := book.Admit(ctx, in.Channel, message, in.Action, in.OwnerGeneration)
				if err != nil {
					return nil, err
				}
				if ticket != nil {
					ticket.Deliver()
				}
				inbound <- in
			case assistantwire.MethodModelsUsable:
				// The rebased Lark manifest declares the Inbox connector, whose enable gate asks whether the
				// sorting model is usable. The rehearsal stops before any model call, so report it available.
				return json.Marshal(assistantwire.ModelsUsableResult{Usable: true})
			}
			return json.RawMessage(`{"status":"answered","text":"Done"}`), nil
		}})
	done := make(chan error, 1)
	go func() { done <- manager.Run(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case <-manager.Started():
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	socket := func() *websocket.Conn {
		t.Helper()
		select {
		case c := <-sockets:
			return c
		case <-time.After(12 * time.Second):
			t.Fatal("no socket")
			return nil
		}
	}
	if botport.InBuild() {
		socket()
		if err := manager.SwitchBot(ctx, capabilitywire.OwnerExtension); err != nil {
			t.Fatal("takeover", err)
		}
	}
	c := socket()
	if owner := store.hand(t); owner.Generation != initial.Generation+1 || owner.Owner != capabilitywire.OwnerExtension {
		t.Fatal(owner)
	}
	frame := botcodec.Frame{Service: 42, Method: botcodec.FrameData, Headers: []botcodec.Header{{Key: "type", Value: "event"}, {Key: "message_id", Value: "om_new"}}, Payload: []byte(fmt.Sprintf(`{"schema":"2.0","header":{"event_type":"im.message.receive_v1","event_id":"ev_new","app_id":"cli_example","create_time":"%d"},"event":{"sender":{"sender_id":{"open_id":"ou_owner"},"sender_type":"user"},"message":{"message_id":"om_new","message_type":"text","chat_type":"p2p","chat_id":"oc_owner","content":"{\"text\":\"Hello\"}"}}}`, time.Now().UnixMilli()))}
	if err := c.Write(ctx, websocket.MessageBinary, frame.Marshal()); err != nil {
		t.Fatal(err)
	}
	select {
	case in := <-inbound:
		if in.OwnerGeneration != initial.Generation+1 || host.executed.Load() != 1 {
			t.Fatal("wrong receiver generation")
		}
	case <-time.After(8 * time.Second):
		t.Fatal("no received event")
	}

	push := func(ref, id, payload string) {
		t.Helper()
		if !json.Valid([]byte(payload)) {
			t.Fatal("invalid event")
		}
		f := botcodec.Frame{Service: 42, Method: botcodec.FrameData, Headers: []botcodec.Header{{Key: "type", Value: ref}, {Key: "message_id", Value: id}}, Payload: []byte(payload)}
		if err := c.Write(ctx, websocket.MessageBinary, f.Marshal()); err != nil {
			t.Fatal(err)
		}
	}
	push("event", "om_visitor", `{"schema":"2.0","header":{"event_type":"im.message.receive_v1","event_id":"ev_visitor","app_id":"cli_example"},"event":{"sender":{"sender_id":{"open_id":"ou_visitor"},"sender_type":"user"},"message":{"message_id":"om_visitor","message_type":"text","thread_id":"omt_1","chat_type":"group","chat_id":"oc_group","content":"{\"text\":\"@_user_1 Hello there?\"}","mentions":[{"key":"@_user_1","id":{"open_id":"ou_robot"},"name":"Demo"}]}}}`)
	select {
	case in := <-visitors:
		if in.ChatID != "oc_group" || in.Conversation != "omt_1" || len(store.visitors(t)) != 1 {
			t.Fatalf("guest misrouted: %+v", in)
		}
		if _, _, err := manager.AppCall(ctx, assistantwire.AppCall{AppID: assistantwire.AppFeishu, Method: assistantwire.FeishuGuestEnd, Params: json.RawMessage(fmt.Sprintf(`{"guest":%q,"outcome":"no_reply"}`, in.ID))}); err != nil {
			t.Fatal(err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("no visitor received")
	}
	send := func(params string) {
		t.Helper()
		if _, ok, err := manager.AppCall(ctx, assistantwire.AppCall{AppID: assistantwire.AppChannels, Method: assistantwire.ChannelsSend, Params: json.RawMessage(params)}); err != nil || !ok {
			t.Fatal("send", err)
		}
	}
	const notice = `{"channel":"feishu","ref":"demo","kind":"push","text":"Received"}`
	send(notice)
	send(`{"channel":"feishu","ref":"ask:1","kind":"ask","text":"Proceed?","ask":{"token":"tok","actions":[{"id":"allow","title":"Allow"}]}}`)
	push("event", "om_action", `{"schema":"2.0","header":{"event_type":"card.action.trigger","event_id":"ev_action","app_id":"cli_example"},"event":{"operator":{"open_id":"ou_owner"},"action":{"tag":"button","value":{"token":"tok","action":"allow"}},"context":{"open_message_id":"om_sent_2","open_chat_id":"oc_owner"}}}`)
	select {
	case p := <-presses:
		if p.OwnerGeneration != initial.Generation+1 || p.MessageID != "om_sent_2" || p.Button != "allow" || p.Token != "tok" || p.Action == "" {
			t.Fatal("button, approval action or owner generation was lost")
		}
	case <-time.After(8 * time.Second):
		t.Fatal("no card press")
	}
	if !botport.InBuild() {
		// Restart the installed writer on the same database, with no native
		// implementation available to fill in for it.
		m := &managed{t: t, manager: manager}
		for _, on := range []bool{false, true} {
			m.do("PUT", "/api/v1/extensions/lark/-/enabled", map[string]any{"enabled": on}, http.StatusOK)
		}
		socket()
	}
	send(notice)
	if sent.Load() != 2 {
		t.Fatalf("unexpected deliveries %d", sent.Load())
	}
	if !botport.InBuild() {
		return
	}
	if err := manager.SwitchBot(ctx, capabilitywire.OwnerBuiltin); err != nil {
		t.Fatal("return", err)
	}
	socket()
	if owner := store.hand(t); owner.Generation != initial.Generation+2 || owner.Owner != capabilitywire.OwnerBuiltin {
		t.Fatal(owner)
	}
	var state struct{ Seen []string }
	if _, err := store.Setting(ctx, "bots.feishu.state", &state); err != nil || len(state.Seen) != 2 || state.Seen[0] != "once" || state.Seen[1] != "om_new" {
		t.Fatal("lost state", err)
	}
}
