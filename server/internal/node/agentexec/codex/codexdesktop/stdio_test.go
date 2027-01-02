package codexdesktop

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
)

// The App's codex starts the chat over stdio as Persona's App client, in its folder, and names it, which writes it; it
// never starts a turn.
func TestCodexAppChatStartsWithTheAppsCodexAndNoTurn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the native Windows seed is covered by TestWindowsCodexMetadataSession")
	}
	bin, seen := t.TempDir(), filepath.Join(t.TempDir(), "seen")
	cli := filepath.Join(bin, "codex")
	// A fake app-server: answers metadata requests in order, writes what it got and where it ran.
	script := `#!/bin/sh
{ pwd; echo "args:$*"; echo "home:$CODEX_HOME"; } > ` + seen + `
read l1; echo "$l1" >> ` + seen + `; printf '{"id":1,"result":{}}\n'
read l2; echo "$l2" >> ` + seen + `
read l3; echo "$l3" >> ` + seen + `; printf '{"id":2,"error":{"code":-32601,"message":"unknown method"}}\n'
read l4; echo "$l4" >> ` + seen + `; printf '{"method":"thread/started","params":{}}\n{"id":3,"result":{"thread":{"id":"aaaaaaaa-0000-4000-8000-000000000111","path":"/x"}}}\n'
read l5; echo "$l5" >> ` + seen + `; printf '{"id":4,"result":{}}\n'
read l6
`
	if err := os.WriteFile(cli, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	dir, home := t.TempDir(), t.TempDir()
	thread, err := StartChat(context.Background(), cli, home, dir, "修复导出")
	if err != nil || thread != "aaaaaaaa-0000-4000-8000-000000000111" {
		t.Fatalf("%q %v", thread, err)
	}
	b, _ := os.ReadFile(seen)
	got := string(b)
	real, _ := filepath.EvalSymlinks(dir)
	if first := strings.SplitN(got, "\n", 2)[0]; first != dir && first != real {
		t.Errorf("ran in %q", first)
	}
	for _, want := range []string{"args:app-server", "home:" + home, `"name":"persona_codex_app"`, `"method":"initialized"`,
		`"method":"project/list"`, `"method":"thread/start","params":{"cwd":"` + dir + `"}`, `"method":"thread/name/set","params":{"name":"修复导出","threadId":"aaaaaaaa-0000-4000-8000-000000000111"}`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "turn/start") {
		t.Error("a turn was started")
	}
}

func TestCodexStdioCancellationStopsWrapperChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the wrapper fixture needs Unix shell and FIFO semantics")
	}
	home := t.TempDir()
	cli := filepath.Join(home, "codex")
	// The wrapper waits for a child with inherited stdout. Closing the wrapper alone cannot unblock initialize.
	script := `#!/bin/sh
mkfifo "$CODEX_HOME/block"
cat "$CODEX_HOME/block" &
printf '%s\n' "$!" > "$CODEX_HOME/child"
wait
`
	if err := os.WriteFile(cli, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	finished := make(chan error, 1)
	go func() {
		server, err := openStdio(ctx, cli, home, home)
		if server != nil {
			server.Close()
		}
		finished <- err
	}()
	var child int
	waitFor(t, "wrapper child to start", func() bool {
		b, _ := os.ReadFile(filepath.Join(home, "child"))
		child, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		return child > 0
	})
	t.Cleanup(func() { _ = osproc.Kill(child) })
	cancel()
	select {
	case err := <-finished:
		if err == nil {
			t.Fatal("initialize succeeded after cancellation")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("initialize stayed blocked on the wrapper child's stdout")
	}
	waitFor(t, "wrapper child to exit", func() bool { return !osproc.Alive(child) })
}

type codexStdioTestInput struct{ bytes.Buffer }

func (*codexStdioTestInput) Close() error { return nil }

func TestCodexStdioSupportsModelListAndPreservesRPCErrors(t *testing.T) {
	in := &codexStdioTestInput{}
	s := &Stdio{ctx: context.Background(), cancel: func() {}, in: in,
		lines: bufio.NewScanner(strings.NewReader(`{"method":"thread/status","params":{}}
{"id":99,"result":{}}
{"id":1,"result":{"data":[{"model":"gpt-example"}],"nextCursor":null}}
{"id":2,"error":{"code":-32601,"message":"unknown method"}}
`))}
	var models struct {
		Data []struct {
			Model string `json:"model"`
		} `json:"data"`
	}
	if err := s.Call(context.Background(), "model/list", map[string]any{"includeHidden": true}, &models); err != nil ||
		len(models.Data) != 1 || models.Data[0].Model != "gpt-example" {
		t.Fatalf("model/list = %+v, %v", models, err)
	}
	err := s.Call(context.Background(), "project/list", map[string]any{}, nil)
	var rpcErr *serverError
	if !errors.As(err, &rpcErr) || rpcErr.Method != "project/list" || rpcErr.Code != -32601 {
		t.Fatalf("lost native RPC error: %v", err)
	}
	if !strings.Contains(in.String(), `"method":"model/list","params":{"includeHidden":true}`) {
		t.Fatalf("model request changed: %s", in.String())
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	waitWithin(t, 5*time.Second, what, ok)
}

// waitWithin is waitFor with its own limit, for waits on real programs (the live tests) that take longer.
func waitWithin(t *testing.T, d time.Duration, what string, ok func() bool) {
	t.Helper()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.After(d)
	for !ok() {
		select {
		case <-ticker.C:
		case <-timeout:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}
