//go:build !windows

package codexdesktop

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/testkit/codexdriver"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
)

func TestCodexNativeQueueFailuresNeverSucceedOrDoubleSend(t *testing.T) {
	const missing = `{"id":2,"error":{"code":-32601,"message":"queue list unavailable"}}`
	const empty = `{"id":2,"result":{"data":[]}}`
	for _, tc := range []struct {
		name, list, add, help, diagnostic string
		exit                              int
		unknown, cli                      bool
	}{
		{name: "explicit refusal", list: empty, add: `printf '%s\n' '{"id":3,"error":{"code":-32602,"message":"thread archived"}}'`},
		{name: "lost add response", list: empty, add: "exit 0", unknown: true},
		{name: "missing receipt", list: empty, add: `printf '%s\n' '{"id":3,"result":{}}'`, unknown: true},
		{name: "unsupported CLI", list: missing, help: "Usage: codex [COMMAND]"},
		{name: "similar flag is unsupported", list: missing, help: "--resume-policy"},
		{name: "no desktop owner for legacy resume", list: missing, help: "--resume <THREAD> --client-user-message-id <ID>"},
		{name: "no desktop owner for thread queue", list: missing, help: codexThreadQueueHelp, diagnostic: codexQueueTestReceipt},
		{name: "cannot preserve message ID", list: missing, help: "--thread <THREAD> --message <TEXT>"},
		{name: "CLI parser refused", list: missing, help: codexThreadQueueHelp, diagnostic: "error: unexpected argument '--thread'", exit: 2, cli: true},
		{name: "CLI failed after start", list: missing, help: codexThreadQueueHelp, diagnostic: "queue storage unavailable", exit: 1, unknown: true, cli: true},
		{name: "exit code alone is ambiguous", list: missing, help: codexThreadQueueHelp, diagnostic: "receipt lost", exit: 2, unknown: true, cli: true},
		{name: "help returned instead of delivery", list: missing, help: codexThreadQueueHelp, diagnostic: "Usage: codex queue", unknown: true, cli: true},
		{name: "zero exit with error", list: missing, help: codexThreadQueueHelp, diagnostic: "Error: queue storage unavailable", unknown: true, cli: true},
		{name: "empty output", list: missing, help: codexThreadQueueHelp, unknown: true, cli: true},
		{name: "unrecognized output", list: missing, help: codexThreadQueueHelp, diagnostic: "Connected to Codex", unknown: true, cli: true},
		{name: "bare queued receipt", list: missing, help: codexThreadQueueHelp, diagnostic: "queued", unknown: true, cli: true},
		{name: "receipt for another message", list: missing, help: codexThreadQueueHelp, diagnostic: `{"queuedSubmission":{"id":"ack","clientUserMessageId":"another-message"}}`, unknown: true, cli: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			if !strings.HasPrefix(tc.name, "no desktop owner") {
				withCodexQueueWriter(t, home, "")
			}
			cli := fakeCodexQueueFallbackCLI(t, home, tc.list, tc.add, tc.help, tc.exit, tc.diagnostic)
			ctx, queued := sessionexec.WithQueuedFlag(sessionexec.WithSendTrace(t.Context(), "mobile-send-42"))
			err := NewDriver(idleChats{}, idleChats{}, t.Logf).EnqueueCodexDesktop(ctx, cli, NewSource(home, "018f0000-0000-4000-8000-000000000006", ""), TurnInputs([]Message{NewMessage("", "hello", nil, "", "")}))
			if err == nil || *queued || sessionexec.MaybeDelivered(err) != tc.unknown {
				t.Fatalf("queued=%t err=%v unknown=%t", *queued, err, sessionexec.MaybeDelivered(err))
			}
			_, statErr := os.Stat(filepath.Join(home, "cli-home"))
			if (statErr == nil) != tc.cli {
				t.Fatalf("CLI ran=%t want=%t", statErr == nil, tc.cli)
			}
			if tc.unknown {
				if want := i18n.T(i18n.Default, codexDesktopDeliveryUnknownKey); err.Error() != want || want == codexDesktopDeliveryUnknownKey {
					t.Fatalf("uncertain delivery = %q, want %q", err, want)
				}
			} else if want := i18n.T(i18n.Default, codexDesktopUnavailableKey); err.Error() != want {
				t.Fatalf("delivery refusal = %q, want %q", err, want)
			}
		})
	}
}

func TestCodexNativeQueueLegacyResumeRequiresThreadOwner(t *testing.T) {
	thread := newUUID()
	home, _ := startFakeCodexBus(t, thread)
	const clientID = "mobile-send-42"
	cli := fakeCodexQueueFallbackCLI(t, home, `{"id":2,"error":{"code":-32601}}`, "",
		"--resume <THREAD> --client-user-message-id <ID>", 0, `{"queuedSubmission":{"id":"ack","clientUserMessageId":"`+clientID+`"}}`)
	ctx, queued := sessionexec.WithQueuedFlag(sessionexec.WithSendTrace(t.Context(), clientID))
	input := TurnInputs([]Message{NewMessage("", "hello", nil, "", "")})
	if err := NewDriver(idleChats{}, idleChats{}, t.Logf).EnqueueCodexDesktop(ctx, cli, NewSource(home, thread, ""), input); err != nil || !*queued {
		t.Fatalf("legacy delivery to verified owner: queued=%t err=%v", *queued, err)
	}
	args, err := os.ReadFile(filepath.Join(home, "cli-args"))
	if err != nil || !strings.Contains(string(args), "--resume\n"+thread+"\n") {
		t.Fatalf("legacy CLI args = %q, %v", args, err)
	}
	ctx, queued = sessionexec.WithQueuedFlag(sessionexec.WithSendTrace(t.Context(), clientID))
	if err := NewDriver(idleChats{}, idleChats{}, t.Logf).EnqueueCodexDesktop(ctx, cli, NewSource(home, newUUID(), ""), input); err == nil || *queued || sessionexec.MaybeDelivered(err) {
		t.Fatalf("a live bus without the thread owner allowed legacy delivery: queued=%t err=%v", *queued, err)
	}
}

func TestCodexNativeQueueFallsBackAfterInitializationFailure(t *testing.T) {
	home := t.TempDir()
	cli := fakeCodexQueueFallbackCLI(t, home, "", "", codexThreadQueueHelp, 0, codexQueueTestReceipt)
	script, err := os.ReadFile(cli)
	if err != nil {
		t.Fatal(err)
	}
	script = []byte(strings.Replace(string(script), "#!/bin/sh\n", "#!/bin/sh\nif [ \"$1\" = app-server ]; then exit 2; fi\n", 1))
	if err := os.WriteFile(cli, script, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, queued := sessionexec.WithQueuedFlag(sessionexec.WithSendTrace(t.Context(), "mobile-send-42"))
	src := NewSource(home, newUUID(), "")
	input := TurnInputs([]Message{NewMessage("", "hello", nil, "", "")})
	if err := NewDriver(idleChats{}, idleChats{}, t.Logf).EnqueueCodexDesktop(ctx, cli, src, input); err == nil || *queued || sessionexec.MaybeDelivered(err) {
		t.Fatalf("initialization fallback without an owner: queued=%t err=%v", *queued, err)
	}
	withCodexQueueWriter(t, home, "")
	err = NewDriver(idleChats{}, idleChats{}, t.Logf).EnqueueCodexDesktop(ctx, cli, src, input)
	if err != nil || !*queued {
		t.Fatalf("initialization fallback failed: queued=%t err=%v", *queued, err)
	}
	got, err := os.ReadFile(filepath.Join(home, "cli-home"))
	if err != nil || string(got) != home {
		t.Fatalf("fallback used wrong CODEX_HOME: %q, %v", got, err)
	}
}

func TestStartCodexDesktopTurnFallsBackToNativeQueueWhenBusDisappears(t *testing.T) {
	const thread = "018f0000-0000-4000-8000-000000000002"
	const clientID = "mobile-send-42"
	home := unavailableCodexBus(t, true)
	cli := fakeNativeQueueCLI(t, home, "", `{"id":3,"result":{"queuedSubmission":{"id":"ack","clientUserMessageId":"`+clientID+`"}}}`, false)
	prevCLI, prevOpen := CodexDesktopQueueCLI, OpenCodexQueueThread
	t.Cleanup(func() { CodexDesktopQueueCLI, OpenCodexQueueThread = prevCLI, prevOpen })
	CodexDesktopQueueCLI = func(h string) string {
		if h == home {
			return cli
		}
		return ""
	}
	OpenCodexQueueThread = func(_ context.Context, _ string, _ Source) error { return nil }

	ctx, queued := sessionexec.WithQueuedFlag(sessionexec.WithSendTrace(context.Background(), clientID))
	input := TurnInputs([]Message{NewMessage("", "held follow-up", nil, "", "")})
	if err := NewDriver(idleChats{}, idleChats{}, t.Logf).StartCodexDesktopTurn(ctx, NewSource(home, thread, ""), input); err != nil || !*queued {
		t.Fatalf("fallback startCodexDesktopTurn: err=%v queued=%v", err, *queued)
	}
	wire, err := os.ReadFile(filepath.Join(home, "requests"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(wire), `"method":"thread/queue/add"`) || !strings.Contains(string(wire), `"held follow-up"`) {
		t.Fatalf("held turn did not fall back to thread/queue/add:\n%s", wire)
	}
}

// fakeNativeQueueCLI is a Codex CLI whose app-server serves the thread queue. It has no model catalog: model/list (the
// first page's id is 2) gets the error an app-server without the method gives, so a launcher model list falls back to
// the home's models cache at once instead of waiting out launcherModelsTimeout (45 s) for an answer.
func fakeNativeQueueCLI(t *testing.T, home, pending, reply string, dropAfterAdd bool) string {
	t.Helper()
	cli := filepath.Join(home, "codex")
	if reply == "" && !dropAfterAdd {
		reply = `{"id":3,"result":{"queuedSubmission":{"id":"ack","clientUserMessageId":"mobile-send-42"}}}`
	}
	addAction := `printf '%s\n' '` + reply + `'`
	if dropAfterAdd {
		addAction = `exit 0`
	}
	script := `#!/bin/sh
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$CODEX_HOME/requests"
  case "$line" in
    *'"method":"initialize"'*) printf '%s\n' '{"id":1,"result":{}}';;
    *'"method":"thread/queue/list"'*) printf '%s\n' '{"id":2,"result":{"data":[{"clientUserMessageId":"` + pending + `"}]}}';;
    *'"method":"thread/queue/add"'*) ` + addAction + `;;
    *'"method":"model/list"'*) printf '%s\n' '{"id":2,"error":{"code":-32601,"message":"Method not found"}}';;
  esac
done
`
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return cli
}

func fakeCodexQueueFallbackCLI(t *testing.T, home, list, add, help string, exit int, diagnostic string) string {
	return codexdriver.FallbackCLI(t, home, list, add, help, exit, diagnostic)
}

func withCodexQueueWriter(t *testing.T, home, app string) {
	t.Helper()
	previous := CodexQueueDesktopWriter
	CodexQueueDesktopWriter = func(_ context.Context, bundle string, src Source) bool {
		return localpath.ResolveExisting(src.Home(), filepath.EvalSymlinks) == localpath.ResolveExisting(home, filepath.EvalSymlinks) && (bundle == "" || bundle == app)
	}
	t.Cleanup(func() { CodexQueueDesktopWriter = previous })
}

// listenFakeCodexBus serves a fake App bus where the App on macOS does: a socket in the home's ipc directory.
func listenFakeCodexBus(t *testing.T) (home string, l net.Listener) {
	t.Helper()
	// A short path: a unix socket path over ~104 bytes (macOS's t.TempDir()) cannot be bound.
	root, err := os.MkdirTemp("/tmp", codexhome.TempFixturePrefix("cxbus"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	home = filepath.Join(root, ".codex")
	os.MkdirAll(filepath.Join(home, "ipc"), 0o700)
	l, err = net.Listen("unix", filepath.Join(home, "ipc", "ipc.sock"))
	if err != nil {
		t.Fatal(err)
	}
	return home, l
}

// noFakeCodexBus: no bus is served where the test looks (each test home has its own socket path).
func noFakeCodexBus(t *testing.T) {
	t.Helper()
	useCodexQueueCLI(t, func(string) string { return "" })
}

// useCodexQueueCLI makes cli what finds the CLI of the App's own queue for a home, for the test.
func useCodexQueueCLI(t *testing.T, cli func(home string) string) {
	t.Helper()
	old := CodexDesktopQueueCLI
	CodexDesktopQueueCLI = cli
	t.Cleanup(func() { CodexDesktopQueueCLI = old })
}

// unavailableCodexBus leaves either no socket or the stale socket file an App update can leave behind.
func unavailableCodexBus(t *testing.T, stale bool) string {
	t.Helper()
	home, l := listenFakeCodexBus(t)
	l.(*net.UnixListener).SetUnlinkOnClose(!stale)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return home
}

const codexQueueTestReceipt = `{"queuedSubmission":{"id":"ack","clientUserMessageId":"mobile-send-42"}}`

func TestCodexDesktopAvailableRequiresAListener(t *testing.T) {
	noFakeCodexBus(t)
	home, l := listenFakeCodexBus(t)
	t.Cleanup(func() { l.Close() })
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	if !CodexDesktopAvailable(home) {
		t.Fatal("a listening legacy bus is unavailable")
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	path := codexDesktopSocket(home)
	if st, err := os.Stat(path); err != nil || st.Mode()&os.ModeSocket == 0 {
		t.Fatalf("missing stale socket fixture: %v, %v", st, err)
	}
	if CodexDesktopAvailable(home) {
		t.Fatal("a stale socket advertises App control")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if CodexDesktopAvailable(home) {
		t.Fatal("a regular file advertises App control")
	}
}

func TestCodexDesktopUnavailableRefusalLanguages(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		err := CodexDesktopUnavailable(i18n.With(context.Background(), lang))
		if code, data := refusalOf(t, err); code != "codex_read_only" || data["delivered"] != deliveredNone || err.Error() != i18n.T(lang, codexDesktopUnavailableKey) || err.Error() == codexDesktopUnavailableKey {
			t.Errorf("%s: %v, data %v", lang, err, data)
		}
	}
}
