//go:build !persona_without_lark && !persona_core_only

package syncsucc_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistant/conversation/channels"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr/botguard"
	"github.com/nwverse/persona/server/internal/extmgr/syncsucc"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Exercise the admission queue and delivery commit with synthetic answers and
// a command that observes the topic without starting a conversation.
type transferHost struct {
	channels.Host
	channelpace.RoutePort
	t     *testing.T
	store *botStore
	book  *channels.Book
	main  string
}

func (h *transferHost) ChannelStore() channels.Store            { return h.store }
func (h *transferHost) Logf(format string, args ...any)         { h.t.Logf(format, args...) }
func (h *transferHost) RunCtx() context.Context                 { return h.t.Context() }
func (*transferHost) BotLang(context.Context) i18n.Lang         { return i18n.En }
func (*transferHost) LegacyRuns(context.Context) []*channel.Run { return nil }
func (*transferHost) DefaultTags() channels.Tags                { return nil }
func (*transferHost) Canonical(machine string) string           { return machine }
func (*transferHost) RepliesChanged()                           {}
func (*transferHost) Watch(*channels.Turn)                      {}
func (*transferHost) Follow(turn *channels.Turn, _ []channels.Folded) {
	turn.Watch()
	release, _ := turn.HoldProgress()
	defer release()
	turn.Answered(&channel.Result{}, time.Now())
}
func (*transferHost) AdmittedChannel(context.Context, string) (channel.View, error) {
	return channel.View{ID: channel.Feishu, Kind: channel.KindIM, Capabilities: channel.Capabilities{Threads: true}}, nil
}
func (h *transferHost) MainTarget(context.Context) (channelpace.Target, error) {
	return channelpace.NewTarget("m", "", "", proto.Session{SessionID: h.main}, true, false), nil
}
func (h *transferHost) Execute(ctx context.Context, r channelpace.Binding, d *channels.Delivery) (*channel.Run, error) {
	m, _, err := d.Message()
	if err != nil || !r.IsThread() {
		h.t.Fatalf("unrouted message %+v: %v", m, err)
	}
	view, _ := h.AdmittedChannel(ctx, r.Channel())
	session := "session-" + m.ChatID
	switch m.Text {
	case "/help":
		return nil, nil
	case "/new":
		next, err := h.book.Route(ctx, r, d, channel.Target{Kind: channel.TargetNew})
		if err != nil || next.FollowsMain() || next.Generation() != r.Generation()+1 {
			h.t.Fatalf("reset kept the old route: %+v %v", next, err)
		}
		return nil, nil
	case "reply":
		if !r.FollowsMain() {
			h.t.Fatal("summary reply lost its dynamic main target")
		}
		target, err := channelpace.Route(ctx, h, r, view, m)
		if err != nil || !target.Main() || target.Session().SessionID != h.main {
			h.t.Fatalf("summary reply went to %+v: %v", target, err)
		}
		session = h.main
	}
	run := &channel.Run{ID: m.ID, Channel: r.Channel(), MachineID: "m", SessionID: session, ReplyTo: m.ID, Ext: m.PluginRunExt(view), Started: time.Now().UTC()}
	turn, err := json.Marshal(map[string]any{"run": run})
	if err != nil {
		h.t.Fatal(err)
	}
	return run, h.book.PinTurn(ctx, r, d, turn, time.Time{})
}

func TestBotTransferChatRoutesPostgres(t *testing.T) {
	st := successorStore(t)
	ctx := t.Context()
	var cfg map[string]any
	if err := json.Unmarshal([]byte(groupBot), &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["topic_chats"] = []map[string]string{{"chat_id": "oc_group", "todo_mode": "answer_only"}}
	if err := st.PutSetting(ctx, "bots.feishu", cfg); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	current := assistantwire.ChatTarget{Kind: assistantwire.ChatPersona, MachineID: "m", SessionID: "selected"}
	digest := map[string]any{"target": assistantwire.ChatTarget{Kind: assistantwire.ChatMain}, "title": "Digest", "at": at}
	if err := st.PutSetting(ctx, "bots.feishu.state", map[string]any{
		"current": current,
		"threads": map[string]any{"digest": digest, "reset": digest, "undated": map[string]any{"target": current}},
		"topics":  map[string]any{"oc_group/topic": map[string]any{"message_id": "root", "fallbacks": []string{"previous"}, "at": at}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, "channels", map[string]any{channel.Feishu: map[string]any{"thread_mode": channel.ThreadModePerChatAndTopic}}); err != nil {
		t.Fatal(err)
	}
	switchTo := func(owner capabilitywire.Owner) int64 {
		t.Helper()
		before := st.hand(t)
		changeBot(t, st.DB, func(string) {})
		got := st.hand(t)
		if got.Owner != owner || got.Generation != before.Generation+1 {
			t.Fatalf("tenure changed from %+v to %+v", before, got)
		}
		return got.Generation
	}
	gen := switchTo(capabilitywire.OwnerExtension)
	host := &transferHost{t: t, store: st, main: "first"}
	host.book = channels.New(host, time.Now)
	owner := true
	for _, m := range []channel.Message{
		{ID: "g", ChatKind: channel.ChatKindGroup, ChatID: "oc_group", Text: "hello"},
		{ID: "d", ChatKind: channel.ChatKindDirect, ChatID: "oc_owner", Text: "hello"},
		{ID: "help", ChatKind: channel.ChatKindTopic, ChatID: "oc_group", TopicID: "topic", Text: "/help"},
		{ID: "r1", ChatKind: channel.ChatKindDirect, ChatID: "oc_owner", ReplyTo: "digest", Text: "reply"},
		{ID: "r2", ChatKind: channel.ChatKindDirect, ChatID: "oc_owner", ReplyTo: "digest", Text: "reply"},
		{ID: "new", ChatKind: channel.ChatKindDirect, ChatID: "oc_owner", ReplyTo: "reset", Text: "/new"},
	} {
		m.Owner = &owner
		admission, err := host.book.Admit(ctx, channel.Feishu, m, "", gen)
		if err != nil || admission == nil {
			t.Fatalf("admission %s: %v", m.ID, err)
		}
		admission.Deliver()
		host.main = "next-" + m.ID
	}
	switchTo(capabilitywire.OwnerBuiltin)
	var native struct {
		Current assistantwire.ChatTarget
		Threads map[string]struct {
			Target assistantwire.ChatTarget
			Title  string
			At     time.Time
		}
		Topics map[string]struct {
			MessageID string `json:"message_id"`
			Fallbacks []string
		}
	}
	if _, err := st.Setting(ctx, "bots.feishu.state", &native); err != nil {
		t.Fatal(err)
	}
	summary, legacy, anchor := native.Threads["digest"], native.Threads["undated"], native.Topics["oc_group/topic"]
	if _, reset := native.Threads["reset"]; reset || native.Current != current || summary.Target.Kind != assistantwire.ChatMain ||
		summary.Title != "Digest" || !summary.At.Equal(at) || legacy.Target != current || legacy.At.Before(at) {
		t.Fatalf("wrong private routing: %+v", native)
	}
	if anchor.MessageID != "root" || !slices.Equal(anchor.Fallbacks, []string{"previous"}) {
		t.Fatalf("command changed the dormant anchor: %+v", anchor)
	}
	switchTo(capabilitywire.OwnerExtension)
	var prefs map[string]struct {
		Topics  *assistantwire.ChannelTopics `json:"thread_topics"`
		Threads map[string]*assistantwire.ChannelThreadBinding
	}
	if _, err := st.Setting(ctx, "channels", &prefs); err != nil {
		t.Fatal(err)
	}
	p := prefs[channel.Feishu]
	for key, session := range map[string]string{channelroute.GroupKey("oc_group"): "session-oc_group", channelroute.DirectKey("oc_owner"): "session-oc_owner", "undated": "selected"} {
		if row := p.Threads[key]; row == nil || string(row.SessionID) != session || !channelroute.BindingActive(*row, time.Now(), channelroute.ThreadsKeepFor) {
			t.Fatalf("lost live route %q: %+v", key, row)
		}
	}
	if !p.Topics.Entities[p.Topics.Aliases["digest"]].Binding.Main || len(p.Topics.Aliases) != 4 {
		t.Fatalf("unexpected routes after second takeover: %+v", p.Topics)
	}
	var shared struct {
		Anchors channel.Anchors `json:"channel_anchor"`
	}
	if _, err := st.Setting(ctx, "channels.state", &shared); err != nil {
		t.Fatal(err)
	}
	for chat, root := range map[string]string{"oc_group": "g", "oc_owner": "d"} {
		a, ok := shared.Anchors.Lookup("m", "session-"+chat)
		if !ok || a.ReplyTo != root || string(a.ChatID) != chat || a.Private != (chat == "oc_owner") {
			t.Errorf("lost chat reply position for %q: %+v", chat, a)
		}
	}
	switchTo(capabilitywire.OwnerBuiltin)
}

// Exercise the actual PostgreSQL commit. A failed test or a graceful rollback in
// the helper must never count as an abrupt exit at the requested boundary.
func TestBotTransferCrash(t *testing.T) {
	if stop := os.Getenv("BOT_TRANSFER_STOP"); stop != "" {
		var url string
		if err := json.NewDecoder(os.Stdin).Decode(&url); err != nil {
			t.Fatal(err)
		}
		st, err := db.Open(t.Context(), url, db.ManagerSet)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		changeBot(t, st, func(at string) {
			if stop != at {
				return
			}
			p, err := os.FindProcess(os.Getpid())
			if err != nil {
				t.Fatal(err)
			}
			os.Stdout.WriteString("reached " + at + "\n")
			if err = p.Kill(); err != nil {
				t.Fatal(err)
			}
		})
		t.Fatal("missed crash point")
	}
	st := successorStore(t)
	if err := st.PutSetting(t.Context(), "bots.feishu.state", json.RawMessage(`{"current":{"kind":"main"},"seen":["once"],"cards":{"old":{}}}`)); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"transfer", "return"} {
		for _, stop := range []string{"before", "locked", "converted", "written", "committed"} {
			t.Run(dir+"/"+stop, func(t *testing.T) {
				held := st.hand(t)
				cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestBotTransferCrash$")
				cmd.Env = []string{"BOT_TRANSFER_STOP=" + stop, "PERSONA_LOCAL_NODE=0", "HOME=" + t.TempDir()}
				url, _ := json.Marshal(st.url)
				cmd.Stdin = strings.NewReader(string(url))
				out, err := cmd.CombinedOutput()
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != -1 || !strings.Contains(string(out), "reached "+stop) {
					t.Fatalf("helper at %s: %v %s", stop, err, out)
				}
				got := st.hand(t)
				if stop == "committed" {
					if got.Owner == held.Owner || got.Generation != held.Generation+1 {
						t.Fatalf("owner did not change once: %v", got)
					}
				} else if got != held {
					t.Fatalf("partial commit: %v -> %v", held, got)
				}
				var shared struct {
					Seen map[string][]string
					Asks []any
				}
				var native struct {
					Seen  []string
					Cards map[string]any
				}
				var prefs map[string]struct{ Target json.RawMessage }
				for key, dst := range map[string]any{"channels.state": &shared, "channels": &prefs, "bots.feishu.state": &native} {
					if _, err := st.Setting(t.Context(), key, dst); err != nil {
						t.Fatal(err)
					}
				}
				assigned := got.Owner == capabilitywire.OwnerExtension
				if assigned != (got.Extension == "lark") || assigned != (len(prefs["feishu"].Target) > 0) || assigned != slices.Equal(shared.Seen["feishu"], []string{"once"}) || !slices.Equal(native.Seen, []string{"once"}) {
					t.Fatalf("torn owner and chat: %v %+v %+v", got, shared, native)
				}
				if (dir == "transfer" && stop != "committed") != (len(native.Cards) > 0) {
					t.Fatal("wrong card generation")
				}
			})
			if t.Failed() {
				return
			}
		}
	}
}

func changeBot(t *testing.T, st *db.DB, cut func(string)) {
	ctx := t.Context()
	rule := syncsucc.NewRule(capabilitywire.SuccessorDecl{
		Capability:     "lark.bot",
		Point:          "channel",
		ExtensionID:    "lark",
		ContributionID: channel.Feishu,
	})
	held, err := st.CapabilityTenure(ctx, "lark.bot")
	if err != nil {
		t.Fatal(err)
	}
	to := capabilitywire.OwnerExtension
	if held.Owner == to {
		to = capabilitywire.OwnerBuiltin
	}
	_, _, convert, err := botport.PrepareTransfer(ctx, nil, func(context.Context) (string, error) { return "lark", nil })
	if err != nil {
		t.Fatal(err)
	}
	plan := func(raw map[string]json.RawMessage, owner capabilitywire.Owner, next func() (int64, error)) (map[string]any, error) {
		values, err := convert(raw, owner, next)
		if err == nil {
			cut("converted")
		}
		return values, err
	}
	cut("before")
	_, err = rule.Switch(ctx, st, "channel", held, to, func(tx pgx.Tx) error {
		cut("locked")
		if err := botguard.Move(ctx, st, plan, to, "cli_example")(tx); err != nil {
			return err
		}
		cut("written")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cut("committed")
}
