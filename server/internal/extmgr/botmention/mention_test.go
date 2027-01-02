package botmention_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/botmention"
	_ "github.com/nwverse/persona/server/internal/modules/all"
	"github.com/nwverse/persona/server/internal/rpc"
)

func newTestService(mentions func(context.Context, string) []string) *botmention.Service {
	return botmention.NewService(botmention.NewDeps(
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, mentions))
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
			_, handled, err := svc.Call(context.Background(), nil, caller.extension, caller.channel, method,
				json.RawMessage(`{}`), func() bool { return caller.active })
			if !handled || err == nil || !permissionDenied(t, err) {
				t.Fatalf("%s allowed caller %+v (err=%v)", method, caller, err)
			}
		}
	}
	if _, handled, _ := svc.Call(context.Background(), nil, "larkx", "larkx", "other.method", nil, func() bool { return true }); handled {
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
	if _, handled, _ := svc.Call(context.Background(), target, "larkx", "larkx", "other.method", nil, func() bool { return true }); handled {
		t.Fatal("unknown methods must not be handled")
	}
	// Unauthorized callers return before the target is built.
	if _, handled, err := svc.Call(context.Background(), target, "another-connector", "larkx", "feishu_bot_wake",
		json.RawMessage(`{}`), func() bool { return true }); !handled || !permissionDenied(t, err) {
		t.Fatalf("unauthorized caller handled=%v err=%v", handled, err)
	}
	if called {
		t.Fatal("the paired target was resolved before method/authorization checks")
	}
}

// The trust list is the target channel holder's accepts_mentions_from declaration. It is queried only once the
// caller names its own channel, an absent or excluding list fails closed, and an inactive process is refused.
func TestCallUsesTargetChannelMentionsTrustList(t *testing.T) {
	var queried string
	list := []string{"larkx"}
	svc := newTestService(func(_ context.Context, targetChannelID string) []string {
		queried = targetChannelID
		return list
	})

	// The list is queried for the paired bot channel after the self-channel identity matches; an inactive process
	// is then refused.
	_, handled, err := svc.Call(context.Background(), nil, "larkx", "larkx", "feishu_bot_wake",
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
	_, _, err = svc.Call(context.Background(), nil, "larkx", "larkx", "feishu_bot_wake",
		json.RawMessage(`{}`), func() bool { return true })
	if !permissionDenied(t, err) {
		t.Fatalf("an extension absent from accepts_mentions_from was admitted: %v", err)
	}
	if queried != channel.Feishu {
		t.Fatalf("the holder list must still be read for a matching channel, queried=%q", queried)
	}

	// A missing resolver (trimmed composition or a test double) fails closed.
	noList := newTestService(nil)
	_, _, err = noList.Call(context.Background(), nil, "larkx", "larkx", "feishu_bot_wake",
		json.RawMessage(`{}`), func() bool { return true })
	if !permissionDenied(t, err) {
		t.Fatalf("a missing trust resolver must deny, got %v", err)
	}

	// A caller that does not name its own channel is refused before the holder list is read.
	queried = ""
	list = []string{"larkx"}
	_, _, err = svc.Call(context.Background(), nil, "larkx", "other-channel", "feishu_bot_wake",
		json.RawMessage(`{}`), func() bool { return true })
	if !permissionDenied(t, err) {
		t.Fatalf("a channel mismatch must be denied: %v", err)
	}
	if queried != "" {
		t.Fatalf("the holder list must not be read for a mismatched channel, queried=%q", queried)
	}
}

// Empty identities are refused before the holder list is read, and a non-empty caller can never name a
// different channel contribution.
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
		_, handled, err := svc.Call(context.Background(), nil, c.ext, c.channel, "feishu_bot_wake",
			json.RawMessage(`{}`), func() bool { return true })
		if !handled || !permissionDenied(t, err) {
			t.Fatalf("identity %q/%q must be denied: handled=%v err=%v", c.ext, c.channel, handled, err)
		}
	}
	if called {
		t.Fatal("the holder trust list was read for an empty or mismatched identity")
	}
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
