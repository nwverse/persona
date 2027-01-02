package classic

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
)

// restingHost is a host of f's herdr whose shell pids are this machine's, with procs as its process table.
func restingHost(f *fakeHerdr, procs hostproc.Lister) *Host {
	return NewHost(&herdr.Client{Socket: f.sock}, nil, WithProcLister(procs),
		WithTranslatePID(func(_ *herdr.Client, pid int) (int, bool) { return pid, true }))
}

func TestHerdrPaneShellAtRest(t *testing.T) {
	const shell = 4100
	for _, tc := range []struct {
		name  string
		info  map[string]any
		procs map[int]hostproc.Proc
		want  bool
	}{
		{"shell alone, no shell pid", map[string]any{"foreground_processes": []any{
			map[string]any{"pid": 1, "name": "zsh", "argv0": "-zsh"}}}, nil, true},
		{"argv only (herdr 0.9.5+)", map[string]any{"foreground_processes": []any{
			map[string]any{"pid": 1, "name": "", "argv": []any{"bash"}}}}, nil, true},
		{"nothing in front", map[string]any{"foreground_processes": []any{}}, nil, false},
		{"editor in front", map[string]any{"foreground_processes": []any{
			map[string]any{"pid": 1, "name": "zsh", "argv0": "-zsh"}, map[string]any{"pid": 2, "name": "vim", "argv0": "vim"}}}, nil, false},
		{"shell running a command", map[string]any{"foreground_processes": []any{
			map[string]any{"pid": 1, "name": "bash", "argv0": "bash", "argv": []any{"bash", "-c", "make watch"}}}}, nil, false},
		{"shell running a script", map[string]any{"foreground_processes": []any{
			map[string]any{"pid": 1, "name": "bash", "argv0": "bash", "argv": []any{"bash", "build.sh"}}}}, nil, false},
		{"background job behind the shell", map[string]any{"shell_pid": shell, "foreground_processes": []any{
			map[string]any{"pid": shell, "name": "zsh", "argv0": "-zsh"}}},
			map[int]hostproc.Proc{shell: hostproc.NewProc(1, "", "zsh"), shell + 1: hostproc.NewProc(shell, "", "sleep")}, false},
		{"stopped job behind the shell", map[string]any{"shell_pid": shell, "foreground_processes": []any{
			map[string]any{"pid": shell, "name": "zsh", "argv0": "-zsh"}}},
			map[int]hostproc.Proc{shell: hostproc.NewProc(1, "", "zsh"), shell + 2: hostproc.NewProc(shell, "", "vim")}, false},
		{"only a prompt helper behind the shell", map[string]any{"shell_pid": shell, "foreground_processes": []any{
			map[string]any{"pid": shell, "name": "zsh", "argv0": "-zsh"}}},
			map[int]hostproc.Proc{shell: hostproc.NewProc(1, "", "zsh"), shell + 3: hostproc.NewProc(shell, "", "gitstatusd-linu")}, true},
		{"grandchild of another process", map[string]any{"shell_pid": shell, "foreground_processes": []any{
			map[string]any{"pid": shell, "name": "zsh", "argv0": "-zsh"}}},
			map[int]hostproc.Proc{shell: hostproc.NewProc(1, "", "zsh"), 9000: hostproc.NewProc(1, "", "node")}, true},
		{"shell pid not on this machine", map[string]any{"shell_pid": shell, "foreground_processes": []any{
			map[string]any{"pid": shell, "name": "zsh", "argv0": "-zsh"}}},
			map[int]hostproc.Proc{1: hostproc.NewProc(0, "", "init")}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			f.reply("pane.process_info", map[string]any{"process_info": tc.info})
			h := restingHost(f, func(context.Context) (map[int]hostproc.Proc, error) {
				if tc.procs == nil {
					t.Error("read the process table without a shell pid")
				}
				return tc.procs, nil
			})
			got, err := h.PaneShellAtRest(t.Context(), host.ParsePane("w1:p1"))
			if err != nil || got != tc.want {
				t.Fatalf("PaneShellAtRest = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

// A process table that cannot be read is an error, never "at rest".
func TestHerdrPaneShellAtRestProcessTableError(t *testing.T) {
	f := newFakeHerdr(t)
	f.reply("pane.process_info", map[string]any{"process_info": map[string]any{"shell_pid": 4100, "foreground_processes": []any{
		map[string]any{"pid": 4100, "name": "zsh", "argv0": "-zsh"}}}})
	h := restingHost(f, func(context.Context) (map[int]hostproc.Proc, error) {
		return nil, errors.New("no process table")
	})
	if got, err := h.PaneShellAtRest(t.Context(), host.ParsePane("w1:p1")); err == nil || got {
		t.Fatalf("PaneShellAtRest = %v, %v; want an error", got, err)
	}
}

func TestHerdrPaneShellAtRestWindows(t *testing.T) {
	const shell = 4100
	for _, tc := range []struct {
		name  string
		info  map[string]any
		procs map[int]hostproc.Proc
		want  bool
	}{
		{
			"pwsh with childless OpenConsole helper",
			map[string]any{"shell_pid": shell, "foreground_processes": []any{
				map[string]any{"pid": shell, "name": "pwsh.exe", "argv": []any{`C:\Program Files\PowerShell\7\pwsh.exe`, "-NoLogo"}},
			}},
			map[int]hostproc.Proc{
				shell:     hostproc.NewProc(100, "", "pwsh.exe"),
				shell + 1: hostproc.NewProc(shell, "", "OpenConsole.exe"),
			},
			true,
		},
		{
			"pwsh with childless conhost helper",
			map[string]any{"shell_pid": shell, "foreground_processes": []any{
				map[string]any{"pid": shell, "name": "pwsh.exe", "argv": []any{"pwsh.exe", "-Interactive"}},
			}},
			map[int]hostproc.Proc{
				shell:     hostproc.NewProc(100, "", "pwsh.exe"),
				shell + 1: hostproc.NewProc(shell, "", "conhost.exe"),
			},
			true,
		},
		{
			"pwsh with OpenConsole that owns a running child is busy",
			map[string]any{"shell_pid": shell, "foreground_processes": []any{
				map[string]any{"pid": shell, "name": "pwsh.exe", "argv": []any{"pwsh.exe"}},
			}},
			map[int]hostproc.Proc{
				shell:     hostproc.NewProc(100, "", "pwsh.exe"),
				shell + 1: hostproc.NewProc(shell, "", "OpenConsole.exe"),
				shell + 2: hostproc.NewProc(shell+1, "", "node.exe"),
			},
			false,
		},
		{
			"pwsh with codex child alongside OpenConsole is busy",
			map[string]any{"shell_pid": shell, "foreground_processes": []any{
				map[string]any{"pid": shell, "name": "pwsh.exe", "argv": []any{"pwsh.exe"}},
			}},
			map[int]hostproc.Proc{
				shell:     hostproc.NewProc(100, "", "pwsh.exe"),
				shell + 1: hostproc.NewProc(shell, "", "OpenConsole.exe"),
				shell + 2: hostproc.NewProc(shell, "", "codex.exe"),
			},
			false,
		},
		{
			"Windows PowerShell and cmd idle shells",
			map[string]any{"shell_pid": shell, "foreground_processes": []any{
				map[string]any{"pid": shell, "name": "powershell.exe", "argv": []any{`C:\Windows\System32\WindowsPowerShell\v1.0\POWERSHELL.EXE`, "-NoLogo", "-ExecutionPolicy", "Bypass"}},
			}},
			map[int]hostproc.Proc{shell: hostproc.NewProc(100, "", "powershell.exe")},
			true,
		},
		{
			"idle cmd.exe shell",
			map[string]any{"shell_pid": shell, "foreground_processes": []any{
				map[string]any{"pid": shell, "name": "cmd.exe", "argv": []any{`C:\Windows\System32\cmd.exe`}},
			}},
			map[int]hostproc.Proc{shell: hostproc.NewProc(100, "", "cmd.exe")},
			true,
		},
		{
			"pwsh running -Command is busy",
			map[string]any{"shell_pid": shell, "foreground_processes": []any{
				map[string]any{"pid": shell, "name": "pwsh.exe", "argv": []any{"pwsh.exe", "-Command", "Start-Sleep 60"}},
			}},
			map[int]hostproc.Proc{shell: hostproc.NewProc(100, "", "pwsh.exe")},
			false,
		},
		{
			"empty foreground with live idle pwsh shell_pid and OpenConsole",
			map[string]any{"shell_pid": shell, "foreground_processes": []any{}},
			map[int]hostproc.Proc{
				shell:     hostproc.NewProc(100, "", "pwsh.exe"),
				shell + 1: hostproc.NewProc(shell, "", "OpenConsole.exe"),
			},
			true,
		},
		{
			"empty foreground with live pwsh running codex is busy",
			map[string]any{"shell_pid": shell, "foreground_processes": []any{}},
			map[int]hostproc.Proc{
				shell:     hostproc.NewProc(100, "", "pwsh.exe"),
				shell + 1: hostproc.NewProc(shell, "", "codex.exe"),
			},
			false,
		},
		{
			"empty foreground with missing shell_pid fails closed",
			map[string]any{"shell_pid": shell, "foreground_processes": []any{}},
			map[int]hostproc.Proc{100: hostproc.NewProc(1, "", "herdr.exe")},
			false,
		},
		{
			"empty foreground with non-shell shell_pid fails closed",
			map[string]any{"shell_pid": shell, "foreground_processes": []any{}},
			map[int]hostproc.Proc{shell: hostproc.NewProc(100, "", "codex.exe")},
			false,
		},
		{
			"zero shell_pid still checks foreground shell children on Windows",
			map[string]any{"foreground_processes": []any{
				map[string]any{"pid": shell, "name": "pwsh.exe"},
			}},
			map[int]hostproc.Proc{
				shell:     hostproc.NewProc(100, "", "pwsh.exe"),
				shell + 1: hostproc.NewProc(shell, "", "ping.exe"),
			},
			false,
		},
		{
			"foreground with pwsh and OpenConsole together is at rest",
			map[string]any{"shell_pid": shell, "foreground_processes": []any{
				map[string]any{"pid": shell, "name": "pwsh.exe"},
				map[string]any{"pid": shell + 1, "name": "OpenConsole.exe"},
			}},
			map[int]hostproc.Proc{
				shell:     hostproc.NewProc(100, "", "pwsh.exe"),
				shell + 1: hostproc.NewProc(shell, "", "OpenConsole.exe"),
			},
			true,
		},
		{
			"foreground with OpenConsole alone fails closed",
			map[string]any{"shell_pid": shell, "foreground_processes": []any{
				map[string]any{"pid": shell + 1, "name": "OpenConsole.exe"},
			}},
			map[int]hostproc.Proc{
				shell:     hostproc.NewProc(100, "", "pwsh.exe"),
				shell + 1: hostproc.NewProc(shell, "", "OpenConsole.exe"),
			},
			false,
		},
		{
			"zero shell_pid checks every foreground shell on Windows",
			map[string]any{"foreground_processes": []any{
				map[string]any{"pid": shell, "name": "pwsh.exe"},
				map[string]any{"pid": shell + 10, "name": "pwsh.exe"},
			}},
			map[int]hostproc.Proc{
				shell:      hostproc.NewProc(100, "", "pwsh.exe"),
				shell + 10: hostproc.NewProc(100, "", "pwsh.exe"),
				shell + 11: hostproc.NewProc(shell+10, "", "codex.exe"),
			},
			false,
		},
		{
			"non-empty foreground missing from process table fails closed on Windows",
			map[string]any{"shell_pid": shell, "foreground_processes": []any{
				map[string]any{"pid": shell, "name": "pwsh.exe"},
			}},
			map[int]hostproc.Proc{
				100: hostproc.NewProc(1, "", "herdr.exe"),
			},
			false,
		},
		{
			"foreground OpenConsole with child process is busy on Windows",
			map[string]any{"shell_pid": shell, "foreground_processes": []any{
				map[string]any{"pid": shell, "name": "pwsh.exe"},
				map[string]any{"pid": shell + 20, "name": "OpenConsole.exe"},
			}},
			map[int]hostproc.Proc{
				shell:      hostproc.NewProc(100, "", "pwsh.exe"),
				shell + 20: hostproc.NewProc(100, "", "OpenConsole.exe"),
				shell + 21: hostproc.NewProc(shell+20, "", "node.exe"),
			},
			false,
		},
		{
			"foreground OpenConsole without pid fails closed on Windows",
			map[string]any{"shell_pid": shell, "foreground_processes": []any{
				map[string]any{"pid": shell, "name": "pwsh.exe"},
				map[string]any{"pid": 0, "name": "OpenConsole.exe"},
			}},
			map[int]hostproc.Proc{
				shell: hostproc.NewProc(100, "", "pwsh.exe"),
			},
			false,
		},
		{
			"zero shell_pid with zero foreground pid fails closed on Windows",
			map[string]any{"foreground_processes": []any{
				map[string]any{"pid": 0, "name": "pwsh.exe"},
			}},
			map[int]hostproc.Proc{
				shell: hostproc.NewProc(100, "", "pwsh.exe"),
			},
			false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			f.reply("pane.process_info", map[string]any{"process_info": tc.info})
			h := restingHost(f, func(context.Context) (map[int]hostproc.Proc, error) {
				return tc.procs, nil
			})
			got, err := h.paneShellAtRest(t.Context(), host.ParsePane("w1:p1"), true)
			if err != nil || got != tc.want {
				t.Fatalf("paneShellAtRest(windows=true) = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestHerdrPaneShellAtRestNilTranslatePIDDoesNotPanic(t *testing.T) {
	f := newFakeHerdr(t)
	f.reply("pane.process_info", map[string]any{"process_info": map[string]any{
		"shell_pid":            4100,
		"foreground_processes": []any{map[string]any{"pid": 4100, "name": "zsh", "argv0": "-zsh"}},
	}})
	h := NewHost(&herdr.Client{Socket: f.sock}, nil, WithProcLister(func(context.Context) (map[int]hostproc.Proc, error) {
		return map[int]hostproc.Proc{4100: hostproc.NewProc(1, "", "zsh")}, nil
	}))
	got, err := h.PaneShellAtRest(t.Context(), host.ParsePane("w1:p1"))
	if err != nil || !got {
		t.Fatalf("PaneShellAtRest = %v, %v; want true, nil", got, err)
	}
}
