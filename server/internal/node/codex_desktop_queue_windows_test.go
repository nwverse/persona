package node

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestWindowsQueueWithoutFollower(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	profile := filepath.Join(home, ".codex")
	noFakeCodexBus(t)
	oldCLI := codexDesktopQueueCLI
	t.Cleanup(func() { codexDesktopQueueCLI = oldCLI })
	probes := 0
	codexDesktopQueueCLI = func(h string) string {
		probes++
		if h == profile {
			return "codex.exe"
		}
		return ""
	}
	if !codexDesktopAvailable(profile) || codexDesktopBusAvailable(profile) || codexDesktopAvailable("") {
		t.Fatal("queue availability must not imply a follower pipe")
	}
	const id = "11111111-2222-4333-8444-555555555555"
	calls := 0
	openCodexThread = func(got string) error {
		calls++
		if got != id {
			t.Fatal(got)
		}
		return nil
	}
	for _, tt := range []struct {
		home, thread string
		ok           bool
	}{
		{profile, id, true}, {home, id, false}, {profile, "invalid", false},
	} {
		err := openCodexQueueThread(context.Background(), "codex.exe", codexSource{home: tt.home, thread: tt.thread})
		if (err == nil) != tt.ok {
			t.Fatalf("open %q: %v", tt.thread, err)
		}
	}
	if cli, queue, err := codexAppStartCLI(profile); err != nil || !queue || cli != "codex.exe" {
		t.Fatalf("start CLI = %q, queue = %t, err = %v", cli, queue, err)
	}
	if _, _, err := codexAppStartCLI(home); err == nil {
		t.Fatal("selected a CLI for a different profile")
	}
	src := codexSource{home: profile, thread: id}
	pass := newCodexListPass()
	probes = 0
	if !pass.desktopQueueAvailable(src) || !pass.desktopQueueAvailable(src) || probes != 1 {
		t.Fatalf("expected one queue probe per home, got %d", probes)
	}
	if pass.desktopQueueAvailable(codexSource{home: profile, thread: "invalid"}) {
		t.Fatal("advertised send for an invalid thread")
	}
	if err := openCodexQueueThread(context.Background(), "other.exe", src); err == nil {
		t.Fatal("accepted a different installation")
	}
	if calls != 1 {
		t.Fatalf("opened %d links", calls)
	}
}

func TestWindowsQueuePackage(t *testing.T) {
	const family = "OpenAI.Codex_test"
	for _, tt := range []struct {
		handler, running string
		want             bool
	}{
		{"openai.codex_test!App", family, true},
		{"", family, false},
		{family + "!", family, false},
		{family + "!App", "OpenAI.Codex_other", false},
		{"Other_test!App", "Other_test", false},
	} {
		if codexQueuePackageMatches(tt.handler, tt.running) != tt.want {
			t.Errorf("handler %q, running %q: want %t", tt.handler, tt.running, tt.want)
		}
	}
}

func TestWindowsQueueSeedSettings(t *testing.T) {
	sqlite, err := codexSQLiteProgram()
	if err != nil {
		t.Skip(err)
	}
	home := t.TempDir()
	const id = "11111111-2222-4333-8444-555555555555"
	const schema = "CREATE TABLE threads(id, rollout_path, name, title, cwd, source, updated_at_ms, updated_at, model, reasoning_effort, archived, originator, thread_source, attached_thread_parent_id);" +
		"INSERT INTO threads(id, model, reasoning_effort, archived) VALUES ('" + id + "','test-model','low',0);"
	cmd := exec.Command(sqlite, filepath.Join(home, "state_5.sqlite"), schema)
	hideCodexSQLiteWindow(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create state: %v: %s", err, out)
	}
	for _, tt := range []struct {
		thread, model, effort string
		ok                    bool
	}{
		{id, "test-model", "low", true},
		{id, "", "low", true},
		{id, "other", "low", false},
		{id, "test-model", "high", false},
		{"invalid", "test-model", "low", false},
		{"22222222-2222-4333-8444-555555555555", "test-model", "low", false},
	} {
		err := verifyCodexSeedSettings(context.Background(), home, tt.thread, tt.model, tt.effort)
		if (err == nil) != tt.ok {
			t.Errorf("%+v: %v", tt, err)
		}
	}
}

func TestWindowsQueuePrefersFollower(t *testing.T) {
	home, listener := listenFakeCodexBus(t)
	defer listener.Close()
	if err := os.WriteFile(filepath.Join(home, codexGlobalStateJSONName), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	oldCLI, oldQueue := codexAppCLI, codexDesktopQueueCLI
	t.Cleanup(func() { codexAppCLI, codexDesktopQueueCLI = oldCLI, oldQueue })
	codexAppCLI = func() (string, error) { return "legacy.exe", nil }
	codexDesktopQueueCLI = func(string) string { t.Fatal("probed queue with a live follower"); return "" }
	if !codexDesktopAvailable(home) {
		t.Fatal("missing follower")
	}
	if cli, queue, err := codexAppStartCLI(home); err != nil || queue || cli != "legacy.exe" {
		t.Fatalf("start CLI = %q, queue = %t, err = %v", cli, queue, err)
	}
}
