package codexdesktop

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/testkit/codexdriver"

	"github.com/nwverse/persona/server/internal/assistantwire"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestSendCodexDesktopRunsTurnInOwningWindow(t *testing.T) {
	home, bus := startFakeCodexBus(t, "thread-a")
	if !CodexDesktopAvailable(home) {
		t.Fatal("the bus socket is not seen")
	}
	driver := NewDriver(idleChats{}, idleChats{}, t.Logf)
	if err := driver.Send(context.Background(), NewSource(home, "thread-a", ""), "hello", nil, false, noImages{}); err != nil {
		t.Fatal(err)
	}
	p := <-bus.turns
	req := p["turnStart"].(map[string]any)["request"].(map[string]any)
	in := req["input"].([]any)[0].(map[string]any)
	if req["threadId"] != "thread-a" || in["type"] != "text" || in["text"] != "hello" || req["clientUserMessageId"] == "" {
		t.Fatalf("turn request = %v", req)
	}
	select {
	case <-bus.asked:
	default:
		t.Fatal("the bus's discovery question was not answered")
	}
}

func TestSendCodexDesktopOpensAThreadTheAppHasNotLoaded(t *testing.T) {
	home, bus := startFakeCodexBus(t, "thread-a")
	bus.later = "thread-new"
	defer func(f func(string) error) { OpenCodexThread = f }(OpenCodexThread)
	var asked string
	OpenCodexThread = func(thread string) error { asked = thread; bus.opened.Store(true); return nil }
	driver := NewDriver(idleChats{}, idleChats{}, t.Logf)
	if err := driver.Send(context.Background(), NewSource(home, "thread-new", ""), "hi", nil, false, noImages{}); err != nil {
		t.Fatal(err)
	}
	if asked != "thread-new" {
		t.Fatalf("opened %q", asked)
	}
	if p := <-bus.turns; p["conversationId"] != "thread-new" {
		t.Fatalf("turn went to %v", p["conversationId"])
	}
}

func TestSendCodexDesktopRefusesThreadTheAppHasNotLoaded(t *testing.T) {
	home, bus := startFakeCodexBus(t, "thread-a")
	defer func(f func(string) error, w time.Duration) {
		OpenCodexThread, CodexDesktopLoadWait = f, w
	}(OpenCodexThread, CodexDesktopLoadWait)
	OpenCodexThread = func(string) error { return nil } // the App never loads it
	CodexDesktopLoadWait = 2 * time.Second
	driver := NewDriver(idleChats{}, idleChats{}, t.Logf)
	err := driver.Send(context.Background(), NewSource(home, "thread-b", ""), "hello", nil, false, noImages{})
	if code, data := refusalOf(t, err); code != "codex_desktop_not_loaded" || data["delivered"] != deliveredNone {
		t.Fatalf("refusal = %s %v", code, data)
	}
	select {
	case p := <-bus.turns:
		t.Fatalf("a turn was started: %v", p)
	default:
	}
}

func TestCodexDesktopAvailableNeedsTheSocket(t *testing.T) {
	noFakeCodexBus(t)
	if CodexDesktopAvailable(t.TempDir()) || CodexDesktopAvailable("") {
		t.Fatal("no App bus here")
	}
}

// A turn running in a thread the App owns stops from the phone in the owning window, as with the App's stop button.
func TestInterruptCodexDesktopStopsTheTurnInTheOwningWindow(t *testing.T) {
	home, bus := startFakeCodexBus(t, "thread-a")
	driver := NewDriver(idleChats{}, idleChats{}, t.Logf)
	if err := driver.InterruptCodexDesktop(context.Background(), NewSource(home, "thread-a", "")); err != nil {
		t.Fatal(err)
	}
	select {
	case p := <-bus.stops:
		if p["conversationId"] != "thread-a" || p["mode"] != "user-stop" {
			t.Fatalf("interrupt request = %v", p)
		}
	default:
		t.Fatal("no interrupt reached the owning window")
	}
}

// A thread no App window has loaded runs no turn there: refused, and not opened in the App to be stopped.
func TestInterruptCodexDesktopRefusesAThreadTheAppHasNotLoaded(t *testing.T) {
	home, bus := startFakeCodexBus(t, "thread-a")
	defer func(f func(string) error) { OpenCodexThread = f }(OpenCodexThread)
	OpenCodexThread = func(thread string) error { t.Errorf("opened %s in the App", thread); return nil }
	driver := NewDriver(idleChats{}, idleChats{}, t.Logf)
	err := driver.InterruptCodexDesktop(context.Background(), NewSource(home, "thread-b", ""))
	if code, _ := refusalOf(t, err); code != "codex_read_only" {
		t.Fatalf("refusal = %s (%v)", code, err)
	}
	select {
	case p := <-bus.stops:
		t.Fatalf("interrupted %v", p)
	default:
	}
}

func refusalOf(t *testing.T, err error) (string, map[string]any) {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("not a refusal: %v", err)
	}
	data := map[string]any{}
	_ = json.Unmarshal(re.Data, &data)
	return re.Code, data
}

type noImages struct{}

func (noImages) PrepareImages(text string, _ []proto.Image) (string, []string, error) {
	return text, nil, nil
}

type testWindow struct {
	later        string
	opened       atomic.Bool
	turns, stops chan map[string]any
	asked        chan bool
}

func startFakeCodexBus(t *testing.T, owned string) (string, *testWindow) {
	home, l := listenFakeCodexBus(t)
	b := &testWindow{turns: make(chan map[string]any, 1), stops: make(chan map[string]any, 1), asked: make(chan bool, 1)}
	codexdriver.ServeBus(t, home, l, codexdriver.Bus{Owned: owned, Turns: b.turns, Stops: b.stops, Asked: b.asked, Holds: func(params map[string]any) bool {
		return params["conversationId"] == owned || b.opened.Load() && params["conversationId"] == b.later
	}})
	return home, b
}

func (noImages) RelayID(ctx context.Context) assistantwire.RelayOnceID { return "" }
