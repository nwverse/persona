package probe

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type fakeDirEntry struct{ name string }

func (f fakeDirEntry) Name() string               { return f.name }
func (f fakeDirEntry) IsDir() bool                { return false }
func (f fakeDirEntry) Type() os.FileMode          { return 0 }
func (f fakeDirEntry) Info() (os.FileInfo, error) { return nil, nil }

func TestMachineServicesLinuxListAndProtection(t *testing.T) {
	runner := machineServiceRunner{
		goos: "linux",
		now:  func() time.Time { return time.Unix(1700000000, 0) },
		lookPath: func(bin string) (string, error) {
			return "/usr/bin/" + bin, nil
		},
		run: func(_ context.Context, _ int, name string, args ...string) ([]byte, bool, error) {
			switch name {
			case "systemctl":
				return []byte(strings.Join([]string{
					"redis.service loaded active running Redis server",
					"broken.service loaded failed failed Broken worker",
					"personad-node.service loaded active running Persona Node",
					"personad.socket loaded active listening Persona Hub Socket",
					"idle.service loaded inactive dead Idle batch job",
				}, "\n")), false, nil
			case "docker":
				return []byte(strings.Join([]string{
					"abcdef1234567890\t/my-web\tnginx:1.27\trunning\tUp 2 hours",
					"1122334455667788\t/persona-postgres\tpostgres:18\trunning\tUp 5 days",
					"9988776655443322\t/job-runner\talpine:3\texited\tExited (0) 3 hours ago",
					"aabbccddeeff0011\t/crashed-api\tapp:v1\texited\tExited (137) 10 minutes ago",
				}, "\n")), false, nil
			default:
				return nil, false, errors.New("unexpected command: " + name)
			}
		},
	}

	report := runner.services(t.Context())
	if report.OS != "linux" || report.At != 1700000000 {
		t.Fatalf("unexpected header: os=%q at=%d", report.OS, report.At)
	}
	if len(report.Managers) != 2 || !report.Managers[0].Available || !report.Managers[1].Available {
		t.Fatalf("managers = %#v", report.Managers)
	}
	if len(report.Services) != 5 {
		t.Fatalf("services count = %d, want 5: %#v", len(report.Services), report.Services)
	}
	// Failed unit sorts first.
	if report.Services[0].ID != "broken.service" || report.Services[0].State != proto.ServiceStateFailed {
		t.Errorf("first service = %#v, want broken.service (failed)", report.Services[0])
	}
	// Persona units are flagged as protected.
	protectedMap := map[proto.ServiceID]bool{}
	for _, s := range report.Services {
		protectedMap[s.ID] = s.Protected
	}
	if !protectedMap["personad-node.service"] || !protectedMap["personad.socket"] {
		t.Errorf("Persona systemd units should be protected: %#v", protectedMap)
	}
	if protectedMap["redis.service"] {
		t.Errorf("redis.service should not be protected")
	}

	// Containers parsed, short 12-char IDs, states normalized, persona-postgres protected.
	if len(report.Containers) != 4 {
		t.Fatalf("containers count = %d, want 4", len(report.Containers))
	}
	if report.Containers[0].Name != "crashed-api" || report.Containers[0].State != proto.ServiceStateFailed {
		t.Errorf("first container = %#v, want crashed-api (failed)", report.Containers[0])
	}
	byName := map[string]proto.MachineServiceItem{}
	for _, c := range report.Containers {
		byName[c.Name] = c
	}
	if !byName["persona-postgres"].Protected {
		t.Errorf("persona-postgres should be protected")
	}
	if byName["my-web"].ID != "abcdef123456" || byName["my-web"].Protected {
		t.Errorf("my-web = %#v", byName["my-web"])
	}
	if byName["job-runner"].State != proto.ServiceStateStopped {
		t.Errorf("job-runner state = %q, want stopped", byName["job-runner"].State)
	}
}

func TestMachineServicesGracefullyReportsUnavailableManagers(t *testing.T) {
	runner := machineServiceRunner{
		goos: "linux",
		now:  time.Now,
		lookPath: func(bin string) (string, error) {
			if bin == "docker" {
				return "", errors.New("executable file not found")
			}
			return "/usr/bin/" + bin, nil
		},
		run: func(_ context.Context, _ int, name string, _ ...string) ([]byte, bool, error) {
			return []byte("Failed to connect to bus: No medium found\n"), false, errors.New("exit status 1")
		},
	}

	report := runner.services(t.Context())
	if len(report.Managers) != 2 {
		t.Fatalf("managers = %#v", report.Managers)
	}
	if report.Managers[0].Available || !strings.Contains(report.Managers[0].Unavailable, "Failed to connect to bus") {
		t.Errorf("systemd manager = %#v", report.Managers[0])
	}
	if report.Managers[1].Available || report.Managers[1].Unavailable != "docker not found" {
		t.Errorf("docker manager = %#v", report.Managers[1])
	}
	if len(report.Services) != 0 || len(report.Containers) != 0 {
		t.Errorf("expected empty items, got services=%d containers=%d", len(report.Services), len(report.Containers))
	}
}

func TestMachineServicesMacOSLaunchd(t *testing.T) {
	runner := machineServiceRunner{
		goos: "darwin",
		home: "/Users/test",
		now:  time.Now,
		lookPath: func(bin string) (string, error) {
			if bin == "launchctl" {
				return "/bin/launchctl", nil
			}
			return "", errors.New("not found")
		},
		readDir: func(string) ([]os.DirEntry, error) {
			return []os.DirEntry{
				fakeDirEntry{name: "com.persona.node.plist"},
				fakeDirEntry{name: "com.example.unloaded.plist"},
			}, nil
		},
		run: func(_ context.Context, _ int, name string, args ...string) ([]byte, bool, error) {
			if name != "launchctl" {
				return nil, false, errors.New("unexpected: " + name)
			}
			return []byte(strings.Join([]string{
				"PID\tStatus\tLabel",
				"4321\t0\tcom.persona.node",
				"-\t0\tcom.apple.Finder",
				"-\t1\thomebrew.mxcl.redis",
				"999\t0\tapplication.com.apple.Safari.123",
			}, "\n")), false, nil
		},
	}

	report := runner.services(t.Context())
	if len(report.Services) != 3 {
		t.Fatalf("launchd services = %#v, want 3 (filtered com.apple/application)", report.Services)
	}
	byID := map[proto.ServiceID]proto.MachineServiceItem{}
	for _, s := range report.Services {
		byID[s.ID] = s
	}
	if !byID["com.persona.node"].Protected || byID["com.persona.node"].PID != 4321 {
		t.Errorf("com.persona.node = %#v", byID["com.persona.node"])
	}
	if byID["homebrew.mxcl.redis"].State != proto.ServiceStateFailed {
		t.Errorf("homebrew.mxcl.redis = %#v", byID["homebrew.mxcl.redis"])
	}
	if byID["com.example.unloaded"].State != proto.ServiceStateStopped {
		t.Errorf("com.example.unloaded = %#v", byID["com.example.unloaded"])
	}
}

func TestMachineServiceLogsBoundedAndValidated(t *testing.T) {
	var gotCmd []string
	bigLog := strings.Repeat("2026-11-21T10:00:00Z line of output\n", 3000) // > 64 KiB
	runner := machineServiceRunner{
		goos:     "linux",
		lookPath: func(bin string) (string, error) { return "/usr/bin/" + bin, nil },
		run: func(_ context.Context, maxBytes int, name string, args ...string) ([]byte, bool, error) {
			gotCmd = append([]string{name}, args...)
			tb := NewServiceTailBuffer(maxBytes)
			_, _ = tb.Write([]byte(bigLog))
			return tb.Bytes(), tb.Truncated(), nil
		},
	}

	// Rejects injection / invalid unit names.
	_, err := runner.logs(t.Context(), proto.MachineServiceLogsParams{Kind: "systemd", ID: "redis.service;whoami", Lines: 50})
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "bad_request" {
		t.Fatalf("expected bad_request for injection id, got %v", err)
	}

	// Clamps lines above ServiceLogsMaxLines and caps bytes at ServiceLogsMaxBytes.
	res, err := runner.logs(t.Context(), proto.MachineServiceLogsParams{Kind: "systemd", ID: "redis.service", Lines: 9999})
	if err != nil {
		t.Fatalf("systemd logs error: %v", err)
	}
	if res.Lines != proto.ServiceLogsMaxLines {
		t.Errorf("lines = %d, want %d", res.Lines, proto.ServiceLogsMaxLines)
	}
	if !res.Truncated {
		t.Errorf("expected Truncated=true for >64KiB output")
	}
	if len(res.Content) > proto.ServiceLogsMaxBytes {
		t.Errorf("content len = %d > %d", len(res.Content), proto.ServiceLogsMaxBytes)
	}
	if strings.Join(gotCmd, " ") != "journalctl --user -u redis.service -n 500 --no-pager --output=short-iso" {
		t.Errorf("unexpected cmd: %q", gotCmd)
	}
}

func TestMachineServiceLaunchdPlistFileLogs(t *testing.T) {
	home := t.TempDir()
	logFile := filepath.Join(home, "worker.log")
	if err := os.WriteFile(logFile, []byte("line1\nline2\nline3\nline4\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	plistDir := filepath.Join(home, "Library", "LaunchAgents")
	if err := os.MkdirAll(plistDir, 0o755); err != nil {
		t.Fatal(err)
	}
	plist := `<plist><dict><key>StandardErrorPath</key><string>` + logFile + `</string></dict></plist>`
	if err := os.WriteFile(filepath.Join(plistDir, "com.example.worker.plist"), []byte(plist), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := machineServiceRunner{
		goos:     "darwin",
		home:     home,
		readFile: os.ReadFile,
		lookPath: func(string) (string, error) { return "", errors.New("unused") },
	}
	res, err := runner.logs(t.Context(), proto.MachineServiceLogsParams{Kind: "launchd", ID: "com.example.worker", Lines: 2})
	if err != nil {
		t.Fatalf("launchd logs error: %v", err)
	}
	if res.Source != "file" || res.Content != "line3\nline4" || !res.Truncated {
		t.Errorf("got %#v", res)
	}
}

func TestMachineServiceSystemdBuiltinManagerLogFileAndFallbacks(t *testing.T) {
	// Realistic systemd 241 `systemctl --user show` output: no *File / *FileToAppend properties.
	const (
		show241Append  = "LoadState=loaded\nNeedDaemonReload=no\nStandardOutput=append\nStandardError=append\n"
		show241File    = "LoadState=loaded\nNeedDaemonReload=no\nStandardOutput=file\nStandardError=file\n"
		show241Journal = "LoadState=loaded\nNeedDaemonReload=no\nStandardOutput=journal\nStandardError=inherit\n"
		show241Reload  = "LoadState=loaded\nNeedDaemonReload=yes\nStandardOutput=append\nStandardError=append\n"
		show241Missing = "LoadState=not-found\nNeedDaemonReload=no\nStandardOutput=journal\nStandardError=inherit\n"
	)
	catUnit := func(logPath, dropIn string) string {
		esc := strings.ReplaceAll(logPath, "%", "%%")
		out := "# /home/tester/.config/systemd/user/persona-manager-assistant.service\n" +
			"[Service]\n" +
			"StandardOutput=append:" + esc + "\n" +
			"StandardError=append:" + esc + "\n"
		if dropIn != "" {
			out += "\n# /home/tester/.config/systemd/user/persona-manager-assistant.service.d/10-override.conf\n" + dropIn + "\n"
		}
		return out
	}

	t.Run("built-in assistant reads expected regular manager.log on systemd 241 shape", func(t *testing.T) {
		dataDir := filepath.Join(t.TempDir(), "50%data", ".persona")
		logDir := filepath.Join(dataDir, "managers", "assistant")
		if err := os.MkdirAll(logDir, 0o700); err != nil {
			t.Fatal(err)
		}
		logFile := filepath.Join(logDir, "manager.log")
		if err := os.WriteFile(logFile, []byte("m1\nm2\nm3\nm4\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		var journalCalls, showCalls, catCalls []string
		runner := machineServiceRunner{
			goos:     "linux",
			dataDir:  dataDir,
			lookPath: func(bin string) (string, error) { return "/usr/bin/" + bin, nil },
			run: func(_ context.Context, _ int, name string, args ...string) ([]byte, bool, error) {
				call := name + " " + strings.Join(args, " ")
				if name == "systemctl" && len(args) >= 2 {
					switch args[1] {
					case "show":
						if strings.Contains(call, "File") {
							t.Fatalf("show query must not rely on non-existent *File properties: %s", call)
						}
						showCalls = append(showCalls, call)
						return []byte(show241Append), false, nil
					case "cat":
						catCalls = append(catCalls, call)
						return []byte(catUnit(logFile, "")), false, nil
					}
				}
				journalCalls = append(journalCalls, call)
				return []byte("journal-line\n"), false, nil
			},
		}

		legacyUnit := proto.ServiceID(managerconf.BuiltinSystemdUnits()[1])
		for _, id := range []proto.ServiceID{
			"persona-manager-assistant.service",
			"persona-manager-assistant",
			legacyUnit,
		} {
			res, err := runner.logs(t.Context(), proto.MachineServiceLogsParams{Kind: "systemd", ID: id, Lines: 2})
			if err != nil {
				t.Fatalf("logs(%q) error: %v", id, err)
			}
			if res.Source != "file" || res.Content != "m3\nm4" || !res.Truncated {
				t.Errorf("logs(%q) = %#v, want file tail m3\\nm4 truncated=true", id, res)
			}
		}
		if len(showCalls) != 3 || len(catCalls) != 3 || len(journalCalls) != 0 {
			t.Fatalf("showCalls=%v catCalls=%v journalCalls=%v", showCalls, catCalls, journalCalls)
		}
	})

	t.Run("supported symlinked data root resolves root while still opening fixed regular log", func(t *testing.T) {
		realDataDir := filepath.Join(t.TempDir(), "real-state")
		logDir := filepath.Join(realDataDir, "managers", "assistant")
		if err := os.MkdirAll(logDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(logDir, "manager.log"), []byte("s1\ns2\ns3\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		linkedDataDir := filepath.Join(t.TempDir(), ".persona")
		if err := os.Symlink(realDataDir, linkedDataDir); err != nil {
			t.Skipf("symlink not supported in this test environment: %v", err)
		}
		expectedLog := managerconf.BuiltinLogPath(linkedDataDir)

		var journalCalls int
		runner := machineServiceRunner{
			goos:     "linux",
			dataDir:  linkedDataDir,
			lookPath: func(bin string) (string, error) { return "/usr/bin/" + bin, nil },
			run: func(_ context.Context, _ int, name string, args ...string) ([]byte, bool, error) {
				if name == "systemctl" && len(args) >= 2 {
					switch args[1] {
					case "show":
						return []byte(show241Append), false, nil
					case "cat":
						return []byte(catUnit(expectedLog, "")), false, nil
					}
				}
				journalCalls++
				return []byte("journal-line\n"), false, nil
			},
		}

		res, err := runner.logs(t.Context(), proto.MachineServiceLogsParams{
			Kind:  "systemd",
			ID:    "persona-manager-assistant.service",
			Lines: 2,
		})
		if err != nil {
			t.Fatalf("logs error: %v", err)
		}
		if res.Source != "file" || res.Content != "s2\ns3" || !res.Truncated || journalCalls != 0 {
			t.Fatalf("got %#v (journalCalls=%d), want file tail s2\\ns3 truncated=true", res, journalCalls)
		}

		// Symlinks inside the resolved data root must still be rejected by O_NOFOLLOW.
		outsideFile := filepath.Join(t.TempDir(), "outside.log")
		if err := os.WriteFile(outsideFile, []byte("secret-outside\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		logPath := filepath.Join(logDir, "manager.log")
		if err := os.Remove(logPath); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideFile, logPath); err != nil {
			t.Fatal(err)
		}
		res, err = runner.logs(t.Context(), proto.MachineServiceLogsParams{
			Kind:  "systemd",
			ID:    "persona-manager-assistant.service",
			Lines: 2,
		})
		if err != nil {
			t.Fatalf("logs(symlinked log) error: %v", err)
		}
		if res.Source != "journalctl" || res.Content != "journal-line\n" || journalCalls != 1 {
			t.Fatalf("symlinked log inside symlinked root = %#v (journalCalls=%d), want fallback to journalctl", res, journalCalls)
		}
	})

	t.Run("unrelated service skips file lookup and uses journalctl", func(t *testing.T) {
		dataDir := filepath.Join(t.TempDir(), ".persona")
		var systemctlCalls, journalCalls int
		runner := machineServiceRunner{
			goos:     "linux",
			dataDir:  dataDir,
			lookPath: func(bin string) (string, error) { return "/usr/bin/" + bin, nil },
			run: func(_ context.Context, _ int, name string, _ ...string) ([]byte, bool, error) {
				if name == "systemctl" {
					systemctlCalls++
					return []byte(show241Append), false, nil
				}
				journalCalls++
				return []byte("journal-line\n"), false, nil
			},
			openBuiltinLog: func(string, ...string) (*os.File, error) {
				t.Fatal("unrelated service must never attempt to open manager.log")
				return nil, errors.New("unexpected")
			},
		}

		res, err := runner.logs(t.Context(), proto.MachineServiceLogsParams{Kind: "systemd", ID: "other.service", Lines: 10})
		if err != nil {
			t.Fatalf("logs error: %v", err)
		}
		if res.Source != "journalctl" || strings.TrimSpace(res.Content) != "journal-line" || systemctlCalls != 0 || journalCalls != 1 {
			t.Fatalf("got %#v (systemctlCalls=%d journalCalls=%d)", res, systemctlCalls, journalCalls)
		}
	})

	t.Run("unknown target, drop-in override, overwrite mode, pre-240 journald, command errors, and open/type errors fall back to journalctl", func(t *testing.T) {
		outside := filepath.Join(t.TempDir(), "outside.txt")
		if err := os.WriteFile(outside, []byte("unrelated\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		cases := []struct {
			name        string
			showOut     func() ([]byte, bool, error)
			catOut      func(expectedLog string) ([]byte, bool, error)
			openFn      func(t *testing.T, dataDir string) func(string, ...string) (*os.File, error)
			prepareDisk func(t *testing.T, dataDir string)
		}{
			{
				name:    "append mode with rewritten outside target rejected",
				showOut: func() ([]byte, bool, error) { return []byte(show241Append), false, nil },
				catOut:  func(string) ([]byte, bool, error) { return []byte(catUnit(outside, "")), false, nil },
			},
			{
				name:    "drop-in overrides StandardError to outside target",
				showOut: func() ([]byte, bool, error) { return []byte(show241Append), false, nil },
				catOut: func(expectedLog string) ([]byte, bool, error) {
					return []byte(catUnit(expectedLog, "[Service]\nStandardError=append:"+outside)), false, nil
				},
			},
			{
				name:    "overwrite file mode rejected",
				showOut: func() ([]byte, bool, error) { return []byte(show241File), false, nil },
			},
			{
				name:    "pre-240 or journald unit",
				showOut: func() ([]byte, bool, error) { return []byte(show241Journal), false, nil },
			},
			{
				name:    "NeedDaemonReload=yes rejected",
				showOut: func() ([]byte, bool, error) { return []byte(show241Reload), false, nil },
			},
			{
				name:    "unit not loaded",
				showOut: func() ([]byte, bool, error) { return []byte(show241Missing), false, nil },
			},
			{
				name:    "systemctl show error",
				showOut: func() ([]byte, bool, error) { return nil, false, errors.New("exit status 1") },
			},
			{
				name:    "systemctl show truncated",
				showOut: func() ([]byte, bool, error) { return []byte(show241Append), true, nil },
			},
			{
				name:    "systemctl cat error",
				showOut: func() ([]byte, bool, error) { return []byte(show241Append), false, nil },
				catOut:  func(string) ([]byte, bool, error) { return nil, false, errors.New("exit status 1") },
			},
			{
				name:    "systemctl cat truncated",
				showOut: func() ([]byte, bool, error) { return []byte(show241Append), false, nil },
				catOut:  func(expectedLog string) ([]byte, bool, error) { return []byte(catUnit(expectedLog, "")), true, nil },
			},
			{
				name:    "missing regular manager.log",
				showOut: func() ([]byte, bool, error) { return []byte(show241Append), false, nil },
				catOut:  func(expectedLog string) ([]byte, bool, error) { return []byte(catUnit(expectedLog, "")), false, nil },
			},
			{
				name:    "manager.log is a directory (non-regular)",
				showOut: func() ([]byte, bool, error) { return []byte(show241Append), false, nil },
				catOut:  func(expectedLog string) ([]byte, bool, error) { return []byte(catUnit(expectedLog, "")), false, nil },
				prepareDisk: func(t *testing.T, dataDir string) {
					if err := os.MkdirAll(filepath.Join(dataDir, "managers", "assistant", "manager.log"), 0o700); err != nil {
						t.Fatal(err)
					}
				},
			},
			{
				name:    "injected open error falls back to journalctl",
				showOut: func() ([]byte, bool, error) { return []byte(show241Append), false, nil },
				catOut:  func(expectedLog string) ([]byte, bool, error) { return []byte(catUnit(expectedLog, "")), false, nil },
				openFn: func(*testing.T, string) func(string, ...string) (*os.File, error) {
					return func(string, ...string) (*os.File, error) {
						return nil, errors.New("injected open rejection")
					}
				},
			},
			{
				name:    "injected non-regular opened handle rejected before read",
				showOut: func() ([]byte, bool, error) { return []byte(show241Append), false, nil },
				catOut:  func(expectedLog string) ([]byte, bool, error) { return []byte(catUnit(expectedLog, "")), false, nil },
				openFn: func(t *testing.T, _ string) func(string, ...string) (*os.File, error) {
					dir := t.TempDir()
					return func(string, ...string) (*os.File, error) {
						return os.Open(dir)
					}
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dataDir := filepath.Join(t.TempDir(), ".persona")
				if err := os.MkdirAll(dataDir, 0o700); err != nil {
					t.Fatal(err)
				}
				if tc.prepareDisk != nil {
					tc.prepareDisk(t, dataDir)
				}
				expectedLog := filepath.Join(dataDir, "managers", "assistant", "manager.log")
				var journalCalls int
				runner := machineServiceRunner{
					goos:     "linux",
					dataDir:  dataDir,
					lookPath: func(bin string) (string, error) { return "/usr/bin/" + bin, nil },
					run: func(_ context.Context, _ int, name string, args ...string) ([]byte, bool, error) {
						if name == "systemctl" && len(args) >= 2 {
							switch args[1] {
							case "show":
								return tc.showOut()
							case "cat":
								if tc.catOut == nil {
									t.Fatalf("unexpected systemctl cat call for case %q", tc.name)
								}
								return tc.catOut(expectedLog)
							}
						}
						journalCalls++
						return []byte("journal-line\n"), false, nil
					},
				}
				if tc.openFn != nil {
					runner.openBuiltinLog = tc.openFn(t, dataDir)
				}
				res, err := runner.logs(t.Context(), proto.MachineServiceLogsParams{
					Kind:  "systemd",
					ID:    "persona-manager-assistant.service",
					Lines: 10,
				})
				if err != nil {
					t.Fatalf("logs error: %v", err)
				}
				if res.Source != "journalctl" || strings.TrimSpace(res.Content) != "journal-line" || journalCalls != 1 {
					t.Errorf("got %#v (journalCalls=%d), want journalctl fallback", res, journalCalls)
				}
			})
		}
	})
}
