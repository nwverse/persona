package setupservice

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/managerconf"
)

func TestManagerLogSystemd241AndFallbacks(t *testing.T) {
	// Realistic systemd 241 `systemctl --user show` shape: no *File / *FileToAppend properties.
	const (
		show241Append   = "LoadState=loaded\nNeedDaemonReload=no\nStandardOutput=append\nStandardError=append\n"
		show241File     = "LoadState=loaded\nNeedDaemonReload=no\nStandardOutput=file\nStandardError=file\n"
		show241Journal  = "LoadState=loaded\nNeedDaemonReload=no\nStandardOutput=journal\nStandardError=inherit\n"
		show241Reload   = "LoadState=loaded\nNeedDaemonReload=yes\nStandardOutput=append\nStandardError=append\n"
		show241NotFound = "LoadState=not-found\nNeedDaemonReload=no\nStandardOutput=journal\nStandardError=inherit\n"
	)

	catUnit := func(unitPath, logPath, dropIn string) string {
		esc := strings.ReplaceAll(logPath, "%", "%%")
		out := "# " + unitPath + "\n[Service]\nStandardOutput=append:" + esc + "\nStandardError=append:" + esc + "\n"
		if dropIn != "" {
			out += "\n# " + unitPath + ".d/10-override.conf\n" + dropIn + "\n"
		}
		return out
	}

	t.Run("darwin always points to expected manager.log", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), ".persona")
		expected := managerconf.BuiltinLogPath(root)
		m := NewManager(ManagerDeps{SetupServiceEnv: SetupServiceEnv{GOOS: "darwin", Root: root, Lang: i18n.En}})
		got := m.managerLog(context.Background())
		if !strings.Contains(got, expected) || strings.Contains(got, "journalctl") {
			t.Fatalf("managerLog = %q, want %q", got, expected)
		}
	})

	t.Run("linux systemd 241 shape confirms expected manager.log including %% escape", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "50%data", ".persona")
		expected := managerconf.BuiltinLogPath(root)
		m := NewManager(ManagerDeps{SetupServiceEnv: SetupServiceEnv{
			GOOS: "linux",
			Root: root,
			Lang: i18n.En,
			Run: func(_ context.Context, _ []string, name string, args ...string) ([]byte, error) {
				if name != "systemctl" || len(args) < 2 {
					return nil, errors.New("unexpected command")
				}
				switch args[1] {
				case "show":
					if strings.Contains(strings.Join(args, " "), "File") {
						t.Fatalf("show args must not query non-existent *File properties: %v", args)
					}
					return []byte(show241Append), nil
				case "cat":
					return []byte(catUnit("/home/tester/.config/systemd/user/persona-manager-assistant.service", expected, "")), nil
				default:
					return nil, errors.New("unexpected systemctl subcommand")
				}
			},
		}})
		got := m.managerLog(context.Background())
		if !strings.Contains(got, expected) || strings.Contains(got, "journalctl") {
			t.Fatalf("managerLog = %q, want expected log path %q", got, expected)
		}
	})

	t.Run("linux falls through to legacy manager unit when canonical unit is not-found", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), ".persona")
		expected := managerconf.BuiltinLogPath(root)
		m := NewManager(ManagerDeps{SetupServiceEnv: SetupServiceEnv{
			GOOS: "linux",
			Root: root,
			Lang: i18n.En,
			Run: func(_ context.Context, _ []string, _ string, args ...string) ([]byte, error) {
				unit := args[len(args)-1]
				if args[1] == "show" {
					if unit == "persona-manager-assistant.service" {
						return []byte(show241NotFound), nil
					}
					return []byte(show241Append), nil
				}
				return []byte(catUnit("/home/tester/.config/systemd/user/"+unit, expected, "")), nil
			},
		}})
		got := m.managerLog(context.Background())
		if !strings.Contains(got, expected) || strings.Contains(got, "journalctl") {
			t.Fatalf("managerLog = %q, want expected log path %q", got, expected)
		}
	})

	t.Run("rewritten target, drop-in override, overwrite mode, journald, reload-needed, errors, and oversized cat fall back to journalctl", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			showOut string
			showErr error
			catFn   func(expected, outside string) (string, error)
		}{
			{
				name:    "append mode with rewritten outside path rejected",
				showOut: show241Append,
				catFn: func(_, outside string) (string, error) {
					return catUnit("/home/tester/.config/systemd/user/persona-manager-assistant.service", outside, ""), nil
				},
			},
			{
				name:    "drop-in overrides StandardError to outside path",
				showOut: show241Append,
				catFn: func(expected, outside string) (string, error) {
					return catUnit("/home/tester/.config/systemd/user/persona-manager-assistant.service", expected, "[Service]\nStandardError=append:"+outside), nil
				},
			},
			{
				name:    "overwrite file mode rejected",
				showOut: show241File,
			},
			{
				name:    "pre-240 or journald unit",
				showOut: show241Journal,
			},
			{
				name:    "NeedDaemonReload=yes rejected",
				showOut: show241Reload,
			},
			{
				name:    "systemctl show error",
				showErr: errors.New("exit status 1"),
			},
			{
				name:    "systemctl cat error",
				showOut: show241Append,
				catFn:   func(string, string) (string, error) { return "", errors.New("exit status 1") },
			},
			{
				name:    "systemctl cat output exceeds BuiltinSystemdCatMaxBytes",
				showOut: show241Append,
				catFn: func(expected, _ string) (string, error) {
					pad := strings.Repeat("# padding\n", managerconf.BuiltinSystemdCatMaxBytes/10+10)
					return catUnit("/home/tester/.config/systemd/user/persona-manager-assistant.service", expected, "") + pad, nil
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				root := filepath.Join(t.TempDir(), ".persona")
				expected := managerconf.BuiltinLogPath(root)
				outside := filepath.Join(t.TempDir(), "other.log")
				m := NewManager(ManagerDeps{SetupServiceEnv: SetupServiceEnv{
					GOOS: "linux",
					Root: root,
					Lang: i18n.En,
					Run: func(_ context.Context, _ []string, _ string, args ...string) ([]byte, error) {
						if args[1] == "show" {
							return []byte(tc.showOut), tc.showErr
						}
						if tc.catFn == nil {
							t.Fatalf("unexpected systemctl cat call for case %q", tc.name)
						}
						out, err := tc.catFn(expected, outside)
						return []byte(out), err
					},
				}})
				got := m.managerLog(context.Background())
				if !strings.Contains(got, "journalctl --user -u persona-manager-assistant") || strings.Contains(got, outside) {
					t.Fatalf("managerLog = %q, want journalctl fallback", got)
				}
			})
		}
	})
}
