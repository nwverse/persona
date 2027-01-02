// Package demo records a scripted web page walkthrough as a captioned video, with a browser already on the computer
// and nothing else.
package demo

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

//go:embed sample
var sampleFS embed.FS

const usage = `demo-recorder：把网页操作录成带字幕的视频

  demo-recorder record <脚本.json> [-o 视频.mp4] [--force] [--json]   录一段。--force 开录前就删掉同名的旧视频
  demo-recorder check  <脚本.json> [--json]                          只检查脚本，估计时长，不录
  demo-recorder doctor [--json]                                      看这台电脑能不能录
  demo-recorder setup  [--font] [--yes]                              下载浏览器（或中文字体）；不加 --yes 只说明要占多少空间
  demo-recorder sample <文件夹>                                      写出一份示例脚本和示例网页

record 和 doctor 还可以加：--browser <路径> 指定浏览器，--no-sandbox 关掉浏览器沙箱（只在自己信任的网页上用）
退出码：0 成功，2 脚本或命令写错，3 电脑没准备好，4 某一步失败，5 视频没通过检查，130 被中断
`

type cli struct {
	out, err io.Writer
	json     bool
	command  string
}

// Main runs one command and returns the exit code.
func Main(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	defer stop()
	// "| head" closes the pipe while the recording goes on. Caught, the signal only makes that write fail.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	return run(ctx, args, stdout, stderr)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	c := &cli{out: stdout, err: stderr}
	if len(args) > 0 {
		c.command = args[0]
	}
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(stdout, usage)
		return 0
	}
	fl := flag.NewFlagSet(args[0], flag.ContinueOnError)
	fl.SetOutput(io.Discard)
	fl.BoolVar(&c.json, "json", false, "")
	var o recordOptions
	var yes, font bool
	switch args[0] {
	case "record":
		fl.StringVar(&o.out, "o", "", "")
		fl.BoolVar(&o.force, "force", false, "")
		fl.StringVar(&o.codec, "codec", "", "")
		fallthrough
	case "doctor":
		fl.StringVar(&o.browser, "browser", "", "")
		fl.BoolVar(&o.noSandbox, "no-sandbox", false, "")
	case "setup":
		fl.BoolVar(&yes, "yes", false, "")
		fl.BoolVar(&font, "font", false, "")
	case "check", "sample":
	default:
		return c.fail(fail(exitScript, "usage", "没有 %q 这个命令", args[0]).hint("运行 demo-recorder help 看用法"), "")
	}
	var words []string
	for rest := args[1:]; ; {
		if err := fl.Parse(rest); errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usage)
			return 0
		} else if err != nil {
			return c.fail(fail(exitScript, "usage", "参数不对：%v", err).hint("运行 demo-recorder help 看用法"), "")
		}
		if fl.NArg() == 0 {
			break
		}
		words = append(words, fl.Arg(0))
		rest = fl.Args()[1:]
	}
	want := map[string]int{"record": 1, "check": 1, "sample": 1}[args[0]]
	if len(words) != want {
		return c.fail(fail(exitScript, "usage", "%s 后面要写 %d 个路径，现在是 %d 个", args[0], want, len(words)), "")
	}
	if args[0] != "check" && args[0] != "sample" {
		clearLeftovers(os.TempDir(), os.Getuid())
		clearLeftovers(dataDir(), os.Getuid())
	}
	switch args[0] {
	case "record":
		return c.record(ctx, words[0], o)
	case "check":
		return c.check(words[0])
	case "doctor":
		return c.doctor(ctx, o)
	case "setup":
		return c.setup(ctx, font, yes)
	}
	return c.sample(words[0])
}

func (c *cli) emit(v any, text string) {
	if c.json {
		enc := json.NewEncoder(c.out)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		enc.Encode(v)
		return
	}
	fmt.Fprint(c.out, text)
}

func (c *cli) progress(s string) { fmt.Fprintln(c.err, s) }

// picture is the last frame kept from a recording that failed.
type picture struct {
	path     string
	findings []Finding
	scanned  bool
}

func (c *cli) fail(err error, lastFrame string) int { return c.failWith(err, picture{path: lastFrame}) }

func (c *cli) failWith(err error, last picture) int {
	lastFrame := last.path
	if errors.Is(err, context.Canceled) {
		err = &Failure{Code: "interrupted", Msg: "被中断了，没有留下视频", Exit: 130}
	}
	var f *Failure
	if !errors.As(err, &f) {
		f = fail(exitInternal, "internal", "%v", err)
	}
	if c.json {
		v := map[string]any{"ok": false, "error": f}
		if lastFrame != "" {
			v["last_frame"], v["last_frame_sensitive"], v["last_frame_scanned"] = lastFrame, last.findings, last.scanned
		}
		c.emit(v, "")
		return f.Exit
	}
	if c.command == "record" {
		fmt.Fprint(c.err, "没有录成。")
	}
	fmt.Fprintln(c.err, f.Error())
	if lastFrame != "" {
		fmt.Fprintln(c.err, "停下时的画面："+lastFrame)
		fmt.Fprint(c.err, pictureText(last))
	}
	return f.Exit
}

const cleanScan = "能读到的文字里没有扫到敏感内容。图片、背景图和画布里的字读不到，要看拼图。\n"

func findingsText(list []Finding) string {
	text := "画面里有疑似敏感的文字，先看过再发出去：\n"
	for _, f := range list {
		text += fmt.Sprintf("  第 %d 步  %s  %s\n", f.Step, f.Kind, f.Text)
	}
	return text
}

func pictureText(p picture) string {
	text := ""
	if len(p.findings) > 0 {
		text = findingsText(p.findings)
	}
	switch {
	case !p.scanned:
		text += "这张画面没能扫描完整，发出去之前请自己看一遍。\n"
	case text == "":
		text = "这张画面能读到的文字里没有扫到敏感内容，图片里的字要自己看。\n"
	}
	return text
}

func lengthNote(s float64) string {
	if s < 60 || s > 120 {
		return "（建议 60 到 120 秒）"
	}
	return ""
}

func (c *cli) check(path string) int {
	s, err := LoadScript(path)
	if err != nil {
		return c.fail(err, "")
	}
	type line struct {
		N       int     `json:"n"`
		Action  string  `json:"action"`
		Caption string  `json:"caption"`
		Seconds float64 `json:"seconds"`
	}
	var lines []line
	text := ""
	for i := range s.Steps {
		st := &s.Steps[i]
		lines = append(lines, line{i + 1, st.Describe(), redact(st.Caption), st.Planned()})
		text += fmt.Sprintf("%2d. %4.1f 秒  %s  %s\n", i+1, st.Planned(), st.Describe(), redact(st.Caption))
	}
	text += fmt.Sprintf("脚本没问题，共 %d 步，预计 %.0f 秒%s\n", len(s.Steps), s.Planned(), lengthNote(s.Planned()))
	for _, w := range s.Warnings() {
		text += "注意：" + w + "\n"
	}
	c.emit(map[string]any{"ok": true, "seconds": round2(s.Planned()), "steps": lines, "warnings": s.Warnings()}, text)
	return 0
}

type recordOptions struct {
	out, browser, codec string
	force, noSandbox    bool
}

// Report is written next to the video.
type Report struct {
	OK        bool         `json:"ok"`
	Video     string       `json:"video"`
	Sheet     string       `json:"sheet"`
	Report    string       `json:"report"`
	Title     string       `json:"title"`
	Seconds   float64      `json:"seconds"`
	Frames    int          `json:"frames"`
	FPS       int          `json:"fps"`
	Width     int          `json:"width"`
	Height    int          `json:"height"`
	Bytes     int          `json:"bytes"`
	Codec     string       `json:"codec"`
	Browser   string       `json:"browser"`
	Drift     []float64    `json:"drift"` // per step, how far the played-back picture is from the drawn one, of 255
	Steps     []StepResult `json:"steps"`
	Sensitive []Finding    `json:"sensitive"`
	Notes     []string     `json:"notes"`
}

func (c *cli) record(ctx context.Context, path string, o recordOptions) int {
	s, err := LoadScript(path)
	if err != nil {
		return c.fail(err, "")
	}
	if o.codec != "" && o.codec != "h264" && o.codec != "vp9" {
		return c.fail(fail(exitScript, "usage", "--codec 只能是 h264 或 vp9"), "")
	}
	if o.out == "" {
		o.out = strings.TrimSuffix(path, filepath.Ext(path)) + ".mp4"
	}
	ext := strings.ToLower(filepath.Ext(o.out))
	if ext != ".mp4" && ext != ".webm" {
		return c.fail(fail(exitScript, "usage", "-o 要以 .mp4 或 .webm 结尾"), "")
	}
	out, err := filepath.Abs(strings.TrimSuffix(o.out, filepath.Ext(o.out)))
	if err != nil {
		return c.fail(err, "")
	}
	// A name ending in .webm asks for VP9. An .mp4 becomes a .webm only when the browser cannot encode H.264.
	if ext == ".webm" && o.codec == "" {
		o.codec = "vp9"
	}
	if o.codec == "vp9" {
		ext = ".webm"
	}
	// An older video left in place could be taken for the result of a run that failed. Only this run's own names are
	// touched: movie.webm next to movie.mp4 is another video.
	for _, e := range []string{ext, ".sheet.jpg", ".report.json", ".failed.jpg"} {
		st, err := os.Lstat(out + e)
		if err != nil {
			continue
		}
		if st.IsDir() {
			return c.fail(fail(exitScript, "exists", "这个名字是一个文件夹：%s", filePath(out+e)).hint("换个名字"), "")
		}
		if !o.force && e != ".failed.jpg" {
			return c.fail(fail(exitScript, "exists", "文件已经在了：%s", filePath(out+e)).hint("换个名字，或者加 --force 覆盖"), "")
		}
		if err := os.Remove(out + e); err != nil {
			return c.fail(fail(exitEnv, "disk", "删不掉旧文件：%v", err), "")
		}
	}
	for _, w := range s.Warnings() {
		c.progress("注意：" + w)
	}
	if err := needSpace(os.TempDir(), 600e6, "录制时临时存画面"); err != nil {
		return c.fail(err, "")
	}
	if err := needSpace(filepath.Dir(out), 25e6, "存视频"); err != nil {
		return c.fail(err, "")
	}
	rep, last, err := c.recordTo(ctx, s, out, o)
	if err != nil {
		kept := picture{}
		if last != nil && len(last.jpeg) > 0 && ctx.Err() == nil && os.WriteFile(out+".failed.jpg", last.jpeg, 0o644) == nil {
			kept = picture{out + ".failed.jpg", last.findings, last.scanned}
		}
		return c.failWith(err, kept)
	}
	text := fmt.Sprintf("录好了：%s\n%.1f 秒，%d×%d，每秒 %d 帧，%.1f MB，共 %d 步\n拼图：%s\n报告：%s\n",
		rep.Video, rep.Seconds, rep.Width, rep.Height, rep.FPS, float64(rep.Bytes)/1e6, len(rep.Steps), rep.Sheet, rep.Report)
	if len(rep.Sensitive) == 0 {
		text += cleanScan
	} else {
		text += "\n" + findingsText(rep.Sensitive)
	}
	for _, n := range rep.Notes {
		text += "注意：" + n + "\n"
	}
	c.emit(rep, text)
	return 0
}

// lastFrame is the picture a failed recording leaves behind.
type lastFrame struct {
	jpeg     []byte
	findings []Finding
	scanned  bool
}

// recordTo makes the video and its companions. The files appear only when the video passed its check.
func (c *cli) recordTo(ctx context.Context, s *Script, out string, o recordOptions) (_ *Report, last *lastFrame, err error) {
	r := newRecorder(ctx, s)
	if s.Serve != "" {
		base, stop, err := serveDir(s.Serve)
		if err != nil {
			return nil, nil, fail(exitEnv, "serve_failed", "文件夹 %s 开不起来：%v", filePath(s.Serve), err)
		}
		defer stop()
		r.base = base
		r.pol.add(strings.TrimPrefix(base, "http://"))
	}
	ready := make(chan struct{})
	r.b, err = launch(ctx, launchOptions{o.browser, o.noSandbox, s.Scale, s.Width, s.Height,
		map[string]string{"zh": "zh-CN", "en": "en-US", "ja": "ja-JP"}[s.Lang]}, func(e event) { <-ready; r.onEvent(e) })
	close(ready)
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if e := r.b.closeError(); e != nil && err == nil {
			err = e
		}
	}()
	if err := r.prepare(); err != nil {
		return nil, nil, err
	}
	codec, err := r.setupEncoder(o.codec)
	if err != nil {
		return nil, nil, err
	}
	ext := ".mp4"
	if codec.Name == "vp9" {
		ext = ".webm"
	}
	if _, err := os.Lstat(out + ext); err == nil {
		return nil, nil, fail(exitScript, "exists", "这个浏览器只能录成 %s，而这个文件已经在了：%s", ext, filePath(out+ext)).hint("用 -o 换个名字")
	}
	if err := r.preparePage(); err != nil {
		return nil, nil, err
	}
	c.progress(fmt.Sprintf("用%s浏览器录 %d 步，预计 %.0f 秒…", r.b.path.From, len(s.Steps), s.Planned()))
	runErr := r.run()
	r.mu.Lock()
	r.recording, r.armed = false, false
	r.mu.Unlock()
	if runErr != nil && ctx.Err() != nil {
		return nil, nil, runErr
	}
	// Read while the page is still there: making the video can fail too.
	jpeg, found, scanned := r.lastPicture()
	last = &lastFrame{jpeg, found, scanned}
	if runErr != nil {
		return nil, last, runErr
	}
	// The page is done; closing it leaves the memory to the encoder.
	r.b.call(ctx, "", "Target.closeTarget", map[string]any{"targetId": r.pageID}, nil)
	if err := r.checkPageGlyphs(); err != nil {
		return nil, last, err
	}
	v, err := r.encode(codec, c.progress)
	if err != nil {
		return nil, last, err
	}
	for _, cap := range r.captions {
		r.text.add(cap.Text, cap.N)
	}
	r.text.add(s.Title, 1)
	rep := &Report{OK: true, Video: out + ext, Sheet: out + ".sheet.jpg", Report: out + ".report.json", Title: redact(s.Title),
		Seconds: round2(float64(v.frames) / fps), Frames: v.frames, FPS: fps, Width: v.width, Height: v.height, Bytes: len(v.data),
		Codec: codec.Name, Browser: r.b.version, Steps: r.results, Drift: v.drift, Sensitive: r.text.findings(), Notes: s.Warnings()}
	if r.opaque {
		rep.Notes = append(rep.Notes, "画面里有图片、背景图、画布或视频，里面的字扫不到，请看拼图")
	}
	if r.gap {
		rep.Notes = append(rep.Notes, "网页里有组件在不停重建，里面的字可能没有扫全，请看拼图")
	}
	if n := lengthNote(rep.Seconds); n != "" {
		rep.Notes = append(rep.Notes, fmt.Sprintf("视频长 %.0f 秒%s", rep.Seconds, n))
	}
	raw, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return nil, last, err
	}
	// The report says the video is there, so it goes last.
	for _, f := range []struct {
		path string
		data []byte
	}{{rep.Sheet, v.sheet}, {rep.Video, v.data}, {rep.Report, append(raw, '\n')}} {
		if err := writeFile(f.path, f.data); err != nil {
			os.Remove(rep.Sheet)
			os.Remove(rep.Video)
			return nil, last, fail(exitEnv, "disk", "存不了 %s：%v", filePath(f.path), err)
		}
	}
	return rep, last, nil
}

func writeFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".demo-recorder-")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	err = errors.Join(err, f.Chmod(0o644), f.Close())
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

func (c *cli) doctor(ctx context.Context, o recordOptions) int {
	if err := needSpace(os.TempDir(), 600e6, "录制时临时存画面"); err != nil {
		return c.fail(err, "")
	}
	raw := []byte(`{"steps":[{"open":"http://127.0.0.1/","say":"检查中文字体：录制、字幕、视频，都能显示。"}]}`)
	s, err := ParseScript(raw)
	if err != nil {
		return c.fail(err, "")
	}
	r := newRecorder(ctx, s)
	ready := make(chan struct{})
	r.b, err = launch(ctx, launchOptions{o.browser, o.noSandbox, 1, s.Width, s.Height, "zh-CN"}, func(e event) { <-ready; r.onEvent(e) })
	close(ready)
	if err != nil {
		return c.fail(err, "")
	}
	defer r.b.close()
	if err := r.prepare(); err != nil {
		return c.fail(err, "")
	}
	codec, err := r.setupEncoder("")
	if err != nil {
		var f *Failure
		if errors.As(err, &f) {
			f.Step = 0
		}
		return c.fail(err, "")
	}
	c.emit(map[string]any{"ok": true, "browser": r.b.path.Path, "version": r.b.version, "codec": codec.Name},
		fmt.Sprintf("可以录。\n浏览器：%s %s\n位置：%s\n视频编码：%s\n中文字体：有\n", r.b.path.From, r.b.version, r.b.path.Path, codec.Name))
	return 0
}

func (c *cli) setup(ctx context.Context, font, yes bool) int {
	p, ok := pins[platform()]
	what := "浏览器 Chrome for Testing " + pinnedVersion
	if font {
		p, ok, what = fontPin, true, "中文字体 Noto Sans SC"
	}
	if !ok {
		return c.fail(fail(exitEnv, "unsupported", "官方没有给 %s 准备浏览器，请自己安装 Chromium", platform()), "")
	}
	home := dataDir()
	plan := fmt.Sprintf("要下载%s\n来源：%s\n下载 %d MB，装好占 %d MB，放在 %s\n", what, p.url, p.size/1e6, p.unpacked/1e6, home)
	if !yes {
		c.emit(map[string]any{"ok": true, "installed": false, "url": p.url, "download_bytes": p.size, "disk_bytes": p.unpacked, "directory": home},
			plan+"还没有下载。确认后加上 --yes 再运行一次。\n")
		return 0
	}
	c.progress(strings.TrimSpace(plan))
	var path string
	var err error
	if font {
		path, err = installFont(ctx, fetcher{}, home)
	} else {
		path, err = installBrowser(ctx, fetcher{}, p, home)
	}
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return c.fail(err, "")
	}
	c.emit(map[string]any{"ok": true, "installed": true, "path": path}, "装好了："+path+"\n")
	return 0
}

func (c *cli) sample(dir string) int {
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
		return c.fail(fail(exitScript, "exists", "文件夹 %s 里已经有东西了", filePath(dir)).hint("换一个空文件夹"), "")
	}
	err := fs.WalkDir(sampleFS, "sample", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		to := filepath.Join(dir, strings.TrimPrefix(name, "sample"))
		if d.IsDir() {
			return os.MkdirAll(to, 0o755)
		}
		raw, err := sampleFS.ReadFile(name)
		if err != nil {
			return err
		}
		return os.WriteFile(to, raw, 0o644)
	})
	if err != nil {
		return c.fail(fail(exitEnv, "disk", "写不了示例：%v", err), "")
	}
	script := filepath.Join(dir, "demo.json")
	c.emit(map[string]any{"ok": true, "script": script}, "示例写好了。录它：demo-recorder record "+script+"\n")
	return 0
}
