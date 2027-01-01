package demo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// browserPath is one program to try and where it was found.
type browserPath struct{ Path, From string }

// dataDir is where setup keeps the browser and the font it downloads.
func dataDir() string {
	if d := os.Getenv("DEMO_RECORDER_HOME"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Application Support", "persona-demo-recorder")
	}
	if d := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(d) {
		return filepath.Join(d, "persona-demo-recorder")
	}
	return filepath.Join(home, ".local", "share", "persona-demo-recorder")
}

var revisionRE = regexp.MustCompile(`-(\d+)$`)

// findBrowsers lists the usable browsers, best first: the headless shell has no window at all.
func findBrowsers() []browserPath {
	var out []browserPath
	add := func(from string, paths ...string) {
		for _, p := range paths {
			st, err := os.Stat(p)
			if err != nil || st.IsDir() || st.Mode()&0o111 == 0 || isSnap(p) {
				continue
			}
			out = append(out, browserPath{p, from})
		}
	}
	if p, ok := pins[platform()]; ok {
		add("setup 下载的", filepath.Join(dataDir(), "browser-"+pinnedVersion, p.dir, "chrome-headless-shell"))
	}
	home, _ := os.UserHomeDir()
	cache := os.Getenv("PLAYWRIGHT_BROWSERS_PATH")
	if cache == "" {
		cache = filepath.Join(home, ".cache", "ms-playwright")
		if runtime.GOOS == "darwin" {
			cache = filepath.Join(home, "Library", "Caches", "ms-playwright")
		}
	}
	for _, pattern := range []string{
		"chromium_headless_shell-*/*/chrome-headless-shell", "chromium_headless_shell-*/*/headless_shell",
		"chromium-*/chrome-linux*/chrome", "chromium-*/chrome-mac*/*.app/Contents/MacOS/*",
	} {
		found, _ := filepath.Glob(filepath.Join(cache, pattern))
		rev := func(p string) int {
			rel, _ := filepath.Rel(cache, p)
			m := revisionRE.FindStringSubmatch(strings.Split(rel, string(filepath.Separator))[0])
			if m == nil {
				return 0
			}
			n, _ := strconv.Atoi(m[1])
			return n
		}
		sort.SliceStable(found, func(i, j int) bool { return rev(found[i]) > rev(found[j]) })
		add("Playwright 的", found...)
	}
	for _, name := range []string{"chrome-headless-shell", "chromium", "chromium-browser", "google-chrome-stable", "google-chrome"} {
		if p, err := exec.LookPath(name); err == nil {
			add("系统的", p)
		}
	}
	if runtime.GOOS == "darwin" {
		add("系统的", "/Applications/Chromium.app/Contents/MacOS/Chromium", "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome")
	}
	return out
}

// isSnap reports a snap package: it can read neither our temporary profile nor our pipes.
func isSnap(p string) bool {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	if strings.HasPrefix(p, "/snap/") || p == "/usr/bin/snap" {
		return true
	}
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 4096)
	n, _ := f.Read(head)
	return bytes.HasPrefix(head[:n], []byte("#!")) && bytes.Contains(head[:n], []byte("/snap/"))
}

func pickBrowser(flag string) (browserPath, error) {
	if flag != "" {
		if st, err := os.Stat(flag); err != nil || st.IsDir() || st.Mode()&0o111 == 0 {
			return browserPath{}, fail(exitEnv, "browser_missing", "--browser 指定的程序不存在或不能运行：%s", filePath(flag))
		}
		return browserPath{flag, "指定的"}, nil
	}
	if found := findBrowsers(); len(found) > 0 {
		return found[0], nil
	}
	f := fail(exitEnv, "browser_missing", "这台电脑上没有找到可用的 Chromium 或 Chrome")
	if p, ok := pins[platform()]; ok {
		return browserPath{}, f.hint("运行 demo-recorder setup --yes 从官方站下载一个（下载 %d MB，解开占 %d MB，不需要管理员权限）", p.size/1e6, p.unpacked/1e6)
	}
	return browserPath{}, f.hint("请先安装 Chromium，再用 --browser 指定它的路径")
}

// browser is one running browser with a profile of its own, both gone after close.
type browser struct {
	*conn
	path    browserPath
	version string
	dir     string // temporary: profile and frames
	work    *workDir
	cmd     *exec.Cmd
	exited  chan struct{}
	stderr  *tail
	once    sync.Once
}

type tail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > 16<<10 {
		t.buf = t.buf[len(t.buf)-16<<10:]
	}
	return len(p), nil
}

func (t *tail) String() string { t.mu.Lock(); defer t.mu.Unlock(); return string(t.buf) }

type launchOptions struct {
	browser   string
	noSandbox bool
	scale     float64
	width     int
	height    int
	lang      string
}

func launch(ctx context.Context, o launchOptions, onEvent func(event)) (*browser, error) {
	bp, err := pickBrowser(o.browser)
	if err != nil {
		return nil, err
	}
	work, err := newWorkDir("")
	if err != nil {
		return nil, fail(exitEnv, "disk", "建不了临时目录：%v", err)
	}
	dir := work.path
	b := &browser{path: bp, dir: dir, work: work, exited: make(chan struct{}), stderr: &tail{}}
	ok := false
	defer func() {
		if !ok {
			b.close()
		}
	}()
	args := []string{
		"--headless=new", "--remote-debugging-pipe", "--user-data-dir=" + filepath.Join(dir, "profile"),
		"--no-first-run", "--no-default-browser-check", "--disable-extensions", "--disable-sync",
		"--disable-background-networking", "--disable-component-update", "--disable-default-apps",
		"--disable-breakpad", "--disable-dev-shm-usage", "--disable-search-engine-choice-screen",
		"--disable-background-timer-throttling", "--disable-renderer-backgrounding", "--disable-backgrounding-occluded-windows",
		// The user's keychain is not asked for anything.
		"--password-store=basic", "--use-mock-keychain",
		"--mute-audio", "--hide-scrollbars", "--force-color-profile=srgb",
		// One process per page, so the address check and the text scan reach frames from other sites.
		"--disable-site-isolation-trials", "--disable-features=IsolateOrigins,site-per-process,Translate,MediaRouter,OptimizationHints",
		fmt.Sprintf("--force-device-scale-factor=%g", o.scale), fmt.Sprintf("--window-size=%d,%d", o.width, o.height),
		"--lang=" + o.lang,
	}
	if o.noSandbox {
		args = append(args, "--no-sandbox")
	}
	toR, toW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	fromR, fromW, err := os.Pipe()
	if err != nil {
		toR.Close()
		toW.Close()
		return nil, err
	}
	b.cmd = exec.CommandContext(ctx, bp.Path, append(args, "about:blank")...)
	b.cmd.ExtraFiles = []*os.File{toR, fromW}
	b.cmd.Stderr = b.stderr
	b.cmd.Env = browserEnv(dir)
	b.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	b.cmd.Cancel = func() error { return syscall.Kill(-b.cmd.Process.Pid, syscall.SIGKILL) } // with its helpers
	b.cmd.WaitDelay = time.Second
	err = b.cmd.Start()
	toR.Close()
	fromW.Close()
	if err != nil {
		toW.Close()
		fromR.Close()
		b.cmd = nil
		return nil, fail(exitEnv, "browser_failed", "浏览器启动不了：%s：%v", filePath(bp.Path), err)
	}
	go func() { b.cmd.Wait(); close(b.exited) }()
	b.conn = newConn(fromR, toW, onEvent)
	var v struct {
		Product string `json:"product"`
	}
	start, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := b.call(start, "", "Browser.getVersion", nil, &v); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		select {
		case <-b.exited:
		case <-time.After(500 * time.Millisecond):
		}
		return nil, launchFailure(bp, b.stderr.String())
	}
	b.version = v.Product
	ok = true
	return b, nil
}

// browserEnv adds the downloaded font on Linux; the system's own fonts stay available.
func browserEnv(dir string) []string {
	env := os.Environ()
	fonts := filepath.Join(dataDir(), "fonts")
	if runtime.GOOS != "linux" || os.Getenv("FONTCONFIG_FILE") != "" {
		return env
	}
	if _, err := os.Stat(filepath.Join(fonts, fontPin.name)); err != nil {
		return env
	}
	conf := filepath.Join(dir, "fonts.conf")
	text := `<?xml version="1.0"?><!DOCTYPE fontconfig SYSTEM "fonts.dtd"><fontconfig>` +
		`<include ignore_missing="yes">/etc/fonts/fonts.conf</include><dir>` + xmlEscape(fonts) + `</dir><cachedir>` +
		xmlEscape(filepath.Join(dir, "fontcache")) + `</cachedir></fontconfig>`
	if os.WriteFile(conf, []byte(text), 0o600) != nil {
		return env
	}
	return append(env, "FONTCONFIG_FILE="+conf)
}

func xmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

var libRE = regexp.MustCompile(`error while loading shared libraries: ([^:\s]+)`)

const sandboxDoc = "https://chromium.googlesource.com/chromium/src/+/main/docs/security/apparmor-userns-restrictions.md"

func launchFailure(bp browserPath, stderr string) error {
	if m := libRE.FindStringSubmatch(stderr); m != nil {
		return fail(exitEnv, "browser_libraries", "浏览器 %s 缺系统库 %s，启动不了", filePath(bp.Path), m[1]).
			hint("Debian 13 / Ubuntu 24.04 起：sudo apt-get install -y %s（更老的系统把 libasound2t64 换成 libasound2）", debianPackages)
	}
	if strings.Contains(stderr, "sandbox") || strings.Contains(stderr, "user namespace") {
		const trusted = "只录自己信任的网页时，可以加 --no-sandbox 再试"
		if raw, _ := os.ReadFile("/proc/sys/kernel/apparmor_restrict_unprivileged_userns"); strings.TrimSpace(string(raw)) == "1" && os.Getuid() != 0 {
			return fail(exitEnv, "browser_sandbox", "这台电脑不让浏览器启用安全沙箱：Ubuntu 23.10 起，系统默认不让没有登记过的程序使用沙箱要的功能").
				hint("%s。要保留沙箱，请管理员照 Chromium 的说明为 %s 加一条 AppArmor 规则（我们没有实测过）：%s", trusted, filePath(bp.Path), sandboxDoc)
		}
		return fail(exitEnv, "browser_sandbox", "这台电脑不让浏览器启用安全沙箱（常见于 root 用户和容器）").
			hint("先换成普通用户。%s", trusted)
	}
	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	return fail(exitEnv, "browser_failed", "浏览器启动不了：%s\n%s", filePath(bp.Path), strings.Join(lines[max(0, len(lines)-3):], "\n"))
}

// close ends the browser and everything it started, then removes the profile and the frames.
func (b *browser) close() {
	b.once.Do(func() {
		if b.cmd != nil {
			if b.conn != nil {
				b.post("", "Browser.close", nil)
			}
			select {
			case <-b.exited:
			case <-time.After(3 * time.Second):
			}
			// The group is ours alone (Setpgid): helpers that outlived the browser go too.
			syscall.Kill(-b.cmd.Process.Pid, syscall.SIGKILL)
			<-b.exited
			// The first process is gone, but one of the others may still be writing its profile.
			for i := 0; i < 60 && syscall.Kill(-b.cmd.Process.Pid, 0) == nil; i++ {
				time.Sleep(50 * time.Millisecond)
			}
		}
		for range 20 {
			err := b.work.remove()
			time.Sleep(50 * time.Millisecond)
			// Looked at again after a moment: a last write can bring the directory back.
			if _, gone := os.Lstat(b.dir); err == nil && errors.Is(gone, os.ErrNotExist) {
				return
			}
		}
	})
}

// closeError says whether anything of the temporary profile is left.
func (b *browser) closeError() error {
	b.close()
	if _, err := os.Stat(b.dir); err == nil {
		return fail(exitEnv, "cleanup", "临时目录没删干净：%s", filePath(b.dir))
	}
	return nil
}
