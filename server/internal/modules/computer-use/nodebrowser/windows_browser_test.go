package nodebrowser

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/browsersite"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type windowsTestEnv struct {
	t      *testing.T
	values map[string]string
	root   string
}

func (e *windowsTestEnv) set(name, value string) { e.values[name] = value }

func withWindowsBrowser(t *testing.T) *windowsTestEnv {
	t.Helper()
	oldOS, oldInstallOS := browserOS, installOS
	oldGetenv, oldLookPath, oldLstat, oldStat, oldEval := windowsGetenv, windowsLookPath, windowsLstat, windowsStat, windowsEvalSymlinks
	oldVersion, oldDesktop := windowsEgoVersion, windowsDesktop
	oldRun, oldStart := windowsRunCommand, windowsStartCommand
	root := t.TempDir()
	e := &windowsTestEnv{
		t:    t,
		root: root,
		values: map[string]string{
			"LOCALAPPDATA":      filepath.Join(root, "local"),
			"ProgramFiles":      filepath.Join(root, "pf"),
			"ProgramFiles(x86)": filepath.Join(root, "pfx"),
		},
	}
	for _, k := range []string{"LOCALAPPDATA", "ProgramFiles", "ProgramFiles(x86)"} {
		if err := os.MkdirAll(e.values[k], 0o700); err != nil {
			t.Fatal(err)
		}
	}
	browserOS, installOS = "windows", "windows"
	windowsGetenv = func(name string) string { return e.values[name] }
	windowsLookPath = func(string) (string, error) { return "", errors.New("not found") }
	windowsLstat = os.Lstat
	windowsStat = os.Stat
	windowsEvalSymlinks = filepath.EvalSymlinks
	windowsEgoVersion = func() string { return "" }
	windowsDesktop = func(context.Context) string { return "active" }
	windowsRunCommand = defaultWindowsRunCommand
	windowsStartCommand = defaultWindowsStartCommand
	egoJob.Reset()
	egoProbe.mu.Lock()
	egoProbe.at = time.Time{}
	egoProbe.mu.Unlock()
	t.Cleanup(func() {
		egoJob.Reset()
		egoProbe.mu.Lock()
		egoProbe.at = time.Time{}
		egoProbe.mu.Unlock()
		browserOS, installOS = oldOS, oldInstallOS
		windowsGetenv, windowsLookPath, windowsLstat, windowsStat, windowsEvalSymlinks = oldGetenv, oldLookPath, oldLstat, oldStat, oldEval
		windowsEgoVersion, windowsDesktop = oldVersion, oldDesktop
		windowsRunCommand, windowsStartCommand = oldRun, oldStart
	})
	return e
}

func writeWindowsFile(t *testing.T, path string, mode os.FileMode, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if mode&0o111 != 0 {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
}

func installFakeWindowsEgo(t *testing.T, e *windowsTestEnv, cliMode os.FileMode, cli string) (binary, cliPath, dataDir string) {
	t.Helper()
	binary = filepath.Join(e.values["LOCALAPPDATA"], "Programs", "ego lite", windowsEgoBinaryName)
	cliPath = filepath.Join(e.values["LOCALAPPDATA"], "Programs", "ego lite", windowsEgoCLIName)
	dataDir = filepath.Join(e.values["LOCALAPPDATA"], "Citro Labs", "ego lite")
	writeWindowsFile(t, binary, 0o644, "MZ fake ego lite")
	writeWindowsFile(t, cliPath, cliMode, cli)
	writeWindowsFile(t, filepath.Join(dataDir, "Local State"), 0o600, `{"ego":{"welcome_page_shown":true,"onboarding_imported_browser_data":1}}`)
	return binary, cliPath, dataDir
}

func TestWindowsEgoDiscoveryUsesLocalAppDataAndNoExecuteBit(t *testing.T) {
	e := withWindowsBrowser(t)
	binary, cli, data := installFakeWindowsEgo(t, e, 0o644, "fake cli without execute bits")
	if got := windowsEgoBinary(); got != binary {
		t.Fatalf("windowsEgoBinary() = %q, want %q", got, binary)
	}
	if got := windowsEgoBin(); got != cli {
		t.Fatalf("windowsEgoBin() = %q, want %q", got, cli)
	}
	if got := egoBin(); got != cli {
		t.Fatalf("egoBin() = %q, want %q", got, cli)
	}
	if got := egoData(); got != data {
		t.Fatalf("egoData() = %q, want %q", got, data)
	}
	if got, want := browserDownloadsDir(), filepath.Join(e.values["LOCALAPPDATA"], "Persona", "browser-downloads"); got != want {
		t.Fatalf("browserDownloadsDir() = %q, want %q", got, want)
	}
	setUp, imported, analytics := egoSetUp()
	if !setUp || !imported || analytics != "off" {
		t.Fatalf("egoSetUp() = %v %v %q, want true true off", setUp, imported, analytics)
	}
}

func TestWindowsEgoDiscoveryFallsBackToProgramFiles(t *testing.T) {
	for _, envName := range []string{"ProgramFiles", "ProgramFiles(x86)"} {
		t.Run(envName, func(t *testing.T) {
			e := withWindowsBrowser(t)
			for _, k := range []string{"LOCALAPPDATA", "ProgramFiles", "ProgramFiles(x86)"} {
				if k != envName {
					e.set(k, "")
				}
			}
			binary := filepath.Join(e.values[envName], "ego lite", windowsEgoBinaryName)
			writeWindowsFile(t, binary, 0o644, "MZ")
			if got := windowsEgoBinary(); got != binary {
				t.Fatalf("windowsEgoBinary() = %q, want %q", got, binary)
			}
		})
	}
}

func TestWindowsEgoDiscoveryRejectsRelativeAndSymlinkPaths(t *testing.T) {
	e := withWindowsBrowser(t)
	for _, name := range []string{"LOCALAPPDATA", "ProgramFiles", "ProgramFiles(x86)"} {
		e.set(name, "relative")
	}
	if got := windowsEgoBinary(); got != "" {
		t.Fatalf("relative env accepted binary %q", got)
	}
	if got := windowsEgoBin(); got != "" {
		t.Fatalf("relative env accepted cli %q", got)
	}
	if got := egoData(); got != "" {
		t.Fatalf("relative env accepted data dir %q", got)
	}
	if got := browserDownloadsDir(); got != "" {
		t.Fatalf("relative env accepted downloads dir %q", got)
	}
	if _, err := ensureBrowserDownloadsDir(); err == nil {
		t.Fatal("relative env accepted a downloads directory")
	}
	setUp, imported, analytics := egoSetUp()
	if setUp || imported || analytics != "unknown" {
		t.Fatalf("relative env setup state = %v %v %q", setUp, imported, analytics)
	}

	e = withWindowsBrowser(t)
	outside := filepath.Join(e.root, "outside.exe")
	writeWindowsFile(t, outside, 0o644, "MZ")
	outsideLink := filepath.Join(e.values["LOCALAPPDATA"], "Programs", "ego lite", windowsEgoBinaryName)
	if err := os.MkdirAll(filepath.Dir(outsideLink), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, outsideLink); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unavailable: %v", err)
		}
		t.Fatal(err)
	}
	if got := windowsEgoBinary(); got != "" {
		t.Fatalf("symlink escaping trusted roots accepted: %q", got)
	}
	inside := filepath.Join(e.values["LOCALAPPDATA"], "Microsoft", "WinGet", "Packages", "CitroLabs.EgoLite_test", windowsEgoBinaryName)
	writeWindowsFile(t, inside, 0o644, "MZ")
	insideLink := filepath.Join(e.values["LOCALAPPDATA"], "Microsoft", "WinGet", "Links", windowsEgoBinaryName)
	if err := os.MkdirAll(filepath.Dir(insideLink), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(inside, insideLink); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unavailable: %v", err)
		}
		t.Fatal(err)
	}
	if got := windowsEgoBinary(); got != insideLink {
		t.Fatalf("trusted symlink binary = %q, want %q", got, insideLink)
	}

}

func TestWindowsBrowserStatusReportsAccurateFieldsWithoutMacCopy(t *testing.T) {
	e := withWindowsBrowser(t)
	installFakeWindowsEgo(t, e, 0o755, "#!/bin/sh\nprintf 'ready 1\\n'\n")
	windowsDesktop = func(context.Context) string { return "active" }
	st := Status(t.Context())
	if !st.Installed || !st.SetUp || !st.Ready || st.Desktop != "active" || st.Note != "" {
		t.Fatalf("Windows active status = %+v", st)
	}
	for _, forbidden := range []string{"Mac", "Touch ID", "biometric", "/Applications/ego lite.app", "Screen Sharing", "VNC"} {
		if strings.Contains(st.Note, forbidden) {
			t.Fatalf("Windows status note carries macOS copy %q: %q", forbidden, st.Note)
		}
	}

	windowsDesktop = func(context.Context) string { return "locked" }
	st = Status(t.Context())
	if st.Desktop != "locked" || st.Ready || st.Note != windowsDesktopLockedMessage {
		t.Fatalf("Windows locked status = %+v", st)
	}
	windowsDesktop = func(context.Context) string { return "away" }
	st = Status(t.Context())
	if st.Desktop != "away" || st.Ready || st.Note != windowsDesktopAwayMessage {
		t.Fatalf("Windows away status = %+v", st)
	}

	if err := os.RemoveAll(filepath.Join(e.values["LOCALAPPDATA"], "Programs")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(e.values["LOCALAPPDATA"], "Citro Labs")); err != nil {
		t.Fatal(err)
	}
	st = Status(t.Context())
	if st.Installed || st.SetUp || st.Ready || st.Note != windowsMissingMessage {
		t.Fatalf("Windows missing status = %+v", st)
	}
}

func TestWindowsInstallWingetArgvAndManualFallback(t *testing.T) {
	e := withWindowsBrowser(t)
	var ranName string
	var ranArgs []string
	var steps []string
	windowsLookPath = func(name string) (string, error) {
		if name == "winget" {
			return "/fake/winget", nil
		}
		return "", errors.New("not found")
	}
	windowsRunCommand = func(_ context.Context, name string, args ...string) ([]byte, error) {
		ranName, ranArgs = name, append([]string(nil), args...)
		return []byte("installed"), nil
	}
	if err := installEgoWindows(t.Context(), func(step string) { steps = append(steps, step) }); err != nil {
		t.Fatalf("installEgoWindows: %v", err)
	}
	wantArgs := []string{"install", "--id", "CitroLabs.EgoLite", "--exact", "--source", "winget"}
	if ranName != "/fake/winget" || strings.Join(ranArgs, "\x00") != strings.Join(wantArgs, "\x00") {
		t.Fatalf("winget run = %q %v, want /fake/winget %v", ranName, ranArgs, wantArgs)
	}
	if len(steps) != 1 || steps[0] != windowsInstallStepMessage {
		t.Fatalf("install steps = %v", steps)
	}

	windowsLookPath = func(string) (string, error) { return "", errors.New("missing") }
	err := installEgoWindows(t.Context(), func(string) { t.Fatal("step reported without winget") })
	if err == nil || err.Error() != windowsWingetMissingMessage || !strings.Contains(err.Error(), "https://lite.ego.app/") ||
		strings.Contains(err.Error(), "Mac") {
		t.Fatalf("missing winget fallback = %v", err)
	}

	windowsLookPath = func(name string) (string, error) { return "/fake/winget", nil }
	windowsRunCommand = func(context.Context, string, ...string) ([]byte, error) {
		return []byte("line one\nwinget failed detail\nexit code 1\n"), errors.New("exit status 1")
	}
	err = installEgoWindows(t.Context(), func(string) {})
	if err == nil || !strings.Contains(err.Error(), "Could not install ego lite on Windows:") ||
		!strings.Contains(err.Error(), "https://lite.ego.app/") || !strings.Contains(err.Error(), "winget failed detail") ||
		strings.Contains(err.Error(), "Mac") {
		t.Fatalf("winget failure fallback = %v", err)
	}

	e = withWindowsBrowser(t)
	installFakeWindowsEgo(t, e, 0o644, "fake")
	windowsLookPath = func(string) (string, error) {
		t.Fatal("winget looked up when ego lite is already installed")
		return "", nil
	}
	if err := installEgoWindows(t.Context(), func(string) {}); err == nil || err.Error() != windowsAlreadyInstalledMessage {
		t.Fatalf("already installed = %v", err)
	}
}

func TestWindowsOpenRequiresActiveDesktopAndUsesArgv(t *testing.T) {
	e := withWindowsBrowser(t)
	if err := openEgoWindows(t.Context(), func(string) {}); err == nil || err.Error() != windowsMissingMessage {
		t.Fatalf("open missing = %v", err)
	}
	e = withWindowsBrowser(t)
	binary, _, _ := installFakeWindowsEgo(t, e, 0o644, "fake")
	var startedName string
	var startedArgs []string
	started := false
	windowsStartCommand = func(_ context.Context, name string, args ...string) error {
		started = true
		startedName, startedArgs = name, append([]string(nil), args...)
		return nil
	}
	for _, state := range []string{"locked", "away"} {
		windowsDesktop = func(context.Context) string { return state }
		err := openEgoWindows(t.Context(), func(string) { t.Fatal("open reached step while blocked") })
		want := windowsDesktopAwayMessage
		if state == "locked" {
			want = windowsDesktopLockedMessage
		}
		if err == nil || err.Error() != want || started {
			t.Fatalf("open(%s) = %v, started=%v", state, err, started)
		}
	}
	windowsDesktop = func(context.Context) string { return "active" }
	var openedStep string
	if err := openEgoWindows(t.Context(), func(step string) { openedStep = step }); err != nil {
		t.Fatalf("open active: %v", err)
	}
	if !started || startedName != binary || len(startedArgs) != 0 || openedStep != windowsOpenStepMessage {
		t.Fatalf("open start = %v %q %v, step %q", started, startedName, startedArgs, openedStep)
	}
	windowsStartCommand = func(context.Context, string, ...string) error { return errors.New("boom") }
	if err := openEgoWindows(t.Context(), func(string) {}); err == nil || !strings.Contains(err.Error(), "Could not open ego lite: boom") {
		t.Fatalf("open failure = %v", err)
	}
}

func TestWindowsDetachedStartHelper(t *testing.T) {
	if os.Getenv("PERSONA_WINDOWS_START_HELPER") != "1" {
		return
	}
	ready := os.Getenv("PERSONA_WINDOWS_START_READY")
	alive := os.Getenv("PERSONA_WINDOWS_START_ALIVE")
	if err := os.WriteFile(ready, []byte("ready"), 0o600); err != nil {
		t.Fatal(err)
	}
	<-time.After(200 * time.Millisecond)
	if err := os.WriteFile(alive, []byte("alive"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func waitWindowsTestFile(path string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		<-time.After(10 * time.Millisecond)
	}
}

func TestWindowsDetachedStartHonorsPreCancelAndDoesNotLeak(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	preReady := filepath.Join(t.TempDir(), "ready")
	t.Setenv("PERSONA_WINDOWS_START_HELPER", "1")
	t.Setenv("PERSONA_WINDOWS_START_READY", preReady)
	t.Setenv("PERSONA_WINDOWS_START_ALIVE", filepath.Join(t.TempDir(), "alive"))
	if err := defaultWindowsStartCommand(ctx, os.Args[0], "-test.run=^TestWindowsDetachedStartHelper$"); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-cancelled start = %v, want context.Canceled", err)
	}
	if waitWindowsTestFile(preReady, 200*time.Millisecond) {
		t.Fatal("pre-cancelled start launched the process")
	}

	before := runtime.NumGoroutine()
	runCtx, runCancel := context.WithCancel(context.Background())
	const launches = 4
	ready := make([]string, launches)
	alive := make([]string, launches)
	for i := range launches {
		dir := t.TempDir()
		ready[i] = filepath.Join(dir, "ready")
		alive[i] = filepath.Join(dir, "alive")
		t.Setenv("PERSONA_WINDOWS_START_READY", ready[i])
		t.Setenv("PERSONA_WINDOWS_START_ALIVE", alive[i])
		if err := defaultWindowsStartCommand(runCtx, os.Args[0], "-test.run=^TestWindowsDetachedStartHelper$"); err != nil {
			t.Fatalf("detached start %d: %v", i, err)
		}
	}
	for i := range launches {
		if !waitWindowsTestFile(ready[i], 5*time.Second) {
			t.Fatalf("detached helper %d did not start", i)
		}
	}
	runCancel()
	for i := range launches {
		if !waitWindowsTestFile(alive[i], 5*time.Second) {
			t.Fatalf("detached helper %d was killed when ctx was cancelled", i)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		after := runtime.NumGoroutine()
		if after <= before+1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("detached start leaked goroutines: before=%d after=%d", before, after)
		}
		<-time.After(10 * time.Millisecond)
	}
}

func TestWindowsCancelStopsRunningJob(t *testing.T) {
	e := withWindowsBrowser(t)
	windowsLookPath = func(name string) (string, error) {
		if name == "winget" {
			return "/fake/winget", nil
		}
		return "", errors.New("not found")
	}
	started := make(chan struct{})
	windowsRunCommand = func(ctx context.Context, _ string, _ ...string) ([]byte, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if _, err := Install(t.Context()); err != nil {
		t.Fatalf("Install: %v", err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("windows install job did not start")
	}
	Cancel(t.Context())
	deadline := time.Now().Add(5 * time.Second)
	for {
		job := egoJob.Current()
		if job != nil && job.State != "running" {
			if job.State != "cancelled" {
				t.Fatalf("cancelled job state = %+v", job)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("install job did not cancel: %+v", egoJob.Current())
		}
		runtime.Gosched()
	}
	_ = e
}

func windowsFakeCLIScript(dir string, body string) string {
	path := filepath.Join(dir, windowsEgoCLIName)
	script := "#!/bin/sh\n" + body
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		panic(err)
	}
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		panic(err)
	}
	return path
}

func TestWindowsBrowserCallArgvOnlyAndSiteAllowlistParity(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell fake ego-browser.exe")
	}
	e := withWindowsBrowser(t)
	installFakeWindowsEgo(t, e, 0o755, "#!/bin/sh\n")
	argsFile := filepath.Join(e.root, "args.txt")
	stdinFile := filepath.Join(e.root, "stdin.js")
	windowsFakeCLIScript(filepath.Join(e.values["LOCALAPPDATA"], "Programs", "ego lite"), strings.Join([]string{
		`printf '%s' "$*" > "$PERSONA_TEST_ARGS"`,
		`cat > "$PERSONA_TEST_STDIN"`,
		`printf '@@persona-browser@@%s\n' "$PERSONA_TEST_RESULT"`,
	}, "\n")+"\n")
	t.Setenv("PERSONA_TEST_ARGS", argsFile)
	t.Setenv("PERSONA_TEST_STDIN", stdinFile)
	t.Setenv("PERSONA_TEST_RESULT", `{"value":"ok","url":"https://allowed.example/","title":"Allowed"}`)

	res, err := browserCall(t.Context(), mustJSON(map[string]any{
		"session":       "persona-win",
		"script":        `const marker = "$(touch ` + e.root + `/pwned)"; await page.goto("https://allowed.example/"); return marker;`,
		"site_policy":   "allowlist",
		"allowed_sites": []string{"https://allowed.example"},
	}))
	if err != nil {
		t.Fatalf("browserCall allowlist: %v", err)
	}
	if !strings.Contains(string(res.Output), `"value":"ok"`) {
		t.Fatalf("browserCall output = %s", res.Output)
	}
	args, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(args) != "nodejs" {
		t.Fatalf("ego-browser argv = %q, want nodejs only", args)
	}
	stdin, err := os.ReadFile(stdinFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(stdin), `__personaBrowserSiteInit("allowlist", ["https://allowed.example"], "persona-win", false)`) {
		t.Fatalf("allowlist guard missing from wrapped script: %s", stdin)
	}
	if _, err := os.Stat(filepath.Join(e.root, "pwned")); err == nil {
		t.Fatal("script ran through a shell")
	}

	if err := os.Remove(argsFile); err != nil {
		t.Fatal(err)
	}
	if _, err := browserCall(t.Context(), mustJSON(map[string]any{
		"session":     "persona-win",
		"script":      "return 1",
		"site_policy": "allowlist",
	})); err == nil || !strings.Contains(err.Error(), "allowed_sites") {
		t.Fatalf("missing allowed_sites = %v", err)
	}
	if _, err := os.Stat(argsFile); err == nil {
		t.Fatal("browser.call ran without required allowed_sites")
	}

	t.Setenv("PERSONA_TEST_RESULT", `{"error":"browser_site_denied: https://evil.example","code":"browser_site_denied","origin":"https://evil.example"}`)
	_, err = browserCall(t.Context(), mustJSON(map[string]any{
		"session":       "persona-win",
		"script":        `await page.goto("https://evil.example/");`,
		"site_policy":   "allowlist",
		"allowed_sites": []string{"https://allowed.example"},
	}))
	var coded *rpc.Error
	if !errors.As(err, &coded) || coded.Code != browsersite.CodeDenied || !strings.Contains(coded.Message, "https://evil.example") {
		t.Fatalf("site denied error = %v", err)
	}

	if err := os.Remove(argsFile); err != nil {
		t.Fatal(err)
	}
	_, err = browserCall(t.Context(), mustJSON(map[string]any{
		"session": "persona-win",
		"script":  "return 1",
		"secrets": &proto.BrowserSecretFill{Ticket: "t"},
	}))
	if err == nil || err.Error() != windowsSecretFillMessage {
		t.Fatalf("windows secret fill = %v", err)
	}
	if _, err := os.Stat(argsFile); err == nil {
		t.Fatal("browser.call ran with secrets on Windows")
	}

	windowsDesktop = func(context.Context) string { return "locked" }
	_, err = browserCall(t.Context(), mustJSON(map[string]any{"session": "persona-win", "script": "return 1"}))
	if err == nil || !strings.Contains(err.Error(), "Windows desktop is locked") {
		t.Fatalf("locked desktop call = %v", err)
	}
	if _, err := os.Stat(argsFile); err == nil {
		t.Fatal("browser.call ran on a locked Windows desktop")
	}
}

func TestWindowsDownloadAndCookiePathHygiene(t *testing.T) {
	e := withWindowsBrowser(t)
	downloads := filepath.Join(e.values["LOCALAPPDATA"], "Persona", "browser-downloads")
	if err := os.MkdirAll(downloads, 0o700); err != nil {
		t.Fatal(err)
	}
	payload := []byte("windows-download-payload")
	if err := os.WriteFile(filepath.Join(downloads, "ok.txt"), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := browserDownloadInfo(mustJSON(map[string]any{"filename": "ok.txt"}))
	if err != nil || info.Size != int64(len(payload)) || info.Name != "ok.txt" {
		t.Fatalf("browserDownloadInfo(ok.txt) = %+v, %v", info, err)
	}
	chunk, err := browserDownloadChunk(mustJSON(map[string]any{"filename": "ok.txt", "offset": 0, "length": len(payload)}))
	if err != nil || string(chunk.Data) != string(payload) || !chunk.EOF {
		t.Fatalf("browserDownloadChunk(ok.txt) = %+v, %v", chunk, err)
	}
	for _, bad := range []string{
		"..", "sub/file.txt", `sub\file.txt`, "C:ok.txt", `C:\Windows\win.ini`, `\\server\share\x`,
		"ok.txt:ads", "CON", "con.txt", "NUL.tar.gz", "ok.txt.", "ok.txt ", "..%2Fsecret.txt", "C%3Aok.txt",
	} {
		if _, err := browserDownloadInfo(mustJSON(map[string]any{"filename": bad})); err == nil {
			t.Errorf("browserDownloadInfo accepted unsafe Windows filename %q", bad)
		}
		if _, err := browserDownloadChunk(mustJSON(map[string]any{"filename": bad})); err == nil {
			t.Errorf("browserDownloadChunk accepted unsafe Windows filename %q", bad)
		}
	}
	link := filepath.Join(downloads, "link.txt")
	if err := os.Symlink(filepath.Join(downloads, "ok.txt"), link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unavailable: %v", err)
		}
		t.Fatal(err)
	}
	if _, err := browserDownloadInfo(mustJSON(map[string]any{"filename": "link.txt"})); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("download_info allowed symlink: %v", err)
	}

	e2 := withWindowsBrowser(t)
	_, err = browserCookies(t.Context(), "browser.cookies.list", nil)
	if err == nil || err.Error() != windowsEgoBrowserMissingMsg || strings.Contains(err.Error(), "Mac") {
		t.Fatalf("windows cookies without ego-browser = %v", err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	installFakeWindowsEgo(t, e2, 0o755, "#!/bin/sh\ncat >/dev/null\nprintf '@@persona-cookies@@%s\\n' '{\"cookies\":[{\"name\":\"sid\",\"domain\":\".example.com\",\"path\":\"/\",\"session\":true}]}'\n")
	cookies, err := browserCookies(t.Context(), "browser.cookies.list", nil)
	if err != nil || len(cookies.Sites) != 1 || cookies.Sites[0].Domain != "example.com" || cookies.Sites[0].Count != 1 {
		t.Fatalf("windows browserCookies = %+v, %v", cookies, err)
	}
}
