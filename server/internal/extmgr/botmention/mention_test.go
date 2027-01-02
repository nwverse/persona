package botmention_test

import (
	"context"
	"encoding/json"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/extmgr/botmention"
	"github.com/nwverse/persona/server/internal/i18n"
	_ "github.com/nwverse/persona/server/internal/modules/all"
)

func newTestService() *botmention.Service {
	return botmention.NewService(botmention.NewDeps(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil))
}

func TestCallRequiresRegisteredConnectorAndActiveProcess(t *testing.T) {
	svc := newTestService()
	for _, caller := range []struct {
		extension, channel string
		active             bool
	}{
		{"another-connector", "larkx", true},
		{"larkx", "another-channel", true},
		{"larkx", "larkx", false},
	} {
		for _, method := range []string{"feishu_bot_identity", "feishu_bot_wake"} {
			_, handled, err := svc.Call(nil, caller.extension, caller.channel, method,
				json.RawMessage(`{}`), func() bool { return caller.active })
			if !handled || err == nil {
				t.Fatalf("%s allowed caller %+v", method, caller)
			}
		}
	}
	if _, handled, _ := svc.Call(nil, "larkx", "larkx", "other.method", nil, func() bool { return true }); handled {
		t.Fatal("unknown methods must not be handled")
	}
}

func TestCallDoesNotResolveTargetBeforeAuthorization(t *testing.T) {
	svc := newTestService()
	called := false
	target := func() botport.MentionTarget {
		called = true
		return nil
	}
	// Unknown methods return before the target is built.
	if _, handled, _ := svc.Call(target, "larkx", "larkx", "other.method", nil, func() bool { return true }); handled {
		t.Fatal("unknown methods must not be handled")
	}
	// Unauthorized wake callers return before the target is built.
	if _, handled, err := svc.Call(target, "another-connector", "larkx", "feishu_bot_wake",
		json.RawMessage(`{}`), func() bool { return true }); !handled || err == nil {
		t.Fatalf("unauthorized caller handled=%v err=%v", handled, err)
	}
	if called {
		t.Fatal("the paired target was resolved before method/authorization checks")
	}
}

func TestMentionsInitIsRaceSafeAndShared(t *testing.T) {
	svc := newTestService()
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
	))
	client := &fakeWakeClient{}
	target := func() botport.MentionTarget {
		return botmention.NewTarget(client, "ou_me", "oc_p2p", time.Now(),
			func(string) bool { return false }, func(string) bool { return false })
	}
	_, handled, err := svc.Call(target, "larkx", "larkx", "feishu_bot_wake", validWakeParams(t), func() bool { return true })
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
	))
	client := &fakeWakeClient{}
	authorizedTarget := func() botport.MentionTarget {
		return botmention.NewTarget(client, "ou_me", "oc_p2p", time.Now(),
			func(string) bool { return false }, func(string) bool { return false })
	}
	// Unauthorized extension: auth rejects before the target or name resolution.
	if _, handled, err := svc.Call(authorizedTarget, "another-connector", "larkx", "feishu_bot_wake",
		validWakeParams(t), func() bool { return true }); !handled || err == nil {
		t.Fatalf("unauthorized caller handled=%v err=%v", handled, err)
	}
	if nameCalls != 0 {
		t.Fatalf("ExtensionName called %d times for unauthorized caller", nameCalls)
	}
	// Authorized but the paired target is nil: no name lookup either.
	if _, handled, err := svc.Call(func() botport.MentionTarget { return nil }, "larkx", "larkx",
		"feishu_bot_wake", json.RawMessage(`not-json`), func() bool { return true }); !handled {
		t.Fatalf("nil target call handled=%v err=%v", handled, err)
	}
	if nameCalls != 0 {
		t.Fatalf("ExtensionName called %d times for nil target", nameCalls)
	}
}
