package botmention_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/botmention"
	"github.com/nwverse/persona/server/internal/i18n"
	_ "github.com/nwverse/persona/server/internal/modules/all"
	"github.com/nwverse/persona/server/internal/rpc"
)

func newTestService(mentions func(context.Context, string) []string) *botmention.Service {
	return botmention.NewService(botmention.NewDeps(
		time.Now, func(string, ...any) {}, nil, nil, nil, nil, nil, nil, nil, func() int { return 1 << 20 }, nil, mentions))
}

// contributes is an installed manifest's channels with these ids.
func contributes(ids ...string) []channel.Item {
	items := make([]channel.Item, 0, len(ids))
	for _, id := range ids {
		items = append(items, channel.Item{ID: id, Name: id, Kind: channel.KindIM})
	}
	return items
}

func permissionDenied(t *testing.T, err error) bool {
	t.Helper()
	var rpcErr *rpc.Error
	return errors.As(err, &rpcErr) && rpcErr.Code == extension.CodePermissionDenied
}

func TestCallRequiresRegisteredConnectorAndActiveProcess(t *testing.T) {
	svc := newTestService(func(context.Context, string) []string { return []string{"larkx"} })
	for _, caller := range []struct {
		extension, channel string
		active             bool
	}{
		{"another-connector", "larkx", true},
		{"larkx", "another-channel", true},
		{"larkx", "larkx", false},
	} {
		for _, method := range []string{"feishu_bot_identity", "feishu_bot_wake"} {
			_, handled, err := svc.Call(context.Background(), nil, caller.extension, contributes("larkx"), caller.channel, method,
				json.RawMessage(`{}`), func() bool { return caller.active })
			if !handled || err == nil || !permissionDenied(t, err) {
				t.Fatalf("%s allowed caller %+v (err=%v)", method, caller, err)
			}
		}
	}
	if _, handled, _ := svc.Call(context.Background(), nil, "larkx", contributes("larkx"), "larkx", "other.method", nil, func() bool { return true }); handled {
		t.Fatal("unknown methods must not be handled")
	}
}

func TestCallDoesNotResolveTargetBeforeAuthorization(t *testing.T) {
	svc := newTestService(func(context.Context, string) []string { return []string{"larkx"} })
	called := false
	target := func() botport.MentionTarget {
		called = true
		return nil
	}
	// Unknown methods return before the target is built.
	if _, handled, _ := svc.Call(context.Background(), target, "larkx", contributes("larkx"), "larkx", "other.method", nil, func() bool { return true }); handled {
		t.Fatal("unknown methods must not be handled")
	}
	// Unauthorized callers return before the target is built.
	if _, handled, err := svc.Call(context.Background(), target, "another-connector", contributes("larkx"), "larkx", "feishu_bot_wake",
		json.RawMessage(`{}`), func() bool { return true }); !handled || !permissionDenied(t, err) {
		t.Fatalf("unauthorized caller handled=%v err=%v", handled, err)
	}
	if called {
		t.Fatal("the paired target was resolved before method/authorization checks")
	}
}

// The trust list is the target channel holder's accepts_mentions_from declaration. It is queried only once the
// caller names a channel it contributes, an absent or excluding list fails closed, and an inactive process is refused.
func TestCallUsesTargetChannelMentionsTrustList(t *testing.T) {
	var queried string
	list := []string{"larkx"}
	svc := newTestService(func(_ context.Context, targetChannelID string) []string {
		queried = targetChannelID
		return list
	})

	// The list is queried for the paired bot channel once the source channel is the caller's own; an inactive process
	// is then refused.
	_, handled, err := svc.Call(context.Background(), nil, "larkx", contributes("larkx"), "larkx", "feishu_bot_wake",
		json.RawMessage(`{}`), func() bool { return false })
	if !handled || !permissionDenied(t, err) {
		t.Fatalf("an inactive process must be denied: handled=%v err=%v", handled, err)
	}
	if queried != channel.Feishu {
		t.Fatalf("trust list queried for channel %q, want %q", queried, channel.Feishu)
	}

	// An extension absent from the list is denied even when its process is active.
	queried = ""
	list = []string{"other"}
	_, _, err = svc.Call(context.Background(), nil, "larkx", contributes("larkx"), "larkx", "feishu_bot_wake",
		json.RawMessage(`{}`), func() bool { return true })
	if !permissionDenied(t, err) {
		t.Fatalf("an extension absent from accepts_mentions_from was admitted: %v", err)
	}
	if queried != channel.Feishu {
		t.Fatalf("the holder list must still be read for a matching channel, queried=%q", queried)
	}

	// A missing resolver (trimmed composition or a test double) fails closed.
	noList := newTestService(nil)
	_, _, err = noList.Call(context.Background(), nil, "larkx", contributes("larkx"), "larkx", "feishu_bot_wake",
		json.RawMessage(`{}`), func() bool { return true })
	if !permissionDenied(t, err) {
		t.Fatalf("a missing trust resolver must deny, got %v", err)
	}

	// A caller that names a channel it does not contribute is refused before the holder list is read.
	queried = ""
	list = []string{"larkx"}
	_, _, err = svc.Call(context.Background(), nil, "larkx", contributes("larkx"), "other-channel", "feishu_bot_wake",
		json.RawMessage(`{}`), func() bool { return true })
	if !permissionDenied(t, err) {
		t.Fatalf("a channel the caller does not contribute must be denied: %v", err)
	}
	if queried != "" {
		t.Fatalf("the holder list must not be read for a forged channel, queried=%q", queried)
	}
}

// Empty identities are refused before the holder list is read.
func TestCallRejectsEmptyIdentities(t *testing.T) {
	called := false
	svc := newTestService(func(context.Context, string) []string {
		called = true
		return []string{"larkx"}
	})
	for _, c := range []struct{ ext, channel string }{
		{"", ""},
		{"", "larkx"},
		{"larkx", ""},
	} {
		_, handled, err := svc.Call(context.Background(), nil, c.ext, contributes("larkx"), c.channel, "feishu_bot_wake",
			json.RawMessage(`{}`), func() bool { return true })
		if !handled || !permissionDenied(t, err) {
			t.Fatalf("identity %q/%q must be denied: handled=%v err=%v", c.ext, c.channel, handled, err)
		}
	}
	if called {
		t.Fatal("the holder trust list was read for an empty or mismatched identity")
	}
}

// The trust list names extensions, so the channel a trusted extension speaks for may have any id, as long as that
// extension contributes it. Nobody can borrow another extension's channel, or turn a channel id that looks like a
// trusted extension into trust.
func TestCallAcceptsAnyChannelTheTrustedExtensionContributes(t *testing.T) {
	for _, tc := range []struct {
		name      string
		extension string
		own       []channel.Item
		channel   string
		allowed   bool
	}{
		{"same id", "example", contributes("example"), "example", true},
		{"different id", "example", contributes("examplechat"), "examplechat", true},
		{"second of two", "example", contributes("examplechat", "exampledesk"), "exampledesk", true},
		{"forged channel", "example", contributes("examplechat"), "otherchat", false},
		{"own extension id is no channel of it", "example", contributes("examplechat"), "example", false},
		{"no channel contributed", "example", nil, "example", false},
		{"nameless contribution", "example", contributes(""), "", false},
		{"untrusted extension with its own channel", "stranger", contributes("strangerchat"), "strangerchat", false},
		{"untrusted extension with a trusted-looking channel", "stranger", contributes("example"), "example", false},
		{"untrusted extension naming another's channel", "stranger", contributes("strangerchat"), "examplechat", false},
		{"no extension", "", contributes("examplechat"), "examplechat", false},
	} {
		for _, method := range []string{"feishu_bot_identity", "feishu_bot_wake"} {
			t.Run(tc.name+"/"+method, func(t *testing.T) {
				svc := newTestService(func(context.Context, string) []string { return []string{"example"} })
				// The process check is the last gate, so reaching it is what authorization allows.
				reached := false
				_, handled, err := svc.Call(context.Background(), nil, tc.extension, tc.own, tc.channel, method,
					json.RawMessage(`{}`), func() bool { reached = true; return false })
				if !handled || !permissionDenied(t, err) {
					t.Fatalf("an inactive process must be denied: handled=%v err=%v", handled, err)
				}
				if reached != tc.allowed {
					t.Fatalf("authorized = %v, want %v", reached, tc.allowed)
				}
			})
		}
	}
}

// For any caller, contributions, named channel, trust list and process state, the paired bot is reached exactly when
// the named channel is the caller's own, the caller is on the list and its process is running.
func TestCallAuthorizationProperty(t *testing.T) {
	ids := rapid.SampledFrom([]string{"", "example", "examplechat", "stranger", "strangerchat", "Example", " example"})
	rapid.Check(t, func(rt *rapid.T) {
		caller, named := ids.Draw(rt, "caller"), ids.Draw(rt, "named")
		own, trusted := rapid.SliceOfN(ids, 0, 4).Draw(rt, "own"), rapid.SliceOfN(ids, 0, 4).Draw(rt, "trusted")
		running := rapid.Bool().Draw(rt, "running")
		resolved := false
		_, handled, err := newTestService(func(context.Context, string) []string { return trusted }).Call(
			context.Background(), func() botport.MentionTarget { resolved = true; return nil },
			caller, contributes(own...), named, "feishu_bot_wake", json.RawMessage(`{}`), func() bool { return running })
		want := caller != "" && named != "" && slices.Contains(own, named) && slices.Contains(trusted, caller) && running
		if !handled || permissionDenied(t, err) == want {
			rt.Fatalf("handled=%v err=%v, want authorized=%v", handled, err, want)
		}
		// Without the Lark module there is no paired bot to resolve.
		if resolved != (want && botport.InBuild()) {
			rt.Fatalf("paired target resolved=%v, want authorized=%v", resolved, want)
		}
	})
}

func TestMentionsInitIsRaceSafeAndShared(t *testing.T) {
	svc := newTestService(nil)
	const goroutines = 32
	results := make([]botport.Mentions, goroutines)
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := range goroutines {
		go func(i int) {
			defer wg.Done()
			results[i] = svc.Mentions()
		}(i)
	}
	wg.Wait()
	// The composition root is excluded by persona_core_only / persona_without_lark, where the
	// port is intentionally absent; the lazy init must then stay nil across goroutines.
	if !botport.InBuild() {
		for i, m := range results {
			if m != nil {
				t.Fatalf("goroutine %d got a service without the Lark module in the build", i)
			}
		}
		return
	}
	var first botport.Mentions
	for i, m := range results {
		if m == nil {
			t.Fatal("the lark composition root should provide the mention service")
		}
		if first == nil {
			first = m
		} else if m != first {
			t.Fatalf("goroutine %d received a different service instance", i)
		}
	}
}

// The trusted name comes from the installed manifest; a missing or blank host name falls back
// to the extension id and a nil resolver never panics.
func TestResolveSourceName(t *testing.T) {
	named := func(id string, _ i18n.Lang) string { return " " + id + " Display " }
	for _, tc := range []struct {
		name func(string, i18n.Lang) string
		want string
	}{
		{named, "larkx Display"},
		{func(string, i18n.Lang) string { return "" }, "larkx"},
		{nil, "larkx"},
	} {
		if got := botmention.ResolveSourceName(tc.name, i18n.ZhHans, "larkx"); got != tc.want {
			t.Errorf("ResolveSourceName = %q, want %q", got, tc.want)
		}
	}
}

func TestTargetCarriesHostSourceName(t *testing.T) {
	base := botmention.NewTarget(nil, "ou_1", "oc_1", time.Time{}, nil, nil)
	if base.SourceName() != "" {
		t.Fatalf("default source name = %q", base.SourceName())
	}
	named := base.WithSourceName("Lark")
	if named.SourceName() != "Lark" || base.SourceName() != "" {
		t.Fatalf("WithSourceName must return a copy: base=%q named=%q", base.SourceName(), named.SourceName())
	}
}

// fakeWakeClient satisfies the mention algorithm's client subset while leaving the rest of
// botport.Client's interface nil; the handoff deps never call those methods.
type fakeWakeClient struct {
	botport.Client
}

func (c *fakeWakeClient) AppID() string { return "cli_test" }

func validWakeParams(t *testing.T) json.RawMessage {
	t.Helper()
	return json.RawMessage(`{"wake":{"app_id":"cli_test","open_chat_id":"oc_ask",` +
		`"larkx_message_id":"7400000000000000001","larkx_chat_id":"7200000000000000001",` +
		`"question":"check","invite_status":"joined","invited":true,"create_time_ms":` +
		strconv.FormatInt(time.Now().UnixMilli(), 10) + `}}`)
}

// The authorized call resolves the name from the installed manifest dep and the assistant
// handoff carries that trusted value (the request cannot set it).
func TestCallResolvesSourceNameIntoAssistantWake(t *testing.T) {
	if !botport.InBuild() {
		t.Skip("the lark composition root is absent in this build")
	}
	nameCalls := 0
	var delivered assistantwire.FeishuMessage
	svc := botmention.NewService(botmention.NewDeps(
		time.Now, func(string, ...any) {},
		func(botport.Client) (string, string) { return "ou_bot", "Bot" },
		func() botport.OwnerTokenGrants { return nil },
		func(context.Context, string, string, string, map[string]any) {},
		func() i18n.Lang { return i18n.En },
		func(botport.Client, string, time.Time, string, string) bool { return true },
		func(botport.Client, botcard.MessageEvent, bool) bool { return true },
		func(method string, params any, _ time.Time) error {
			if m, ok := params.(assistantwire.FeishuMessage); ok {
				delivered = m
			}
			return nil
		},
		func() int { return 1 << 20 },
		func(string, i18n.Lang) string { nameCalls++; return "Host Extension" },
		func(context.Context, string) []string { return []string{"larkx"} },
	))
	client := &fakeWakeClient{}
	target := func() botport.MentionTarget {
		return botmention.NewTarget(client, "ou_me", "oc_p2p", time.Now(),
			func(string) bool { return false }, func(string) bool { return false })
	}
	_, handled, err := svc.Call(context.Background(), target, "larkx", contributes("larkx"), "larkx", "feishu_bot_wake", validWakeParams(t), func() bool { return true })
	if err != nil || !handled {
		t.Fatalf("Call handled=%v err=%v", handled, err)
	}
	if nameCalls != 1 {
		t.Fatalf("ExtensionName calls = %d, want 1", nameCalls)
	}
	if delivered.Wake == nil {
		t.Fatal("assistant handoff carried no wake")
	}
	if got := delivered.Wake.SourceName; got != "Host Extension" {
		t.Fatalf("delivered SourceName = %q, want Host Extension", got)
	}
	if got := delivered.Wake.SourceChatID; got != "7200000000000000001" {
		t.Fatalf("delivered SourceChatID = %q", got)
	}
}

// An unauthorized caller or a nil target never reaches the manifest lookup.
func TestCallSkipsSourceNameWithoutAuthorizationOrTarget(t *testing.T) {
	nameCalls := 0
	svc := botmention.NewService(botmention.NewDeps(
		time.Now, func(string, ...any) {},
		func(botport.Client) (string, string) { return "ou_bot", "Bot" },
		func() botport.OwnerTokenGrants { return nil },
		nil, nil, nil, nil, nil,
		func() int { return 1 << 20 },
		func(string, i18n.Lang) string { nameCalls++; return "Host Extension" },
		func(context.Context, string) []string { return []string{"larkx"} },
	))
	client := &fakeWakeClient{}
	authorizedTarget := func() botport.MentionTarget {
		return botmention.NewTarget(client, "ou_me", "oc_p2p", time.Now(),
			func(string) bool { return false }, func(string) bool { return false })
	}
	// Unauthorized extension: auth rejects before the target or name resolution.
	if _, handled, err := svc.Call(context.Background(), authorizedTarget, "another-connector", contributes("larkx"), "larkx", "feishu_bot_wake",
		validWakeParams(t), func() bool { return true }); !handled || err == nil {
		t.Fatalf("unauthorized caller handled=%v err=%v", handled, err)
	}
	if nameCalls != 0 {
		t.Fatalf("ExtensionName called %d times for unauthorized caller", nameCalls)
	}
	// Authorized but the paired target is nil: no name lookup either.
	if _, handled, err := svc.Call(context.Background(), func() botport.MentionTarget { return nil }, "larkx", contributes("larkx"), "larkx",
		"feishu_bot_wake", json.RawMessage(`not-json`), func() bool { return true }); !handled {
		t.Fatalf("nil target call handled=%v err=%v", handled, err)
	}
	if nameCalls != 0 {
		t.Fatalf("ExtensionName called %d times for nil target", nameCalls)
	}
}
