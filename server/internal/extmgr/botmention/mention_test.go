package botmention_test

import (
	"encoding/json"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/extmgr/botmention"
	_ "github.com/nwverse/persona/server/internal/modules/all"
)

func newTestService() *botmention.Service {
	return botmention.NewService(botmention.NewDeps(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil))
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
