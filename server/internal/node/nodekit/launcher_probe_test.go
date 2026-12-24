package nodekit

import (
	"context"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// What a file takes out of the environment it was given is not the agent's, however the function set it (#40403).
func TestLauncherProbeOverWhatAFileDrops(t *testing.T) {
	fn := map[string]string{"A": "fn", "B": "fn"}
	shell := map[string]string{"A": "sh", "C": "sh"}
	text := func(head string) (string, error) { return head, nil } // the path is the text
	for _, c := range []struct {
		name, head   string
		script, want map[string]string
		gone         []string
		unsure       bool
	}{
		{name: "nothing", head: `exec claude "$@"`, want: fn},
		{name: "unset", head: "unset A B\nexec claude \"$@\"", want: map[string]string{}, gone: []string{"A"}, unsure: true},
		{name: "unset in a branch", head: "if [ -n \"$X\" ]; then unset A; fi\nexec claude \"$@\"", want: map[string]string{"B": "fn"}, gone: []string{"A"}, unsure: true},
		{name: "env -u", head: `exec env -u A claude "$@"`, want: map[string]string{"B": "fn"}, gone: []string{"A"}, unsure: true},
		{name: "env -u joined and --unset=", head: `exec /usr/bin/env -uA --unset=B claude "$@"`, want: map[string]string{}, gone: []string{"A"}, unsure: true},
		{name: "env -i", head: `exec env -i claude "$@"`, want: map[string]string{}, gone: []string{"A", "C"}, unsure: true},
		{name: "exec -c", head: `exec -c claude "$@"`, want: map[string]string{}, gone: []string{"A", "C"}, unsure: true},
		{name: "env -i, then set", head: `exec env -i A=new claude "$@"`, script: map[string]string{"A": "new"}, want: map[string]string{"A": "new"}, gone: []string{"C"}, unsure: true},
		{name: "env -i, then set to what the text does not say", head: `exec env -i A="$X" claude "$@"`, want: map[string]string{}, gone: []string{"C"}, unsure: true},
		{name: "unset, then set again", head: "unset A\nexport A=new\nexec claude \"$@\"", script: map[string]string{"A": "new"}, want: map[string]string{"A": "new", "B": "fn"}, unsure: true},
		{name: "set over by the file", head: `A=new exec claude "$@"`, script: map[string]string{"A": "new"}, want: map[string]string{"A": "new", "B": "fn"}},
		{name: "set to what the text does not say", head: `C="$HOME/bin:$C" exec claude "$@"`, want: fn, unsure: true},
		{name: "env -i, then passed on", head: `exec env -i A="$A" C="$C" claude "$@"`, want: map[string]string{}, unsure: true},
		{name: "a comment and another command's env -i", head: "# unset B\nT=$(env -i helper)\nenv -u B helper\nexec claude \"$@\"", want: fn},
	} {
		t.Run(c.name, func(t *testing.T) {
			over, gone, unsure := LauncherProbeOver(fn, c.script, shell, nil, text, "#!/bin/sh\n"+c.head)
			if !maps.Equal(over, c.want) || !slices.Equal(gone, c.gone) || unsure != c.unsure {
				t.Errorf("env %v, unset %v, unsure %v", over, gone, unsure)
			}
		})
	}
}

// A launcher the shell finds as a file is reported, never run, whether the shell finds it for the name itself or a
// launcher's function forwards to it (`function mycc { command mycc "$@"; }`, #40403).
func TestLauncherProbeDoesNotRunAFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("bash and zsh login shells: a Windows node probes with PowerShell")
	}
	probeArgs := []string{"--model", "m-1"}
	command := "mycc --model m-1"
	for _, shell := range []string{"bash", "zsh"} {
		t.Run(shell, func(t *testing.T) {
			path, err := exec.LookPath(shell)
			if err != nil {
				t.Skip("no " + shell)
			}
			// run runs mycc's probe in shell with defs in its rc file and, on PATH, a script mycc and a fake claude that
			// record each run; neither may run. err is the probe shell's: the launcher's own exit status.
			run := func(t *testing.T, defs string) (report, script string, err error) {
				t.Helper()
				home := t.TempDir()
				bin := filepath.Join(home, "bin")
				if err := os.Mkdir(bin, 0o700); err != nil {
					t.Fatal(err)
				}
				for name, body := range map[string]string{
					"claude":  "#!/bin/sh\necho claude >> \"$HOME/runs\"\n",
					"mycc":    "#!/bin/sh\necho mycc >> \"$HOME/runs\"\nexec claude \"$@\"\n",
					"mytoken": "#!/bin/sh\necho token-from-helper\n",
				} {
					if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o700); err != nil {
						t.Fatal(err)
					}
				}
				rc := "export PATH=\"$HOME/bin:$PATH\"\nexport MYCC_FROM_RC=1\nexport ANTHROPIC_MODEL=from-the-rc\n" + defs + "\n"
				if err := os.WriteFile(filepath.Join(home, map[string]string{"bash": ".bashrc", "zsh": ".zshrc"}[shell]), []byte(rc), 0o600); err != nil {
					t.Fatal(err)
				}
				cmd := exec.CommandContext(context.Background(), path, "-ic", LauncherProbeScript("mycc", command))
				cmd.Env = []string{"HOME=" + home, "ZDOTDIR=" + home, "PATH=/usr/bin:/bin", "USER=tester", "TERM=dumb"}
				out, err := cmd.Output()
				if runs, _ := os.ReadFile(filepath.Join(home, "runs")); len(runs) != 0 {
					t.Errorf("the probe ran: %q", runs)
				}
				return string(out), filepath.Join(bin, "mycc"), err
			}
			probe := func(t *testing.T, defs string) (agent, file string, args []string, env, base map[string]string, unset []string, called bool, script string) {
				t.Helper()
				report, script, err := run(t, defs)
				if err != nil {
					t.Fatalf("%v:\n%s", err, report)
				}
				agent, file, args, env, base, unset, called = ParseLauncherProbe(report)
				return agent, file, args, env, base, unset, called, script
			}

			t.Run("the shell finds the file", func(t *testing.T) {
				agent, file, args, env, base, _, called, script := probe(t, "")
				if agent != "" || file != script || called || len(args) != 0 || len(env) != 0 || base["MYCC_FROM_RC"] != "1" {
					t.Fatalf("agent %q, file %q, called %v, args %q, env %q", agent, file, called, args, env)
				}
			})

			t.Run("a function forwards arguments and environment", func(t *testing.T) {
				agent, file, args, env, base, unset, called, script := probe(t, `function mycc {
  export ANTHROPIC_AUTH_TOKEN=from-the-function
  unset MYCC_FROM_RC ANTHROPIC_MODEL
  MYCC_PREFIX=1 ANTHROPIC_BASE_URL=https://gw.example.com command mycc --teammate-mode in-process "$@"
}`)
				want := append([]string{"--teammate-mode", "in-process"}, probeArgs...)
				if agent != "" || file != script || !called || !slices.Equal(args, want) {
					t.Fatalf("agent %q, file %q, called %v, args %q", agent, file, called, args)
				}
				if env["ANTHROPIC_AUTH_TOKEN"] != "from-the-function" || env["ANTHROPIC_BASE_URL"] != "https://gw.example.com" || env["MYCC_PREFIX"] != "1" {
					t.Errorf("env %q", env)
				}
				if base["MYCC_FROM_RC"] != "1" || !slices.Equal(unset, []string{"ANTHROPIC_MODEL", "MYCC_FROM_RC"}) {
					t.Errorf("unset %q", unset)
				}
				// The file's own values go over the function's, and what it sets again is no longer taken away.
				over, still, _ := LauncherProbeOver(env, map[string]string{"ANTHROPIC_MODEL": "from-the-file", "MYCC_PREFIX": "2"}, base, unset, nil)
				if over["ANTHROPIC_AUTH_TOKEN"] != "from-the-function" || over["ANTHROPIC_MODEL"] != "from-the-file" || over["MYCC_PREFIX"] != "2" ||
					!slices.Equal(still, []string{"MYCC_FROM_RC"}) {
					t.Errorf("over %q, unset %q", over, still)
				}
			})

			t.Run("a function passes no arguments", func(t *testing.T) {
				_, file, args, _, _, _, called, script := probe(t, `function mycc { command mycc; }`)
				if file != script || !called || len(args) != 0 {
					t.Fatalf("file %q, called %v, args %q", file, called, args)
				}
			})

			t.Run("a call of the same name after an agent", func(t *testing.T) {
				agent, file, args, _, _, _, called, script := probe(t, `function mycc { (claude --version); command mycc "$@"; }`)
				if agent != "" || file != script || !called || !slices.Equal(args, probeArgs) {
					t.Fatalf("agent %q, file %q, called %v, args %q", agent, file, called, args)
				}
			})

			t.Run("an agent after a call of the same name", func(t *testing.T) {
				agent, file, args, _, _, _, called, _ := probe(t, `function mycc { (command mycc warm-up); claude "$@"; }`)
				if agent != "claude" || file != "" || called || !slices.Equal(args, probeArgs) {
					t.Fatalf("agent %q, file %q, called %v, args %q", agent, file, called, args)
				}
			})

			for _, call := range []string{`command -p mycc "$@"`, `command -- mycc "$@"`, `command -p -- mycc "$@"`} {
				t.Run(call, func(t *testing.T) {
					_, file, args, _, _, _, called, script := probe(t, "function mycc { "+call+"; }")
					if file != script || !called || !slices.Equal(args, probeArgs) {
						t.Errorf("file %q, called %v, args %q", file, called, args)
					}
				})
			}

			for _, call := range []string{`command -- claude "$@"`, `command -p env A=1 claude "$@"`} {
				t.Run(call, func(t *testing.T) {
					agent, _, args, _, _, _, _, _ := probe(t, "function mycc { "+call+"; }")
					if agent != "claude" || !slices.Equal(args, probeArgs) {
						t.Errorf("agent %q, args %q", agent, args)
					}
				})
			}

			t.Run("a lookup of its own name is the shell's", func(t *testing.T) {
				agent, _, _, env, _, _, _, script := probe(t,
					`function mycc { unset -f mycc; ANTHROPIC_BASE_URL=$(command -v mycc) claude "$@"; }`)
				if agent != "claude" || env["ANTHROPIC_BASE_URL"] != script {
					t.Fatalf("agent %q, found %q", agent, env["ANTHROPIC_BASE_URL"])
				}
			})

			t.Run("a launcher that narrowed PATH", func(t *testing.T) {
				_, file, _, _, _, _, called, script := probe(t, `function mycc { local PATH="$HOME/bin"; command mycc "$@"; }`)
				if file != script || !called {
					t.Fatalf("file %q, called %v", file, called)
				}
			})

			// A report captured by the launcher would put the probe shell's environment, keys and all, in its variables.
			t.Run("captured output then an agent", func(t *testing.T) {
				report, _, err := run(t, `function mycc { local x; x=$(command mycc url); ANTHROPIC_BASE_URL=$x claude "$@"; }`)
				agent, file, _, env, _, _, _ := ParseLauncherProbe(report)
				if err != nil || agent != "claude" || file != "" || env["ANTHROPIC_BASE_URL"] != "" {
					t.Fatalf("agent %q, file %q, URL %q (%v)", agent, file, env["ANTHROPIC_BASE_URL"], err)
				}
				lines := 0
				for _, line := range strings.Split(report, "\n") {
					if strings.HasPrefix(line, LauncherProbeMarker) {
						lines++
					}
				}
				if n := strings.Count(report, LauncherProbeMarker); n != lines {
					t.Errorf("the report is inside a value: %d markers on %d lines", n, lines)
				}
			})

			t.Run("captured output and no agent", func(t *testing.T) {
				for _, body := range []string{`local x; x=$(command mycc url)`, `command mycc url | cat`} {
					report, _, _ := run(t, "function mycc { "+body+"; }") // the launcher's own exit status is left as it is
					if agent, file, _, _, _, _, _ := ParseLauncherProbe(report); agent != "" || file != "" {
						t.Errorf("%s: agent %q, file %q", body, agent, file)
					}
				}
			})

			t.Run("a background process does not hold the probe", func(t *testing.T) {
				start := time.Now()
				_, file, _, _, _, _, called, script := probe(t, `function mycc { sleep 5 >/dev/null 2>&1 & command mycc "$@"; }`)
				if file != script || !called || time.Since(start) > 4*time.Second {
					t.Fatalf("file %q, called %v after %v", file, called, time.Since(start))
				}
			})

			t.Run("another command runs through command first", func(t *testing.T) {
				agent, file, args, env, _, _, _, _ := probe(t,
					`function mycc { local token; token=$(command mytoken); env ANTHROPIC_AUTH_TOKEN=$token claude "$@"; }`)
				if agent != "claude" || file != "" || env["ANTHROPIC_AUTH_TOKEN"] != "token-from-helper" || !slices.Equal(args, probeArgs) {
					t.Fatalf("agent %q, file %q, args %q, token %q", agent, file, args, env["ANTHROPIC_AUTH_TOKEN"])
				}
			})
		})
	}
}
