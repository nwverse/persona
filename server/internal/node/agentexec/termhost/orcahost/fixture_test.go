package orcahost

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/rpc"
)

const orcaCwd = "/tmp/orcaproj"
const orcaShellPID = 7001

type testLocal struct {
	ProcessProbe
	LaunchLocal
	table           map[string][]Process
	scans           int
	maxAge          time.Duration
	windowsShell    string
	windowsShellSet bool
	windowsShellErr error
}

func (local *testLocal) Processes(maxAge time.Duration) (map[string][]Process, error) {
	local.scans++
	local.maxAge = maxAge
	return local.table, nil
}

func (*testLocal) ShellName(pid int) string {
	if pid == orcaShellPID {
		return "-zsh"
	}
	return "/bin/sh"
}
func (*testLocal) ForgetOwner(string)                   {}
func (*testLocal) TaskWorkspace(context.Context) string { return "" }
func (*testLocal) NewID() string                        { return "0e000000-0000-4000-8000-000000000001" }
func (local *testLocal) WindowsShell() (string, error) {
	if local.windowsShellErr != nil {
		return "", local.windowsShellErr
	}
	if local.windowsShellSet {
		return local.windowsShell, nil
	}
	return `C:\Program Files\PowerShell\7\pwsh.exe`, nil
}

type typingKey struct{}

func withStartTyping(ctx context.Context, key string) context.Context {
	return context.WithValue(ctx, typingKey{}, key)
}
func (*testLocal) TypingPane(ctx context.Context) string {
	key, _ := ctx.Value(typingKey{}).(string)
	return key
}

func testHost(fake *orcarttest.Fake) *Host {
	local := &testLocal{}
	return New(&orcart.Client{MetaPath: fake.MetaPath}, local, local)
}

func plainHost(t *testing.T) (*orcarttest.Fake, *Host, *testLocal) {
	t.Helper()
	fake := orcarttest.New(t)
	fake.SetTerminals(orcarttest.Terminal("term_1", "tab1", "leaf1", "repo::"+orcaCwd, orcaCwd, "refs/heads/feature-x", "✳ term_1", ""))
	fake.SetWorktrees(orcarttest.Worktree("repo::"+orcaCwd, orcaCwd, "refs/heads/feature-x"))
	local := &testLocal{}
	driver := New(&orcart.Client{MetaPath: fake.MetaPath}, local, local)
	if _, err := driver.Snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	fake.Reset()
	return fake, driver, local
}

func mkdir(t *testing.T, p string) string {
	t.Helper()
	if err := os.MkdirAll(p, 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func refusalCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

func realPath(p string) string {
	rest := ""
	for q := p; ; {
		if real, err := filepath.EvalSymlinks(q); err == nil {
			return filepath.Join(real, rest)
		}
		parent := filepath.Dir(q)
		if parent == q {
			return p
		}
		rest = filepath.Join(filepath.Base(q), rest)
		q = parent
	}
}

func shellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r == '/' || r == '.' || r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
	}) < 0 {
		return s
	}
	return "'" + shellQuoteEscapes.Replace(s) + "'"
}

var shellQuoteEscapes = strings.NewReplacer(`'`, `'\''`, `\`, `'\\'`)
