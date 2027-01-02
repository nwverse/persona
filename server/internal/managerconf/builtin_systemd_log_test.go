package managerconf

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
)

func TestBuiltinSystemdUnitUsesLogFile(t *testing.T) {
	// Realistic systemd 241 `systemctl --user show` output shape: no *File / *FileToAppend properties.
	const (
		show241Append  = "LoadState=loaded\nNeedDaemonReload=no\nStandardOutput=append\nStandardError=append\n"
		show241Inherit = "LoadState=loaded\nNeedDaemonReload=no\nStandardOutput=append\nStandardError=inherit\n"
		show241File    = "LoadState=loaded\nNeedDaemonReload=no\nStandardOutput=file\nStandardError=file\n"
		show241Journal = "LoadState=loaded\nNeedDaemonReload=no\nStandardOutput=journal\nStandardError=inherit\n"
		show241Reload  = "LoadState=loaded\nNeedDaemonReload=yes\nStandardOutput=append\nStandardError=append\n"
		show241Missing = "LoadState=not-found\nNeedDaemonReload=no\nStandardOutput=journal\nStandardError=inherit\n"
	)

	makeUnitCat := func(outDirective, errDirective, dropIn string) string {
		var b strings.Builder
		b.WriteString("# /home/tester/.config/systemd/user/persona-manager-assistant.service\n")
		b.WriteString("[Unit]\nDescription=Persona built-in manager\n\n")
		b.WriteString("[Service]\n")
		b.WriteString("ExecStart=\"/home/tester/.persona/bin/personad\" \\\n  assistant\n")
		if outDirective != "" {
			b.WriteString("StandardOutput=" + outDirective + "\n")
		}
		if errDirective != "" {
			b.WriteString("StandardError=" + errDirective + "\n")
		}
		b.WriteString("\n[Install]\nWantedBy=default.target\n")
		if dropIn != "" {
			b.WriteString("\n# /home/tester/.config/systemd/user/persona-manager-assistant.service.d/10-override.conf\n")
			b.WriteString(dropIn)
			if !strings.HasSuffix(dropIn, "\n") {
				b.WriteByte('\n')
			}
		}
		return b.String()
	}

	baseDir := filepath.Join(t.TempDir(), "50%data", ".persona")
	expectedLog := BuiltinLogPath(baseDir)
	escapedExpected := strings.ReplaceAll(expectedLog, "%", "%%")
	outsideLog := filepath.Join(t.TempDir(), "other.log")

	t.Run("normal systemd 241 append config with %% escape matches", func(t *testing.T) {
		var calls []string
		uses, loaded := BuiltinSystemdUnitUsesLogFile(context.Background(), "persona-manager-assistant.service", expectedLog,
			func(_ context.Context, _ int, args ...string) ([]byte, bool, error) {
				calls = append(calls, strings.Join(args, " "))
				if len(args) >= 2 && args[1] == "show" {
					return []byte(show241Append), false, nil
				}
				if len(args) >= 2 && args[1] == "cat" {
					return []byte(makeUnitCat("append:"+escapedExpected, "append:"+escapedExpected, "")), false, nil
				}
				return nil, false, errors.New("unexpected args")
			})
		if !uses || !loaded {
			t.Fatalf("uses=%v loaded=%v, want true, true (calls=%v)", uses, loaded, calls)
		}
		if len(calls) != 2 {
			t.Fatalf("expected show + cat (2 calls), got %v", calls)
		}
		if strings.Contains(calls[0], "File") {
			t.Fatalf("show args must not query non-existent *File properties: %s", calls[0])
		}
	})

	t.Run("StandardError=inherit inherits matching append StandardOutput", func(t *testing.T) {
		uses, loaded := BuiltinSystemdUnitUsesLogFile(context.Background(), "persona-manager-assistant.service", expectedLog,
			func(_ context.Context, _ int, args ...string) ([]byte, bool, error) {
				if len(args) >= 2 && args[1] == "show" {
					return []byte(show241Inherit), false, nil
				}
				return []byte(makeUnitCat("append:"+escapedExpected, "inherit", "")), false, nil
			})
		if !uses || !loaded {
			t.Fatalf("uses=%v loaded=%v, want true, true", uses, loaded)
		}
	})

	cases := []struct {
		name       string
		showOut    string
		showTrunc  bool
		showErr    error
		catOut     string
		catTrunc   bool
		catErr     error
		wantLoaded bool
		expectCat  bool
	}{
		{
			name:       "append mode targeting outside path rejected (never trust append mode alone)",
			showOut:    show241Append,
			catOut:     makeUnitCat("append:"+outsideLog, "append:"+outsideLog, ""),
			wantLoaded: true,
			expectCat:  true,
		},
		{
			name:       "drop-in overrides StandardError to outside path",
			showOut:    show241Append,
			catOut:     makeUnitCat("append:"+escapedExpected, "append:"+escapedExpected, "[Service]\nStandardError=append:"+outsideLog),
			wantLoaded: true,
			expectCat:  true,
		},
		{
			name:       "drop-in overrides StandardOutput to outside path",
			showOut:    show241Append,
			catOut:     makeUnitCat("append:"+escapedExpected, "append:"+escapedExpected, "[Service]\nStandardOutput=append:"+outsideLog),
			wantLoaded: true,
			expectCat:  true,
		},
		{
			name:       "drop-in resets StandardOutput and StandardError",
			showOut:    show241Append,
			catOut:     makeUnitCat("append:"+escapedExpected, "append:"+escapedExpected, "[Service]\nStandardOutput=\nStandardError="),
			wantLoaded: true,
			expectCat:  true,
		},
		{
			name:       "overwrite file mode rejected without running cat",
			showOut:    show241File,
			wantLoaded: true,
			expectCat:  false,
		},
		{
			name:       "pre-240 or journald unit rejected without running cat",
			showOut:    show241Journal,
			wantLoaded: true,
			expectCat:  false,
		},
		{
			name:       "NeedDaemonReload=yes rejected without running cat",
			showOut:    show241Reload,
			wantLoaded: true,
			expectCat:  false,
		},
		{
			name:       "unloaded unit returns loaded=false",
			showOut:    show241Missing,
			wantLoaded: false,
			expectCat:  false,
		},
		{
			name:       "unexpanded systemd specifier %h rejected",
			showOut:    show241Append,
			catOut:     makeUnitCat("append:%h/.persona/managers/assistant/manager.log", "append:%h/.persona/managers/assistant/manager.log", ""),
			wantLoaded: true,
			expectCat:  true,
		},
		{
			name:       "cat output missing fragment header rejected",
			showOut:    show241Append,
			catOut:     "[Service]\nStandardOutput=append:" + escapedExpected + "\nStandardError=append:" + escapedExpected + "\n",
			wantLoaded: true,
			expectCat:  true,
		},
		{
			name:       "cat error fails closed",
			showOut:    show241Append,
			catErr:     errors.New("exit status 1"),
			wantLoaded: true,
			expectCat:  true,
		},
		{
			name:       "cat truncated fails closed",
			showOut:    show241Append,
			catOut:     makeUnitCat("append:"+escapedExpected, "append:"+escapedExpected, ""),
			catTrunc:   true,
			wantLoaded: true,
			expectCat:  true,
		},
		{
			name:       "show error fails closed",
			showErr:    errors.New("bus unavailable"),
			wantLoaded: false,
			expectCat:  false,
		},
		{
			name:       "show truncated fails closed",
			showOut:    show241Append,
			showTrunc:  true,
			wantLoaded: false,
			expectCat:  false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			catCalled := false
			uses, loaded := BuiltinSystemdUnitUsesLogFile(context.Background(), "persona-manager-assistant.service", expectedLog,
				func(_ context.Context, _ int, args ...string) ([]byte, bool, error) {
					if len(args) >= 2 && args[1] == "show" {
						return []byte(tc.showOut), tc.showTrunc, tc.showErr
					}
					if len(args) >= 2 && args[1] == "cat" {
						catCalled = true
						return []byte(tc.catOut), tc.catTrunc, tc.catErr
					}
					return nil, false, errors.New("unexpected args")
				})
			if uses {
				t.Fatalf("uses=true, want false")
			}
			if loaded != tc.wantLoaded {
				t.Fatalf("loaded=%v, want %v", loaded, tc.wantLoaded)
			}
			if catCalled != tc.expectCat {
				t.Fatalf("catCalled=%v, want %v", catCalled, tc.expectCat)
			}
		})
	}
}

func TestBuiltinSystemdUnitFile(t *testing.T) {
	legacyUnit := compat.LegacyManagerUnit(assistantwire.AssistantID)
	legacyBase := strings.TrimSuffix(legacyUnit, ".service")
	for _, tc := range []struct {
		in   string
		want string
		ok   bool
	}{
		{"persona-manager-assistant.service", "persona-manager-assistant.service", true},
		{"persona-manager-assistant", "persona-manager-assistant.service", true},
		{legacyUnit, legacyUnit, true},
		{legacyBase, legacyUnit, true},
		{"personad.service", "", false},
		{"other.service", "", false},
	} {
		got, ok := BuiltinSystemdUnitFile(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("BuiltinSystemdUnitFile(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}
