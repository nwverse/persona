package hostproc

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestPowerShellQuote(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"empty", "", "''"},
		{"plain", "plain", "'plain'"},
		{"spaces", `C:\a path\start.sh`, "'C:\\a path\\start.sh'"},
		{"apostrophe", `C:\O'Brien\start.sh`, "'C:\\O''Brien\\start.sh'"},
		{"smart quotes", `C:\‘’‚‛“”\start.sh`, "'C:\\‘‘’’‚‚‛‛“”\\start.sh'"},
		{"dollar", `$HOME\start.sh`, "'$HOME\\start.sh'"},
		{"backtick", "`HOME\\start.sh", "'`HOME\\start.sh'"},
		{"operators", `a&b;c`, "'a&b;c'"},
		{"non-ASCII", `雪😀`, "'雪😀'"},
		{"UNC", `\\server\share\start.sh`, "'\\\\server\\share\\start.sh'"},
		{"drive root", `C:\`, "'C:\\'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := PowerShellQuote(tc.in); got != tc.want {
				t.Fatalf("PowerShellQuote(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestWindowsPaneShellPolicies(t *testing.T) {
	if got := WindowsPaneShellDecision(true, "pwsh.exe", nil, ""); !reflect.DeepEqual(got, []string{WindowsPowerShellPane}) || !PowerShellPane(got...) {
		t.Fatalf("pwsh decision = %q", got)
	}
	if err := WindowsPaneShellError(WindowsPowerShellPane); err != nil {
		t.Fatalf("pwsh should be allowed: %v", err)
	}
	for _, shell := range []string{"bash.exe", "cmd.exe", "powershell.exe", "unknown.exe"} {
		if err := WindowsPaneShellError(WindowsPaneShellDecision(true, shell, nil, "")...); err == nil {
			t.Errorf("accepted %s", shell)
		}
	}
	if got := WindowsPaneShellDecision(true, "", []string{"powershell.exe", "cmd.exe"}, ""); !reflect.DeepEqual(got, []string{WindowsCmdPane}) {
		t.Fatalf("foreground cmd decision = %q", got)
	}
	if got := WindowsAdoptedPaneShells([]string{"bash.exe", "pwsh.exe"}); !PowerShellPane(got...) {
		t.Fatalf("adopted pwsh = %q", got)
	}
	if got := PowerShellStartLine("", `C:\node dir\start.ps1`, "anchor'1"); got != `& 'C:\node dir\start.ps1'; $null = 'anchor''1'` {
		t.Fatalf("PowerShellStartLine = %q", got)
	}
}

func TestPowerShellCommandBuilders(t *testing.T) {
	env := PowerShellManagedEnvironment([]string{"A=1", "B=two=2", "BROKEN"})
	if !strings.HasPrefix(env, "PERSONA_PWSH_RESTORE_ENV=") || !strings.Contains(env, `"A":"1"`) || !strings.Contains(env, `"B":"two=2"`) {
		t.Fatalf("PowerShellManagedEnvironment = %q", env)
	}
	scriptPath := filepath.Join(t.TempDir(), "start-1.ps1")
	script := PowerShellStartScript(scriptPath, "claude --version", "# prelude\n", []string{"FOO"})
	for _, want := range []string{"Remove-Item -LiteralPath " + PowerShellQuote(scriptPath) + " -Force", "'FOO'", "'PERSONA_HOME'", "__PERSONA_START_EXIT__:start-1.ps1:"} {
		if !strings.Contains(script, want) {
			t.Errorf("PowerShellStartScript missing %q", want)
		}
	}
	proc := PowerShellProcessScript("claude --version")
	if !strings.Contains(proc, powerShellRestoreManagedEnv) || !strings.Contains(proc, "exit $LASTEXITCODE") {
		t.Fatalf("PowerShellProcessScript = %q", proc)
	}
	probe := PowerShellProbeScript("claude", []string{"--version"})
	if !strings.Contains(probe, "function claude { __persona_report 'claude' $args }") || !strings.Contains(probe, "Get-Command -Name 'claude'") {
		t.Fatalf("PowerShellProbeScript = %q", probe)
	}
	home := filepath.Join(t.TempDir(), "Home")
	assistant := filepath.Join(home, ".persona", "assistant")
	if got := ClaudeHomeStartDirectory("windows", "claude", home, home, assistant); got != assistant {
		t.Fatalf("ClaudeHomeStartDirectory(windows, claude, home) = %q, want %q", got, assistant)
	}
	if got := ClaudeHomeStartDirectory("linux", "claude", home, home, assistant); got != home {
		t.Fatalf("ClaudeHomeStartDirectory(linux, claude, home) = %q, want %q", got, home)
	}
	if err := WindowsClassicTerminalGuard(context.Background(), "bash.exe", nil, nil); err == nil {
		t.Fatal("guard accepted relative/non-pwsh shell")
	}
	reloads := 0
	absPwsh := filepath.Join(t.TempDir(), "pwsh.exe")
	if err := WindowsClassicTerminalGuard(context.Background(), absPwsh,
		func(p string) (string, error) { return p, nil },
		func(context.Context) error { reloads++; return nil }); err != nil || reloads != 1 {
		t.Fatalf("guard valid pwsh: err=%v reloads=%d", err, reloads)
	}
	wantErr := errors.New("reload failed")
	if err := WindowsClassicTerminalGuard(context.Background(), absPwsh,
		func(p string) (string, error) { return p, nil },
		func(context.Context) error { return wantErr }); !errors.Is(err, wantErr) {
		t.Fatalf("guard reload error = %v, want %v", err, wantErr)
	}
}
