package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/triagepace"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/modapi"
)

const ownerName = "Alex Example"

// clock is the pacing's fake clock (triagepace.SetClock): it moves only when a test moves it.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock(t *testing.T) *clock {
	c := &clock{now: time.Now().UTC().Truncate(time.Hour)}
	t.Cleanup(triagepace.SetClock(c.Now))
	return c
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func (c *clock) Set(at time.Time) {
	c.mu.Lock()
	if at.After(c.now) {
		c.now = at
	}
	c.mu.Unlock()
}

var tokenRe = regexp.MustCompile(`#k[0-9]+`)

// model is the triage model: an HTTP endpoint that counts its calls, notes when a triage call first showed each
// message (by the token every test message carries) and answers from what it is shown.
type model struct {
	mu      sync.Mutex
	clock   *clock
	triage  int // calls with the triage prompt
	recheck int // calls with the recheck (settled) prompt
	other   int // any other call (drafts, folders…): counted apart
	seen    map[string]time.Time
	calls   []call // the triage calls, in order
	down    bool
	tier    func(user string) string // the tier a triage prompt gets ("" fyi)
	hold    chan struct{}            // when set, the next triage call waits for it to close
	holding chan struct{}            // gets a value when a call starts waiting on hold
	during  func()                   // when set, runs while the next triage call is answered
	url     string
}

func newModel(t *testing.T, c *clock) *model {
	m := &model{clock: c, seen: map[string]time.Time{}}
	srv := httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(srv.Close)
	m.url = srv.URL
	return m
}

func (m *model) serve(rw http.ResponseWriter, r *http.Request) {
	var req struct {
		System   string `json:"system"`
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(rw, err.Error(), http.StatusBadRequest)
		return
	}
	user := ""
	if len(req.Messages) > 0 {
		user = req.Messages[0].Content
	}
	reply := `{"state":"open","reason":"still open"}`
	m.mu.Lock()
	switch {
	case strings.Contains(req.System, `"state":"replied`):
		m.recheck++
		m.mu.Unlock()
	case !strings.Contains(req.System, `"tier":"action|fyi|noise"`):
		m.other++
		m.mu.Unlock()
	default:
		m.triage++
		m.calls = append(m.calls, call{at: m.clock.Now(), tokens: tokenRe.FindAllString(user, -1)})
		for _, tok := range tokenRe.FindAllString(user, -1) {
			if _, ok := m.seen[tok]; !ok {
				m.seen[tok] = m.clock.Now()
			}
		}
		hold, holding, during, down := m.hold, m.holding, m.during, m.down
		m.hold, m.during = nil, nil
		tier := "fyi"
		if m.tier != nil {
			tier = m.tier(user)
		}
		m.mu.Unlock()
		if during != nil {
			during()
		}
		if hold != nil {
			holding <- struct{}{}
			<-hold
		}
		if down {
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(http.StatusInternalServerError)
			_, _ = rw.Write([]byte(`{"type":"error","error":{"type":"api_error","message":"example failure"}}`))
			return
		}
		reply = fmt.Sprintf(`{"tier":%q,"summary":"an example","reason":"an example"}`, tier)
	}
	rw.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(rw).Encode(map[string]any{"content": []map[string]any{{"type": "text", "text": reply}}})
}

func (m *model) counts() (triage, recheck int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.triage, m.recheck
}

func (m *model) seenAt(token string) (time.Time, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	at, ok := m.seen[token]
	return at, ok
}

func (m *model) set(f func(*model)) {
	m.mu.Lock()
	f(m)
	m.mu.Unlock()
}

// call is one triage call: when, and the tokens of the messages its prompt showed.
type call struct {
	at     time.Time
	tokens []string
}

// settleMsg is a message as the connector's messages_around answers it.
type settleMsg struct {
	ID      string `json:"id"`
	Pos     string `json:"pos"`
	At      string `json:"at,omitempty"`
	Sender  string `json:"sender"`
	Text    string `json:"text"`
	ReplyTo string `json:"reply_to,omitempty"`
	Mine    bool   `json:"mine,omitempty"`
}

// hub is the hub as the Inbox needs it here: hello (the owner and the model), the default Inbox settings, and the
// Lark connector's messages_around for the recheck, answered from the conversations the test holds.
type hub struct {
	mu      sync.Mutex
	hello   w.Hello
	threads map[string]*convo
	reads   atomic.Int32
	onRead  func(c *convo, anchor string) // when set, sees every messages_around read
}

func (h *hub) Hello(context.Context) (w.Hello, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello, nil
}

func (h *hub) AppCall(_ context.Context, call w.AppCall) (json.RawMessage, error) {
	switch call.Method {
	case w.InboxGroupTool:
		var p struct {
			Call connector.GroupToolCall `json:"call"`
		}
		var args struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(call.Params, &p); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(p.Call.Args, &args)
		h.mu.Lock()
		c, onRead := h.threads[p.Call.Thread], h.onRead
		h.mu.Unlock()
		if c == nil {
			return nil, errors.New("no such thread")
		}
		h.reads.Add(1)
		if onRead != nil {
			onRead(c, args.Message)
		}
		raw, _ := json.Marshal(map[string]any{"messages": c.around()})
		return json.Marshal(map[string]string{"result": string(raw)})
	}
	return json.RawMessage(`{}`), nil
}

func (h *hub) DeviceCall(context.Context, w.DeviceCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (h *hub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (h *hub) NotifyRequest(context.Context, w.NotifyRequest) (w.NotifyResult, error) {
	return w.NotifyResult{}, nil
}
func (h *hub) Broadcast(context.Context, w.Broadcast) {}
func (h *hub) Snapshot(context.Context, w.Snapshot) (w.SnapshotResult, error) {
	return w.SnapshotResult{}, nil
}
func (h *hub) InboxChanged(context.Context, w.InboxChanged) {}
func (h *hub) Tell(string, any) error                       { return nil }

// env is one Inbox under test: its Service, the Postgres database behind it, the hub, the model and the clock.
type env struct {
	t     *testing.T
	svc   *assistant.Service
	st    *repositorystore.Store
	db    *db.DB
	hub   *hub
	model *model
	clock *clock
	convs []*convo
}

// settings are what the test saves in the assistant's settings before the Service starts.
type settings map[string]any

func newEnv(t *testing.T, s settings) *env {
	t.Helper()
	if os.Getenv(dbtest.Env) == "" {
		t.Skip("requires " + dbtest.Env)
	}
	database, _, _ := pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
	st := repositorystore.New(database)
	doc := map[string]any{"machine_id": "server", "timezone": "UTC", "owner_aliases": []string{"Lex", "ＡＢＣ"}}
	for k, v := range s {
		doc[k] = v
	}
	if err := st.PutSetting(t.Context(), "assistant", doc); err != nil {
		t.Fatal(err)
	}
	c := newClock(t)
	m := newModel(t, c)
	key := filepath.Join(t.TempDir(), "api.key")
	if err := os.WriteFile(key, []byte("synthetic-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := &hub{threads: map[string]*convo{}, hello: w.Hello{Owner: ownerName, Locale: "en",
		Models: w.HubModels{AI: aiwire.Config{BaseURL: m.url, APIKeyFile: key, Model: "synthetic-model"}}}}
	e := &env{t: t, st: st, db: database, hub: h, model: m, clock: c}
	e.svc = e.start()
	return e
}

// start is a new Service over the same database: a restarted hub.
func (e *env) start() *assistant.Service {
	var ended atomic.Bool
	e.t.Cleanup(func() { ended.Store(true) })
	svc := assistant.New(assistant.Options{Hub: e.hub, Store: func() assistant.Store { return e.st }, Modules: []modapi.Module{},
		Logf: func(format string, args ...any) {
			if !ended.Load() && os.Getenv("TRIAGEPACE_LOG") != "" {
				e.t.Logf(format, args...)
			}
		}})
	e.t.Cleanup(func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := assistant.NewBusHub(assistant.BusOptions{}).Serve(ctx, svc); !errors.Is(err, context.Canceled) {
			e.t.Errorf("stop the assistant: Serve = %v, want context.Canceled", err)
		}
	})
	return svc
}

// round is one collection round with every conversation's newest state, and the background passes it starts.
func (e *env) round() {
	e.t.Helper()
	e.collect()
	assistant.WaitInbox(e.svc)
}

// collect is a round without waiting for the passes it starts.
func (e *env) collect() {
	e.t.Helper()
	bySource := map[string]*w.InboxSource{}
	var order []string
	for _, c := range e.convs {
		if c.last == 0 {
			continue
		}
		src := bySource[c.source]
		if src == nil {
			src = &w.InboxSource{ID: c.source, Name: c.source, Migrated: c.source == "lark", Group: c.source == "lark",
				Extension: c.source == "plugin"}
			bySource[c.source] = src
			order = append(order, c.source)
		}
		src.Things = append(src.Things, c.thing())
	}
	round := w.InboxRound{Round: "poll"}
	for _, id := range order {
		round.Sources = append(round.Sources, *bySource[id])
	}
	if err := e.svc.InboxCollected(e.t.Context(), round); err != nil {
		e.t.Fatal(err)
	}
}

// item is the stored row of the item conversation c made, from the database.
func (e *env) item(c *convo) assistant.InboxItem {
	e.t.Helper()
	var found *assistant.InboxItem
	if err := e.db.InboxItems(e.t.Context(), time.Time{}, func(raw []byte) error {
		var it assistant.InboxItem
		if err := json.Unmarshal(raw, &it); err != nil {
			return err
		}
		if c.owns(it) {
			found = &it
		}
		return nil
	}); err != nil {
		e.t.Fatal(err)
	}
	if found == nil {
		e.t.Fatalf("no stored item for %s", c.thread)
	}
	return *found
}

func (e *env) stored(c *convo) bool {
	found := false
	_ = e.db.InboxItems(e.t.Context(), time.Time{}, func(raw []byte) error {
		var it assistant.InboxItem
		if json.Unmarshal(raw, &it) == nil && c.owns(it) {
			found = true
		}
		return nil
	})
	return found
}

var token atomic.Int64

// convo is one conversation of a source: a Lark chat (source lark, migrated items), a built-in connector's thread
// (source gh) or a plugin connector's thread (source plugin, triaged before it is admitted).
type convo struct {
	source, thread, kind, title string
	lark                        *w.InboxLark
	rule                        string // the connector's fallback rule tier (extra rule_tier)
	feed, first                 string
	pos, last                   int // the newest message's position, and the newest from someone else (the move)
	lines                       []string
	msgs                        []settleMsg
	at                          time.Time
	preview, sender, replyTo    string
	started                     time.Time
}

func (e *env) larkChat(thread, kind string, group bool) *convo {
	c := &convo{source: "lark", thread: "chat:" + thread, kind: kind, title: "Chat " + thread, feed: thread, pos: 100,
		lark: &w.InboxLark{AccountID: 1, FeedID: thread, IsGroup: group}}
	e.add(c)
	return c
}

func (e *env) thread(source, thread, kind, rule string) *convo {
	c := &convo{source: source, thread: thread, kind: kind, title: "Thread " + thread, rule: rule, pos: 100}
	e.add(c)
	return c
}

func (e *env) add(c *convo) {
	e.convs = append(e.convs, c)
	e.hub.mu.Lock()
	e.hub.threads[c.thread] = c
	e.hub.mu.Unlock()
}

// msgOpt shapes one message.
type msgOpt struct {
	atMe       bool   // the owner is @-ed: Lark's at_me at its position (and the plugin's "（@了我）" note)
	noPosition bool   // with at_me, the connector gives no position
	replyTo    string // the id of the message it quotes
	topic      string // the id of the topic it sits in
	mine       bool   // the owner wrote it
	atAll      bool
}

// say adds a message from sender at at; it returns its token and id.
func (c *convo) say(at time.Time, sender, text string, o msgOpt) (tok, id string) {
	c.pos++
	if c.first == "" {
		c.first, c.started = strconv.Itoa(c.pos), at
	}
	tok = "#k" + strconv.FormatInt(token.Add(1), 10)
	id = fmt.Sprintf("m%s-%d", c.feed+c.thread, c.pos)
	from := sender
	if o.mine {
		from = "我" // i18n-ignore: the connector's own words for the owner
	}
	if o.atMe && !o.noPosition { // a connector that gives no position gives no note either: at_me alone says it
		from += "（@了我）" // i18n-ignore: the connector's own note
	}
	note := "(id=" + id
	if o.replyTo != "" {
		note += ", 回复 " + o.replyTo // i18n-ignore: the connector's own note
	}
	if o.topic != "" {
		note += ", 话题 " + o.topic // i18n-ignore: the connector's own note
	}
	c.lines = append(c.lines, fmt.Sprintf("[%s] %s：%s %s %s)", at.Format("01-02 15:04"), from, text, tok, note))
	c.msgs = append(c.msgs, settleMsg{ID: id, Pos: strconv.Itoa(c.pos), At: at.Format(time.RFC3339), Sender: cmpOr(sender, "Me"),
		Text: text + " " + tok, ReplyTo: o.replyTo, Mine: o.mine})
	if !o.mine { // the owner's own messages are no move of the conversation: the connector hands others'
		c.preview, c.sender, c.replyTo, c.at, c.last = text+" "+tok, sender, id, at, c.pos
	}
	if c.lark != nil {
		if o.atMe {
			c.lark.AtMe, c.lark.MentionPosition = true, strconv.Itoa(c.pos)
			if o.noPosition {
				c.lark.MentionPosition = ""
			}
		}
		c.lark.AtAll = c.lark.AtAll || o.atAll
	}
	return tok, id
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (c *convo) context() string {
	return "Chat " + c.thread + ":\n" + strings.Join(c.lines, "\n")
}

func (c *convo) thing() connector.InboxThing {
	t := connector.InboxThing{Thread: c.thread, Kind: c.kind, Title: c.title, Sender: c.sender, Preview: c.preview,
		Context: c.context(), At: c.at, Last: strconv.Itoa(c.last)}
	switch {
	case c.lark != nil:
		lark := *c.lark
		lark.ReplyTo, lark.StartPosition = c.replyTo, c.first
		raw, _ := json.Marshal(lark)
		t.Extra = &connector.ThingExtra{Source: "lark", Account: "feishu", AccountName: "Lark",
			LegacyID: "lark:" + c.feed + ":" + c.first, Count: 1, StartedAt: c.started, Lark: raw}
	case c.rule != "":
		t.Extra = &connector.ThingExtra{RuleTier: c.rule}
	}
	return t
}

func (c *convo) owns(it assistant.InboxItem) bool {
	if c.lark != nil {
		return it.Lark != nil && it.Lark.FeedID == c.feed && it.DoneAt == nil
	}
	return it.Connector != nil && it.Connector.Thread == c.thread && it.Source == c.source && it.DoneAt == nil
}

// around is the conversation as messages_around answers it: its newest eleven messages.
func (c *convo) around() []settleMsg {
	return c.msgs[max(len(c.msgs)-11, 0):]
}
