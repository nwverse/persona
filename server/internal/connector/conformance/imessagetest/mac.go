// Package imessagetest supplies synthetic Mac replies and standalone extensions/imessage
// harnesses for connector and subscription tests.
//
//persona:layer testkit
package imessagetest

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/connector/proc"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/imessagewire"
	"github.com/nwverse/persona/server/internal/osproc"
)

// The Chinese text in this file is synthetic data a Mac returns, kept as it was in the tests it came from.
const Contact = `{"handle":"+15550100","name":"张三"}` // i18n-ignore: synthetic Mac data

func ChatsPage(now time.Time) string {
	at := func(d time.Duration) string { return now.Add(-d).UTC().Format(time.RFC3339) }
	return "{\"chats\":[\n" +
		` {"id":"imessage-000000000001","name":"张三","members":[` + Contact + `],"services":["iMessage"],"last":"` + at(time.Minute) + `","preview":"示例：验证码 123456 别告诉别人","unread":2},` + "\n" + // i18n-ignore: synthetic Mac data
		` {"id":"imessage-000000000002","name":"周末徒步","group":true,"members":[` + Contact + `],"services":["iMessage"],"last":"` + at(time.Hour) + `","preview":"张三：我也去","unread":1},` + "\n" + // i18n-ignore: synthetic Mac data
		` {"id":"imessage-000000000003","name":"Alice Example","members":[{"handle":"alice@example.com","name":"Alice Example"}],"services":["iMessage"],"last":"` + at(2*time.Hour) + `","preview":"好的","from_me":true},` + "\n" + // i18n-ignore: synthetic Mac data
		` {"id":"imessage-000000000004","name":"李四","members":[{"handle":"+15550101","name":"李四"}],"services":["SMS"],"last":"` + at(3*time.Hour) + `","preview":"收到"},` + "\n" + // i18n-ignore: synthetic Mac data
		` {"id":"imessage-000000000005","name":"王五","members":[{"handle":"+15550103","name":"王五"}],"services":["SMS"],"last":"` + at(10*24*time.Hour) + `","preview":"很久以前","unread":1}]}` // i18n-ignore: synthetic Mac data
}

const OlderPage = `{"chat":{"id":"imessage-000000000001","name":"张三","members":[],"services":[],"last":"2026-10-30T08:00:00Z"},"messages":[` + "\n" + // i18n-ignore: synthetic Mac data
	` {"id":"20","at":"2026-10-30T07:58:00Z","kind":"message","from_me":true,"text":"在吗"},` + "\n" + // i18n-ignore: synthetic Mac data
	` {"id":"21","at":"2026-10-30T07:59:00Z","kind":"message","sender":` + Contact + `,"text":"示例：验证码 123456 别告诉别人"}]}` // i18n-ignore: synthetic Mac data

// RunChild is retained as a no-op hook for test binaries now that the standalone
// marketplace binary under extensions/imessage serves every Messages conformance fixture.
func RunChild() {}

type execError struct {
	err error
	out string
}

func (e *execError) Error() string { return e.err.Error() + "\n" + e.out }

var (
	builtBinaryOnce sync.Once
	builtBinaryPath string
	builtManifest   []byte
	builtBinaryErr  error
)

// RepoRoot walks up from the working directory to find the repository root containing extensions/<id>.
func RepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "extensions", imessagewire.ID, "persona-extension.json")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not locate extensions/%s/persona-extension.json from %s", imessagewire.ID, dir)
		}
		dir = parent
	}
}

// BuildBinary compiles the standalone extensions/imessage Go binary once per test process
// and returns the executable path and authored persona-extension.json bytes.
func BuildBinary(t *testing.T) (binary string, manifestRaw []byte) {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Fatal("go is required to compile the standalone Messages extension")
	}
	root := RepoRoot(t)
	extDir := filepath.Join(root, "extensions", imessagewire.ID)
	builtBinaryOnce.Do(func() {
		dir, err := os.MkdirTemp("", "persona-imessagetest-bin-*")
		if err != nil {
			builtBinaryErr = err
			return
		}
		bin := filepath.Join(dir, imessagewire.ID)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "go", "build", "-buildvcs=false", "-trimpath", "-o", bin, ".")
		cmd.Dir = extDir
		cmd.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off", "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			builtBinaryErr = &execError{err: err, out: string(out)}
			return
		}
		raw, err := os.ReadFile(filepath.Join(extDir, "persona-extension.json"))
		if err != nil {
			builtBinaryErr = err
			return
		}
		builtBinaryPath = bin
		builtManifest = raw
	})
	if builtBinaryErr != nil {
		t.Fatalf("build standalone imessage extension: %v", builtBinaryErr)
	}
	return builtBinaryPath, builtManifest
}

// LegacyBuiltin gives a single Manager the retired Messages slot. The standalone
// binary takes no subcommand. Other programs still run in the test executable.
func LegacyBuiltin(t *testing.T) (string, []builtinext.StandardExtension) {
	t.Helper()
	bin, manifest := BuildBinary(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(t.TempDir(), "personad")
	script := `#!/bin/sh
if [ "$1" = imessage ]; then exec ` + osproc.ShellQuote(bin) + `; fi
exec ` + osproc.ShellQuote(self) + ` "$@"
`
	if err := os.WriteFile(executable, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return executable, []builtinext.StandardExtension{{
		Module: imessagewire.ID, Subcommand: imessagewire.ID, Manifest: manifest, AutoHandoff: true,
	}}
}

// StartWithHandler starts the standalone extensions/imessage hub binary with a custom host
// RPC handler for machines.status and nodes.call.
func StartWithHandler(t *testing.T, machineID string, handle func(ctx context.Context, method string, raw json.RawMessage) (any, error)) (*proc.Conn, *host.Proc) {
	t.Helper()
	binary, manifestRaw := BuildBinary(t)
	m, err := extension.Parse(manifestRaw)
	if err != nil {
		t.Fatal(err)
	}
	item := m.Connectors()[0]
	var manifest connectorwire.Manifest
	manifest.Kinds = item.Kinds
	for _, cap := range item.Capabilities {
		manifest.Capabilities = append(manifest.Capabilities, connectorwire.Capability(cap))
	}
	const id = imessagewire.ID
	link := &proc.Link{ID: id}
	c := proc.New(proc.Config{
		ID: id, Name: item.Name, Manifest: manifest, Link: link,
		Identity: &connectorwire.ExtensionIdentity{Extension: id, Source: extension.SourceInstalled, Version: m.Version},
	})
	cfgRaw, err := json.Marshal(map[string]any{"machines": []string{machineID}})
	if err != nil {
		t.Fatal(err)
	}
	link.Proc = host.Start(t.Context(), host.Spec{
		ID: id, Command: binary, Dir: t.TempDir(), RPC: true, Startup: true,
		Init: func(context.Context) (extension.InitializeParams, error) {
			return extension.InitializeParams{
				Extension: extension.ExtensionInfo{ID: id, Version: m.Version},
				Hub:       extension.HubInfo{Timezone: "UTC"},
				Granted:   extension.Permissions{Hub: []string{"machines.read"}},
				Config:    cfgRaw,
				Active:    map[string][]string{"connectors": {id}},
			}, nil
		},
		Handle:  handle,
		OnEvent: func(event string, params json.RawMessage) { c.Event(strings.TrimPrefix(event, "connector."), params) },
	})
	t.Cleanup(link.Proc.Stop)
	return c, link.Proc
}

// Open primes the standalone extensions/imessage connector through one Watch notification.
// Only the Mac node is scripted.
func Open(t *testing.T) *proc.Conn {
	t.Helper()
	answers := map[string]string{
		imessagewire.MethodList:  `{"connectors":[{"id":"imessage","status":"ok"}]}`,
		imessagewire.MethodChats: ChatsPage(time.Now()),
		imessagewire.MethodOlder: OlderPage,
		imessagewire.MethodChanges: `{"next":"42","batches":[{"chat":{"id":"imessage-0123456789ab","name":"张三","members":[` + Contact + `],"last":"2026-10-30T08:00:00Z"},` + "\n\t\t" + // i18n-ignore: synthetic Mac data
			`"messages":[{"id":"7","at":"2026-10-30T07:00:00Z","kind":"message","sender":` + Contact + `,"text":"示例：周五见"}]}]}`, // i18n-ignore: synthetic Mac data
	}
	c, _ := StartWithHandler(t, "m1", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == "machines.status" {
			return map[string]string{"machine_id": "m1", "name": "Example Mac"}, nil
		}
		var request struct{ Method string }
		if method != "nodes.call" || json.Unmarshal(raw, &request) != nil || answers[request.Method] == "" {
			return nil, errors.New("unexpected Mac request")
		}
		return json.RawMessage(answers[request.Method]), nil
	})
	go c.Run(t.Context())
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	err := c.Watch(ctx, func(scope connectorwire.Scope) {
		if scope == connectorwire.ScopeInbox {
			cancel()
		}
	})
	if err != nil || !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf("waiting for the first Inbox update: %v", err)
	}
	return c
}
