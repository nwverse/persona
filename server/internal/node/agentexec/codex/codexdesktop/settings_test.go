package codexdesktop

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// The levels are the chat's model's on the App's codex, read in the background: Codex's whole list until then and for a
// model the App does not list; none for a model that takes no effort, and then the row offers no change.
func TestCodexAppEffortsAreTheModelsOnTheAppsCodex(t *testing.T) {
	home := t.TempDir()
	asked := make(chan string, 4)
	reader := func(_ context.Context, h string) (map[string]agentexec.CodexModelEfforts, error) {
		asked <- h
		return map[string]agentexec.CodexModelEfforts{"gpt-x": {Levels: []string{"low", "ultra"}}, "gpt-plain": {Levels: []string{}}}, nil
	}
	n := NewDriver(idleChats{}, idleChats{}, t.Logf)
	var ledger modelpool.Settings
	n.Settings(NewCatalog(reader), ledger.CodexLedger(&sync.Mutex{}), nil)
	if got := n.codexAppEfforts(home, "gpt-x"); !slices.Equal(got, codex.EffortLevels) {
		t.Fatalf("before the list: %v", got)
	}
	select {
	case h := <-asked:
		if h != home {
			t.Fatalf("asked for %q", h)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the App's codex was not asked")
	}
	waitFor(t, "the model's own levels", func() bool { return slices.Equal(n.codexAppEfforts(home, "gpt-x"), []string{"low", "ultra"}) })
	if got := n.codexAppEfforts(home, "gpt-unlisted"); !slices.Equal(got, codex.EffortLevels) {
		t.Fatalf("an unlisted model: %v", got)
	}
	if got := n.codexAppEfforts(home, "gpt-plain"); len(got) != 0 {
		t.Fatalf("a model without efforts: %v", got)
	}
	s := proto.Session{SessionID: "x", Model: "gpt-plain", Capabilities: &proto.SessionCapabilities{Send: true}}
	n.Decorate(&s, home, Observation{model: "gpt-plain"})
	if s.Efforts != nil || s.Effort != "" {
		t.Fatalf("a model without efforts offers %v (%q)", s.Efforts, s.Effort)
	}
	select {
	case h := <-asked:
		t.Fatalf("asked again within the TTL (%s)", h)
	default:
	}
}

// The App's codex is asked over stdio as the App's client, hidden models included, its efforts per model.
func TestReadCodexAppModelsAsksTheAppsCodex(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix shell fixture; Windows coverage uses TestWindowsReadCodexAppModelsAsksTheAppsCodex")
	}
	bin, seen := t.TempDir(), filepath.Join(t.TempDir(), "seen")
	cli := filepath.Join(bin, "codex")
	list := `{"id":2,"result":{"data":[{"model":"gpt-x","hidden":true,"defaultReasoningEffort":"low","supportedReasoningEfforts":[{"reasoningEffort":"low"},{"reasoningEffort":"ultra"}]}],"nextCursor":null}}`
	script := `#!/bin/sh
echo "args:$* home:$CODEX_HOME" > ` + seen + `
read l1; echo "$l1" >> ` + seen + `; printf '{"id":1,"result":{}}\n'
read l2
read l3; echo "$l3" >> ` + seen + `; printf '%s\n' '` + list + `'
read l4
`
	if err := os.WriteFile(cli, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	models, err := ReadAppModels(context.Background(), home, func() (string, error) { return cli, nil })
	if err != nil {
		t.Fatal(err)
	}
	if m := models["gpt-x"]; !slices.Equal(m.Levels, []string{"low", "ultra"}) || m.Def != "low" {
		t.Fatalf("models = %+v", models)
	}
	b, _ := os.ReadFile(seen)
	for _, want := range []string{"args:app-server home:" + home, `"name":"persona_codex_app"`, `"method":"model/list","params":{"includeHidden":true}`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("missing %s in:\n%s", want, b)
		}
	}
}

// A home whose App's codex cannot list its models is asked again after each TTL, but the same failure is logged once
// (#9845): again only when it changes, or after a read that worked.
func TestCodexAppModelListFailureIsLoggedOnce(t *testing.T) {
	home := t.TempDir()
	var mu sync.Mutex
	answer := func() (map[string]agentexec.CodexModelEfforts, error) {
		return nil, errors.New("codex not found in PATH")
	}
	asks := 0
	reader := func(context.Context, string) (map[string]agentexec.CodexModelEfforts, error) {
		mu.Lock()
		defer mu.Unlock()
		asks++
		return answer()
	}
	n := NewDriver(idleChats{}, idleChats{}, t.Logf)
	var ledger modelpool.Settings
	n.Settings(NewCatalog(reader), ledger.CodexLedger(&sync.Mutex{}), nil)
	cache := n.catalog
	var logs bytes.Buffer
	n.logf = log.New(&logs, "", 0).Printf
	read := func(want int, answering func() (map[string]agentexec.CodexModelEfforts, error)) {
		t.Helper()
		mu.Lock()
		answer = answering
		mu.Unlock()
		cache.mu.Lock()
		if _, ok := cache.at[home]; ok {
			cache.at[home] = time.Now().Add(-codexAppModelsTTL) // its TTL is over
		}
		cache.mu.Unlock()
		n.codexAppEfforts(home, "gpt-x")
		waitFor(t, "the App's codex asked", func() bool {
			mu.Lock()
			defer mu.Unlock()
			cache.mu.Lock()
			defer cache.mu.Unlock()
			at, ok := cache.at[home]
			return asks == want && ok && time.Since(at) < codexAppModelsTTL
		})
	}
	failing := func(msg string) func() (map[string]agentexec.CodexModelEfforts, error) {
		return func() (map[string]agentexec.CodexModelEfforts, error) { return nil, errors.New(msg) }
	}
	logged := func() int { return strings.Count(logs.String(), home) } // lines about this home, in whatever words
	read(1, failing("codex not found in PATH"))
	read(2, failing("codex not found in PATH"))
	read(3, failing("codex not found in PATH"))
	if got := logged(); got != 1 {
		t.Fatalf("the same failure three times was logged %d times:\n%s", got, logs.String())
	}
	if got := n.codexAppEfforts(home, "gpt-x"); !slices.Equal(got, codex.EffortLevels) {
		t.Fatalf("levels while the list fails = %v, want every level %v", got, codex.EffortLevels)
	}
	read(4, failing("timed out"))
	if got := logged(); got != 2 {
		t.Fatalf("a different failure was not logged (%d lines):\n%s", got, logs.String())
	}
	read(5, func() (map[string]agentexec.CodexModelEfforts, error) {
		return map[string]agentexec.CodexModelEfforts{"gpt-x": {Levels: []string{"low"}}}, nil
	})
	if got := n.codexAppEfforts(home, "gpt-x"); !slices.Equal(got, []string{"low"}) {
		t.Fatalf("levels after a read that worked = %v, want [low]", got)
	}
	read(6, failing("timed out"))
	if got := logged(); got != 3 {
		t.Fatalf("a failure after a read that worked was not logged (%d lines):\n%s", got, logs.String())
	}
}
