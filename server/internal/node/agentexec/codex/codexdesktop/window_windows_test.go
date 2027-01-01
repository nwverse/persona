package codexdesktop

import (
	"context"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/testkit/codexdriver"
)

func TestCodexDesktopAvailableNeedsThePipeAndTheAppsHome(t *testing.T) {
	home, _ := startFakeCodexBus(t, "thread-a")
	if !CodexDesktopAvailable(home) {
		t.Fatal("the App's home is not seen")
	}
	if CodexDesktopAvailable(t.TempDir()) {
		t.Fatal("a home without the App's state is the App's")
	}
	noFakeCodexBus(t)
	if CodexDesktopAvailable(home) {
		t.Fatal("no bus, yet the App is seen")
	}
}

// A thread the App has not loaded: the App is asked to open it; once the open fails (no codex:// handler), nothing
// is waited for and nothing is sent.
func TestSendCodexDesktopRefusesAtOnceWhenTheLinkCannotOpen(t *testing.T) {
	home, bus := startFakeCodexBus(t, "thread-a")
	defer func(f func(string) error) { OpenCodexThread = f }(OpenCodexThread)
	OpenCodexThread = func(string) error { return fmt.Errorf("codex:// is not registered") }
	driver := NewDriver(idleChats{}, idleChats{}, t.Logf)
	start := time.Now()
	err := driver.Send(context.Background(), NewSource(home, "thread-b", ""), "hello", nil, false, noImages{})
	if code, data := refusalOf(t, err); code != "codex_desktop_not_loaded" || data["delivered"] != deliveredNone {
		t.Fatalf("refusal = %s %v", code, data)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("waited %s for an App that was never asked", time.Since(start))
	}
	select {
	case p := <-bus.turns:
		t.Fatalf("a turn was started: %v", p)
	default:
	}
}

func resetCodexPipeSeen() { CodexPipeUp = new(PipeProbe).Up }
func useCodexPipe(t *testing.T, name string) {
	t.Helper()
	old, open := CodexPipeName, OpenCodexThread
	CodexPipeName = func() string { return name }
	OpenCodexThread = func(string) error { return fmt.Errorf("tests do not open codex:// links") }
	resetCodexPipeSeen()
	t.Cleanup(func() { CodexPipeName, OpenCodexThread = old, open; resetCodexPipeSeen() })
}

func listenFakeCodexBus(t *testing.T) (string, net.Listener) {
	return codexdriver.ListenBus(t, useCodexPipe)
}

// noFakeCodexBus: the App bus is a pipe nobody serves.
func noFakeCodexBus(t *testing.T) { useCodexPipe(t, codexdriver.PipeName()) }
