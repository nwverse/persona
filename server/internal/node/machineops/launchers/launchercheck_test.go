package launchers

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// "Test" runs claude without hooks (Persona's could hold it past the timeout, #3412), and reads the answer behind a
// shell integration's escape codes on the same line.
func TestLauncherCheckRunsWithoutHooks(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "settings.json")
	repairHome(t, `last=""; while [ $# -gt 0 ]; do [ "$1" = --settings ] && last=$2; shift; done
cat "$last" > `+osproc.ShellQuote(seen)+`
printf '\033]1337;ShellIntegrationVersion=14;shell=zsh\007{"type":"result","subtype":"success","is_error":false,"duration_ms":900,"result":"ok","modelUsage":{"m":{}}}\n'
`)
	home := os.Getenv("HOME")
	n := testConfig(home, filepath.Join(home, ".persona"))
	r := runClaudeCheck(t, context.Background(), n, "claude", "", AssistantCheck{})
	if !r.OK || r.Answer != "ok" || r.Model != "m" {
		t.Fatalf("check: %+v", r)
	}
	if b, _ := os.ReadFile(seen); !strings.Contains(string(b), `"disableAllHooks":true`) || !strings.Contains(string(b), `"verbose":false`) {
		t.Fatalf("settings it ran with: %s", b)
	}
}

// checkWithFakeClaude runs "Test" against a fake claude, with the timeout cut to timeout through the parent context (#5951).
func checkWithFakeClaude(t *testing.T, script string, timeout time.Duration) proto.LauncherCheck {
	t.Helper()
	repairHome(t, script)
	home := os.Getenv("HOME")
	n := testConfig(home, filepath.Join(home, ".persona"))
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return runClaudeCheck(t, ctx, n, "claude", "", AssistantCheck{})
}

// A check that runs out of time says what was printed before it did: the upstream's error, not only that no answer
// came. Keys and gateway addresses stay out of it.
func TestLauncherCheckTimeoutCarriesTheLastLines(t *testing.T) {
	r := checkWithFakeClaude(t, fakeClaudeSignedIn+`echo 'API Error: 402 {"error":"insufficient credits"} from https://gateway.example.com/v1 key sk-ant-api03-Abc123Def456Ghi789Jkl012'
sleep 30
`, 3*time.Second)
	if r.OK || !strings.Contains(r.Error, "秒内没有回答；最后的输出：") || !strings.Contains(r.Error, "402") || !strings.Contains(r.Error, "insufficient credits") {
		t.Fatalf("timeout error: %q", r.Error)
	}
	if strings.Contains(r.Error, "gateway.example.com") || strings.Contains(r.Error, "Abc123Def456") {
		t.Fatalf("the error shows an address or a key: %q", r.Error)
	}
}

// A check that printed nothing before its time ran out says how the command ended, so a command that never started
// is told from an upstream that never answered.
func TestLauncherCheckTimeoutWithoutOutputSaysHowItEnded(t *testing.T) {
	r := checkWithFakeClaude(t, fakeClaudeSignedIn+"sleep 30\n", 3*time.Second)
	if r.OK || !strings.Contains(r.Error, "秒内没有回答；") {
		t.Fatalf("timeout error: %q", r.Error)
	}
}

// Output that is no claude result (a proxy refusing, a shell error) is the error as it is, last lines first; a result
// that only names its kind gets what claude printed besides it.
func TestLauncherCheckUnreadableOutputIsTheError(t *testing.T) {
	r := checkWithFakeClaude(t, `echo 'Error: connect ECONNREFUSED 127.0.0.1:17890' >&2
exit 1
`, 30*time.Second)
	if r.OK || !strings.Contains(r.Error, "ECONNREFUSED") || strings.Contains(r.Error, "127.0.0.1") {
		t.Fatalf("parse-failure error: %q", r.Error)
	}
	r = checkWithFakeClaude(t, `echo 'upstream said: 401 Unauthorized' >&2
printf '{"type":"result","subtype":"error_during_execution","is_error":true,"result":""}\n'
`, 30*time.Second)
	if r.OK || !strings.Contains(r.Error, "error_during_execution") || !strings.Contains(r.Error, "401 Unauthorized") {
		t.Fatalf("bare result error: %q", r.Error)
	}
}

// A failed check's answer is what claude printed: a key or an address in it is masked before it is cut to length, so a
// key across the cut does not show its first half.
func TestLauncherCheckFailedAnswerShowsNoKey(t *testing.T) {
	pad := strings.Repeat("word ", 36) // the key starts at 180, the answer is cut at 200
	r := checkWithFakeClaude(t, `printf '{"type":"result","subtype":"success","is_error":true,"result":"`+pad+`Abc123Def456Ghi789Jkl012Mno345Pqr678"}\n'
`, 30*time.Second)
	if r.OK || !strings.HasPrefix(r.Answer, "word ") || strings.Contains(r.Answer, "Abc123") {
		t.Fatalf("failed check's answer: %+v", r)
	}
	r = checkWithFakeClaude(t, `printf '{"type":"result","subtype":"success","is_error":true,"result":"401 from https://gateway.example.com key sk-ant-api03-Abc123Def456"}\n'
`, 30*time.Second)
	if strings.Contains(r.Answer, "gateway.example.com") || strings.Contains(r.Answer, "Abc123") || !strings.Contains(r.Answer, "401") {
		t.Fatalf("failed check's answer: %q", r.Answer)
	}
}

const fakeClaudeSignedIn = `case " $* " in *" auth status "*) echo '{"loggedIn":true}'; exit 0 ;; esac
`

func runClaudeCheck(t *testing.T, ctx context.Context, n Config, name, model string, turn AssistantCheck) proto.LauncherCheck {
	t.Helper()
	dir, err := os.MkdirTemp("", CheckDir)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path, failure := n.CheckSettings(ctx, name, dir, turn)
	if failure.Error != "" {
		return failure
	}
	command := n.LauncherCommand(name)
	if turn.on {
		command = nodeassistant.CommandInProfile(command, turn.ProfileDir(), osproc.ShellQuote)
	}
	r := n.RunCheck(ctx, name, "claude", model, dir, prompts.RenderLauncherCheck(), path, command, turn, func(ctx context.Context, line string) *exec.Cmd {
		cmd := repairShell(ctx, line)
		osproc.KillGroupOnCancel(cmd)
		return cmd
	})
	return CheckResult(ctx, r, name, model, n.LocalLauncher(name))
}

func TestRunAuthOnlyFamiliesAndNativeAuthState(t *testing.T) {
	home := t.TempDir()
	cfg := testConfig(home, t.TempDir())

	bin := t.TempDir()
	marker := filepath.Join(t.TempDir(), "model-process")
	for _, name := range []string{"claude", "codex", "agy"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	argsFile := filepath.Join(t.TempDir(), "cursor-args")
	cursorScript := "#!/bin/sh\necho \"$@\" >> " + argsFile + "\ncase \"$1\" in status) echo \"$CURSOR_FAKE_STATUS\";; *) touch " + marker + ";; esac\n"
	if err := os.WriteFile(filepath.Join(bin, "cursor-agent"), []byte(cursorScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("HOME", home)
	t.Setenv("CURSOR_API_KEY", "")
	for _, k := range []string{"GEMINI_API_KEY", "GOOGLE_API_KEY", "ANTIGRAVITY_CLI_CONFIG_DIR"} {
		t.Setenv(k, "")
	}
	agyDir := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(agyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(agyDir, "antigravity-oauth-token")
	writeToken := func() {
		t.Helper()
		if err := os.WriteFile(tokenFile, []byte(`{"token":{"access_token":"at-1","refresh_token":"rt-1"},"id_token_email":"user@example.com"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	removeToken := func() {
		t.Helper()
		if err := os.Remove(tokenFile); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	check := func(label string, res proto.LauncherCheck, wantOK, wantNotLoggedIn bool, wantAgent string) {
		t.Helper()
		if res.OK != wantOK || res.NotLoggedIn != wantNotLoggedIn {
			t.Fatalf("%s: got %+v, want OK=%v NotLoggedIn=%v", label, res, wantOK, wantNotLoggedIn)
		}
		if wantAgent != "" && res.Agent != wantAgent {
			t.Fatalf("%s: agent=%q, want %q", label, res.Agent, wantAgent)
		}
		if !wantOK && !wantNotLoggedIn && res.Error != "" {
			t.Fatalf("%s: ambiguous state must not set error: %+v", label, res)
		}
	}

	for _, tc := range []struct {
		name    string
		state   string
		err     error
		wantOK  bool
		wantOut bool
	}{
		{"claude logged in", proto.ClaudeLoggedIn, nil, true, false},
		{"claude not logged in", proto.ClaudeNotLoggedIn, nil, false, true},
		{"claude unknown", proto.ClaudeAuthUnknown, nil, false, false},
		{"claude error", "", errors.New("status failed"), false, false},
	} {
		res := cfg.RunAuthOnly(t.Context(), "claude", "claude", func(context.Context, string) (proto.ClaudeAuthStatus, error) {
			return proto.ClaudeAuthStatus{State: tc.state}, tc.err
		}, nil)
		check(tc.name, res, tc.wantOK, tc.wantOut, "claude")
	}

	for _, tc := range []struct {
		name          string
		st            proto.OwnServiceState
		missing       bool
		authoritative bool
		wantOK        bool
		wantOut       bool
	}{
		{"codex signed in", proto.OwnServiceState{Agent: "codex", Own: true, Known: true}, false, true, true, false},
		{"codex signed out", proto.OwnServiceState{Agent: "codex", Own: false, Known: true}, false, true, false, true},
		{"codex missing", proto.OwnServiceState{Agent: "codex", Own: false, Known: true}, true, true, false, false},
		{"codex non-authoritative", proto.OwnServiceState{Agent: "codex", Own: false, Known: true}, false, false, false, false},
		{"codex unknown", proto.OwnServiceState{Agent: "codex", Known: false}, false, true, false, false},
	} {
		res := cfg.RunAuthOnly(t.Context(), "codex", "codex", nil, func(context.Context) (proto.OwnServiceState, bool, bool) {
			return tc.st, tc.missing, tc.authoritative
		})
		check(tc.name, res, tc.wantOK, tc.wantOut, "codex")
	}

	removeToken()
	if signedIn, known := cfg.AgyNativeAuthState("linux"); signedIn || known {
		t.Fatalf("linux missing token = (%v,%v), want unknown", signedIn, known)
	}
	writeToken()
	if signedIn, known := cfg.AgyNativeAuthState("linux"); !signedIn || !known {
		t.Fatalf("linux token file = (%v,%v), want signed in", signedIn, known)
	}
	check("agy token file", cfg.RunAuthOnly(t.Context(), "agy", "agy", nil, nil), true, false, "agy")
	t.Setenv("GEMINI_API_KEY", "test-key")
	if signedIn, known := cfg.AgyNativeAuthState("linux"); !signedIn || !known {
		t.Fatalf("gemini api key = (%v,%v), want signed in", signedIn, known)
	}
	t.Setenv("GEMINI_API_KEY", "")
	removeToken()
	prevStamp := agy.KeychainStampFn
	t.Cleanup(func() { agy.KeychainStampFn = prevStamp })
	agy.KeychainStampFn = func() string { return "keychain:none" }
	if signedIn, known := cfg.AgyNativeAuthState("darwin"); signedIn || !known {
		t.Fatalf("darwin signed out = (%v,%v), want known signed out", signedIn, known)
	}
	agy.KeychainStampFn = func() string { return "keychain:20261130000000Z:20261130010000Z" }
	if signedIn, known := cfg.AgyNativeAuthState("darwin"); !signedIn || !known {
		t.Fatalf("darwin keychain = (%v,%v), want signed in", signedIn, known)
	}
	agy.KeychainStampFn = func() string { return "keychain:none" }
	check("agy ambiguous", cfg.RunAuthOnly(t.Context(), "agy", "agy", nil, nil), false, false, "agy")

	writeToken()
	cfg.managed.SetManaged([]proto.ManagedLauncher{{Name: "agy", Agent: "agy", BaseURL: "https://gw.example", APIKey: "k"}})
	check("managed agy", cfg.RunAuthOnly(t.Context(), "agy", "agy", nil, nil), false, false, "agy")
	cfg.managed.SetManaged(nil)

	t.Setenv("CURSOR_FAKE_STATUS", "Logged in as user@example.com")
	if signedIn, known := cfg.CursorNativeAuthState(t.Context()); !signedIn || !known {
		t.Fatalf("cursor signed in = (%v,%v)", signedIn, known)
	}
	check("cursor signed in", cfg.RunAuthOnly(t.Context(), "cursor", "cursor", nil, nil), true, false, "cursor")
	t.Setenv("CURSOR_FAKE_STATUS", "Not logged in")
	if signedIn, known := cfg.CursorNativeAuthState(t.Context()); signedIn || !known {
		t.Fatalf("cursor signed out = (%v,%v)", signedIn, known)
	}
	check("cursor signed out", cfg.RunAuthOnly(t.Context(), "cursor", "cursor", nil, nil), false, true, "cursor")
	t.Setenv("CURSOR_FAKE_STATUS", "ambiguous output")
	if signedIn, known := cfg.CursorNativeAuthState(t.Context()); signedIn || known {
		t.Fatalf("cursor ambiguous = (%v,%v), want unknown", signedIn, known)
	}
	check("cursor ambiguous", cfg.RunAuthOnly(t.Context(), "cursor", "cursor", nil, nil), false, false, "cursor")
	t.Setenv("CURSOR_API_KEY", "test-key")
	if signedIn, known := cfg.CursorNativeAuthState(t.Context()); !signedIn || !known {
		t.Fatalf("cursor api key = (%v,%v)", signedIn, known)
	}
	check("cursor api key", cfg.RunAuthOnly(t.Context(), "cursor", "cursor", nil, nil), true, false, "cursor")

	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("auth-only checks spawned a model inference process: %v", err)
	}
	args, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(args)), "\n") {
		if line != "status" {
			t.Fatalf("cursor received non-status command %q", line)
		}
	}
}

func TestRunAuthOnlyDeclaredAgentAndProfileRecovery(t *testing.T) {
	home := t.TempDir()
	cfg := testConfig(home, t.TempDir())

	// Fake model executables must never be spawned by auth-only checks.
	bin := t.TempDir()
	marker := filepath.Join(t.TempDir(), "model-process")
	for _, name := range []string{"claude", "codex", "agy"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("HOME", home)
	for _, k := range []string{"GEMINI_API_KEY", "GOOGLE_API_KEY", "ANTIGRAVITY_CLI_CONFIG_DIR"} {
		t.Setenv(k, "")
	}

	// Default agy token for a custom launcher whose declared agent is agy.
	defaultDir := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(defaultDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(defaultDir, "antigravity-oauth-token"), []byte(`{"token":{"access_token":"at-1","refresh_token":"rt-1"},"id_token_email":"user@example.com"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	customAgy := cfg.RunAuthOnly(t.Context(), "custom-agy", "agy", nil, nil)
	if !customAgy.OK || customAgy.NotLoggedIn || customAgy.Agent != "agy" {
		t.Fatalf("custom explicit-agent agy = %+v, want OK", customAgy)
	}
	customClaude := cfg.RunAuthOnly(t.Context(), "custom-claude", "claude", func(context.Context, string) (proto.ClaudeAuthStatus, error) {
		return proto.ClaudeAuthStatus{State: proto.ClaudeLoggedIn}, nil
	}, nil)
	if !customClaude.OK || customClaude.Agent != "claude" {
		t.Fatalf("custom explicit-agent claude = %+v, want OK", customClaude)
	}
	customCodex := cfg.RunAuthOnly(t.Context(), "custom-codex", "codex", nil, func(context.Context) (proto.OwnServiceState, bool, bool) {
		return proto.OwnServiceState{Agent: "codex", Own: true, Known: true}, false, true
	})
	if !customCodex.OK || customCodex.Agent != "codex" {
		t.Fatalf("custom explicit-agent codex = %+v, want OK", customCodex)
	}

	// agy@profile reads the profile's own sign-in state.
	profileRoot := filepath.Join(home, ".persona", "agy-profiles")
	profileData := filepath.Join(profileRoot, "work", "home", ".gemini", "antigravity-cli")
	for _, dir := range []string{profileRoot, filepath.Join(profileRoot, "work"), filepath.Join(profileRoot, "work", "home"), filepath.Join(profileRoot, "work", "home", ".gemini"), profileData} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	registry := `[{"id":"work","display_name":"Work","enabled":true,"priority":10,"created_at":"2026-12-18T00:00:00Z"}]`
	if err := os.WriteFile(filepath.Join(profileRoot, "profiles.json"), []byte(registry), 0o600); err != nil {
		t.Fatal(err)
	}
	profileSignedOut := cfg.RunAuthOnly(t.Context(), "agy@work", "agy", nil, nil)
	if profileSignedOut.OK || !profileSignedOut.NotLoggedIn || profileSignedOut.Agent != "agy" {
		t.Fatalf("agy@work signed out = %+v, want NotLoggedIn", profileSignedOut)
	}
	if err := os.WriteFile(filepath.Join(profileData, "antigravity-oauth-token"), []byte(`{"token":{"access_token":"at-2","refresh_token":"rt-2"},"id_token_email":"profile@example.com"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	profileSignedIn := cfg.RunAuthOnly(t.Context(), "agy@work", "agy", nil, nil)
	if !profileSignedIn.OK || profileSignedIn.NotLoggedIn || profileSignedIn.Agent != "agy" {
		t.Fatalf("agy@work signed in = %+v, want OK", profileSignedIn)
	}

	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("auth-only checks spawned a model inference process: %v", err)
	}
}
